package engine

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/engine/driver/codex"
	"github.com/klauspost/compress/zstd"
)

// CodexMetadataVersion changes when existing session headers need a metadata-only refresh.
const CodexMetadataVersion = 3

// CodexRolloutVersion tracks parser changes that require replaying affected
// rollouts. Version 9 recognizes computer activity and completion markers.
const CodexRolloutVersion = 9

const codexScheduledAutomation = "automation_heartbeat_scheduled"

type codexSessions struct {
	titles *sync.Map // database path -> codexTitleStore, scoped to one discovery root
}

func (codexSessions) WatchPlan() SessionWatchPlan {
	return SessionWatchPlan{
		Trees:               []string{"sessions", "archived_sessions"},
		RecursiveExtensions: []string{".jsonl", ".jsonl.zst"},
		Sidecars:            []string{"state_*.sqlite", "state_*.sqlite-wal", "sqlite/codex*.db", "sqlite/codex*.db-wal", ".codex-global-state.json"},
	}
}

func (codexSessions) DefaultRoot() string {
	if dir := os.Getenv("CODEX_HOME"); dir != "" {
		return dir
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".codex")
}

var codexUUID = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func (s codexSessions) Discover(root string) ([]SessionFile, error) {
	byID := map[string]SessionFile{}
	for _, dir := range []string{"sessions", "archived_sessions"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return nil
			}
			name := entry.Name()
			compressed := strings.HasSuffix(name, ".jsonl.zst")
			if !compressed && !strings.HasSuffix(name, ".jsonl") {
				return nil
			}
			stem := strings.TrimSuffix(strings.TrimSuffix(name, ".zst"), ".jsonl")
			id := codexUUID.FindString(stem)
			if id == "" {
				id = stem
			}
			// Codex prefers the plain form while both exist.
			if existing, ok := byID[id]; !ok || (existing.Compressed && !compressed) {
				byID[id] = SessionFile{NativeID: id, Path: path, Compressed: compressed}
			}
			return nil
		})
	}
	files := make([]SessionFile, 0, len(byID))
	for _, file := range byID {
		files = append(files, file)
	}
	if s.titles != nil {
		s.titles.Clear()
	}
	s.RefreshMetadata(root, files)
	sort.Slice(files, func(i, j int) bool { return files[i].NativeID < files[j].NativeID })
	return files, nil
}

func (s codexSessions) RefreshMetadata(root string, files []SessionFile) {
	states, _ := filepath.Glob(filepath.Join(root, "state_*.sqlite"))
	catalogs, _ := filepath.Glob(filepath.Join(root, "sqlite", "codex*.db"))
	var stores []map[string]string
	for _, path := range states {
		stores = append(stores, s.readTitles(path, false))
	}
	for _, path := range catalogs {
		stores = append(stores, s.readTitles(path, true))
	}
	projects := codexProjects(root)
	for i := range files {
		files[i].Title = ""
		// A newer catalog entry takes precedence over the state fallback.
		for _, titles := range stores {
			if title, ok := titles[files[i].NativeID]; ok {
				files[i].Title = title
			}
		}
		files[i].Projects = projects
	}
}

type codexTitleStore struct {
	file, wal os.FileInfo
	titles    map[string]string
}

// Sidecar notifications cover several independent databases. Only re-read
// changed stores, including uncheckpointed SQLite writes in their WAL.
func (s codexSessions) readTitles(path string, catalog bool) map[string]string {
	file, err := os.Stat(path)
	if err != nil {
		return nil
	}
	wal, err := os.Stat(path + "-wal")
	cacheable := s.titles != nil && (err == nil || os.IsNotExist(err))
	if cacheable {
		if value, ok := s.titles.Load(path); ok {
			prev := value.(codexTitleStore)
			if sameFileStamp(prev.file, file) && sameFileStamp(prev.wal, wal) {
				return prev.titles
			}
		}
	}
	db, err := openEngineDB(path)
	if err != nil {
		return nil
	}
	defer db.Close()
	query := "SELECT id,coalesce(nullif(name,''),title,'') FROM threads"
	if catalog {
		query = "SELECT thread_id,coalesce(display_title,'') FROM local_thread_catalog"
	}
	rows, err := db.Query(query)
	if err != nil && !catalog {
		rows, err = db.Query("SELECT id,coalesce(title,'') FROM threads")
	}
	if err != nil {
		return nil
	}
	defer rows.Close()
	titles := make(map[string]string)
	for rows.Next() {
		var id, title string
		if rows.Scan(&id, &title) != nil {
			cacheable = false
			continue
		}
		if id != "" && title != "" {
			titles[id] = Title(title)
		}
	}
	if cacheable && rows.Err() == nil {
		s.titles.Store(path, codexTitleStore{file: file, wal: wal, titles: titles})
	}
	return titles
}

type zstdFile struct {
	io.ReadCloser
	file *os.File
}

func (z zstdFile) Close() error {
	_ = z.ReadCloser.Close()
	return z.file.Close()
}

// Open decompresses old rollouts. Offsets count decompressed bytes, which stay valid
// when Codex compresses a rollout.
func (codexSessions) Open(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil || !strings.HasSuffix(path, ".zst") {
		return f, err
	}
	decoder, err := zstd.NewReader(f)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return zstdFile{decoder.IOReadCloser(), f}, nil
}

// Codex and oneAgent add these to the user role. A complete leading envelope
// is removed while any following prompt stays. The Codex conventions follow
// AgentsView's parser (MIT, github.com/kenn-io/agentsview/internal/parser/codex.go).
var codexEnvelopes = []struct{ open, close string }{
	{"# AGENTS.md", "</INSTRUCTIONS>"},
	{"<environment_context>", "</environment_context>"},
	{"<INSTRUCTIONS>", "</INSTRUCTIONS>"},
	{taskContextOpen, taskContextClose},
	// The desktop app's own context: the page it opened and the in-app
	// browser's ambient state, each written as a message of the user role.
	{"<external_codex_apps_open_page>", "</external_codex_apps_open_page>"},
	{"<external_browser_tabs>", "</external_browser_tabs>"},
}

// Rollouts may include the tool catalog's introductory line before the list.
// Require a complete block of plugin references so literal tags remain visible.
var codexPluginBlock = regexp.MustCompile(`^<recommended_plugins>\r?\n` +
	`(?:Here is a list of plugins that are available but not installed\.\r?\n\r?\n)?` +
	`(?:- [^\r\n]+ \([A-Za-z0-9._-]+@[A-Za-z0-9._-]+\)\r?\n)+` +
	`</recommended_plugins>(?:\r?\n|$)`)

var codexInjected = []string{"<user_instructions>", "<permissions instructions>", "<skill>", "<goal_context>", "<codex_internal_context"}

// codexUserText returns what the user wrote in a message of the user role: nothing when
// Codex wrote it, or a status for an aborted turn.
func codexUserText(text string) []Event {
	rest, changed := strings.TrimLeft(text, "\r\n "), false
	for stripped := true; stripped; {
		stripped = false
		if block := codexPluginBlock.FindStringIndex(rest); block != nil {
			rest, stripped, changed = strings.TrimLeft(rest[block[1]:], "\r\n "), true, true
		}
		for _, envelope := range codexEnvelopes {
			if after, ok := strings.CutPrefix(rest, envelope.open); ok {
				if _, tail, found := strings.Cut(after, envelope.close); found {
					rest, stripped, changed = strings.TrimLeft(tail, "\r\n "), true, true
				}
			}
		}
	}
	if rest == "" {
		return nil
	}
	for _, prefix := range codexInjected {
		if strings.HasPrefix(rest, prefix) {
			return nil
		}
	}
	if strings.HasPrefix(rest, "<turn_aborted>") {
		return []Event{{Type: TypeNotice, Text: "turn interrupted"}}
	}
	for _, envelope := range codexEnvelopes {
		if strings.HasPrefix(rest, envelope.open) {
			return nil // an envelope that never closes is still not the user's
		}
	}
	if !changed {
		rest = text
	}
	return []Event{{Type: TypeUser, Text: rest}}
}

// CodexRolloutNeedsReplay reports whether this line uses a rollout feature
// that the previous collector parsed differently.
func CodexRolloutNeedsReplay(line []byte, version int) bool {
	if version < 9 && (bytes.Contains(line, []byte("::browser-complete{")) || bytes.Contains(line, []byte("mcp__cua_repl"))) {
		var meta SessionMeta
		events, _ := (codexSessions{}).ParseLine(line, &meta)
		for _, e := range events {
			if e.Kind == NoticeComputerComplete || e.Kind == ToolKindComputer {
				return true
			}
		}
	}
	if version < 6 && (bytes.Contains(line, []byte(`"input_file"`)) ||
		bytes.Contains(line, []byte(`"input_image"`)) && (bytes.Contains(line, []byte("</image>")) || bytes.Contains(line, []byte(`\u003c/image\u003e`)))) {
		return true
	}
	if version < 5 && bytes.Contains(line, []byte(codexImageExtension)) {
		var row struct {
			Type    string `json:"type"`
			Payload struct {
				Type string `json:"type"`
				Item struct {
					Type string `json:"type"`
					Kind string `json:"kind"`
				} `json:"item"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &row) == nil && row.Type == "event_msg" &&
			row.Payload.Type == "item_completed" && row.Payload.Item.Type == "Extension" && row.Payload.Item.Kind == codexImageExtension {
			return true
		}
	}
	if version < 4 && bytes.Contains(line, []byte(taskContextTag)) {
		if text, ok := codexRolloutUserText(line); ok && strings.HasPrefix(strings.TrimLeft(text, "\r\n "), taskContextOpen) {
			return true
		}
	}
	if version < 8 && bytes.Contains(line, []byte(codexScheduledAutomation)) {
		var meta SessionMeta
		(codexSessions{}).ParseLine(line, &meta)
		if meta.CodexAutomationTurn && meta.CodexOpenTurnID != "" {
			return true
		}
	}
	return version < 2 && CodexUserTextNeedsReplay(line)
}

// CodexUserTextNeedsReplay detects a user entry an older collector read
// differently: literal plugin references it stripped, and the app's own context
// it stored as something the user said. A rollout without those entries only
// needs a version stamp.
func CodexUserTextNeedsReplay(line []byte) bool {
	plugins := bytes.Contains(line, []byte("recommended_plugins"))
	appContext := bytes.Contains(line, []byte("<external_codex_apps_open_page>")) ||
		bytes.Contains(line, []byte("<external_browser_tabs>"))
	if !plugins && !appContext {
		return false
	}
	text, ok := codexRolloutUserText(line)
	if !ok {
		return false
	}
	if appContext {
		// The stored turn was the context block, and possibly a prompt after
		// it; a re-read keeps only the prompt.
		return true
	}
	parsed := codexUserText(text)
	return len(parsed) > 0 && parsed[0].Type == TypeUser &&
		strings.HasPrefix(strings.TrimLeft(parsed[0].Text, "\r\n "), "<recommended_plugins>")
}

// Codex brackets a pasted image with two input_text blocks. Only consume
// those delimiters around a real image. A path in the label is not a source.
func codexMessageText(raw json.RawMessage) string {
	if !bytes.Contains(raw, []byte(`"input_image"`)) {
		return flexibleText(raw)
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return flexibleText(raw)
	}
	var text strings.Builder
	for i := 0; i < len(items); i++ {
		if i+2 < len(items) {
			var open, mid, close struct{ Type, Text string }
			if json.Unmarshal(items[i], &open) == nil && open.Type == "input_text" &&
				(strings.HasPrefix(open.Text, "<image name=") || open.Text == "<image>") && strings.HasSuffix(open.Text, ">") &&
				json.Unmarshal(items[i+1], &mid) == nil && mid.Type == "input_image" &&
				json.Unmarshal(items[i+2], &close) == nil && close.Type == "input_text" && close.Text == "</image>" {
				text.WriteString(flexibleText(items[i+1]))
				i += 2
				continue
			}
		}
		text.WriteString(flexibleText(items[i]))
	}
	return text.String()
}

func codexRolloutUserText(line []byte) (string, bool) {
	var row struct {
		Type    string `json:"type"`
		Payload struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &row) != nil || row.Type != "response_item" || row.Payload.Type != "message" || row.Payload.Role != "user" {
		return "", false
	}
	return codexMessageText(row.Payload.Content), true
}

// CodexTitleNeedsRepair identifies truncated attachment titles in old indexes.
func CodexTitleNeedsRepair(title string) bool { return codex.HasFileHeader(title) }

// CodexTitle derives a display title from a native user message. The desktop
// attachment envelope stays in the event body, while its actual request names the
// conversation. A partial or unrecognized envelope keeps its original title.
func CodexTitle(text string) string {
	events := codexUserText(text)
	if len(events) == 0 || events[0].Type != TypeUser {
		return ""
	}
	return PromptTitle("codex", events[0].Text)
}

func (s codexSessions) ParseLine(line []byte, meta *SessionMeta) (events []Event, _ time.Time) {
	meta.CodexUserRow = CodexUserRow{}
	var row struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
		Payload   struct {
			ID              string `json:"id"`
			Type            string `json:"type"`
			TurnID          string `json:"turn_id"`
			ThreadID        string `json:"thread_id"`
			TurnAttribution struct {
				Trigger string `json:"turn_trigger"`
			} `json:"turn_attribution"`
			Item struct {
				Type      string          `json:"type"`
				ClientID  string          `json:"client_id"`
				Kind      string          `json:"kind"`
				Status    string          `json:"status"`
				SavedPath string          `json:"savedPath"`
				Result    json.RawMessage `json:"result"`
			} `json:"item"`
			MessageMetadata struct {
				TurnID string `json:"turn_id"`
			} `json:"internal_chat_message_metadata_passthrough"`
			CWD            string          `json:"cwd"`
			ParentThreadID string          `json:"parent_thread_id"`
			AgentPath      string          `json:"agent_path"`
			Source         json.RawMessage `json:"source"`
			// A fork names its source without making it a spawned child thread.
			ForkedFromID string          `json:"forked_from_id"`
			Model        string          `json:"model"`
			Effort       string          `json:"effort"`
			Role         string          `json:"role"`
			Phase        string          `json:"phase"`
			Content      json.RawMessage `json:"content"`
			// Summary is the reasoning text on response_items, but turn_context
			// writes "summary": "auto": one string, not an array. A type mismatch
			// would fail the whole line's unmarshal and lose the row's model and
			// cwd, so both shapes decode.
			Summary      textParts       `json:"summary"`
			Name         string          `json:"name"`
			Namespace    string          `json:"namespace"`
			Arguments    json.RawMessage `json:"arguments"`
			Input        json.RawMessage `json:"input"`
			CallID       string          `json:"call_id"`
			Output       json.RawMessage `json:"output"`
			Result       string          `json:"result"`
			SavedPath    string          `json:"saved_path"`
			OutputFormat string          `json:"output_format"`
			// A token_count event carries the CLI's own accounting: totals
			// accumulate over the session, last is the newest model call.
			Info *struct {
				Model           string              `json:"model"`
				TotalTokenUsage *codexUsageSnapshot `json:"total_token_usage"`
				LastTokenUsage  *codexUsageSnapshot `json:"last_token_usage"`
				Window          int64               `json:"model_context_window"`
			} `json:"info"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &row) != nil {
		return nil, time.Time{}
	}
	at := parseTime(row.Timestamp)
	p := row.Payload
	// Scheduled turns can have an answer without any user message. Preserve
	// the recorded boundary so their events do not extend an old user turn.
	if turn := meta.CodexOpenTurnID; meta.CodexAutomationTurn && turn != "" {
		defer func() {
			for i := range events {
				events[i].TurnID = turn
			}
		}()
	}
	switch row.Type {
	case "session_meta", "turn_context":
		if row.Type == "session_meta" {
			// Forked rollouts may contain a copied parent session_meta after the
			// child's own header. Its cwd/source/parent fields describe another
			// thread and cannot change this rollout's identity or relationships.
			if meta.NativeID != "" && p.ID != "" && meta.NativeID != p.ID {
				return nil, at
			}
			if meta.NativeID == "" {
				meta.NativeID = p.ID
			}
			meta.CodexMetadataVersion = CodexMetadataVersion
			if meta.InitialCWD == "" {
				meta.InitialCWD = p.CWD
			}
			meta.ParentThreadID = firstNonEmpty(p.ParentThreadID, meta.ParentThreadID)
			meta.AgentPath = firstNonEmpty(p.AgentPath, meta.AgentPath)
			// source is a string for ordinary sessions, and an object for a spawned
			// subagent. Only thread_spawn carries child-thread relationships. A
			// normal forked_from_id is a user branch, not a subagent.
			var source struct {
				Subagent struct {
					ThreadSpawn struct {
						ParentThreadID string `json:"parent_thread_id"`
						AgentPath      string `json:"agent_path"`
					} `json:"thread_spawn"`
				} `json:"subagent"`
			}
			if json.Unmarshal(p.Source, &source) == nil {
				meta.ParentThreadID = firstNonEmpty(p.ParentThreadID, source.Subagent.ThreadSpawn.ParentThreadID, meta.ParentThreadID)
				meta.AgentPath = firstNonEmpty(p.AgentPath, source.Subagent.ThreadSpawn.AgentPath, meta.AgentPath)
			}
		}
		if p.CWD != "" {
			meta.CWD = p.CWD
		}
		if p.ForkedFromID != "" {
			meta.Forked = true
		}
		if row.Type == "turn_context" {
			meta.CodexTurnID = p.TurnID
			if p.Model != "" {
				meta.Model = p.Model
			}
			if p.Effort != "" {
				meta.Effort = p.Effort
			}
		}
		return nil, at
	case "event_msg":
		// Codex's own markers of a turn's end are surer than a lone assistant message.
		switch p.Type {
		case "item_completed":
			if p.Item.Type == "UserMessage" && p.ThreadID != "" && p.ThreadID == meta.NativeID && p.TurnID != "" {
				meta.CodexUserRow = CodexUserRow{TurnID: p.TurnID, ClientID: p.Item.ClientID, Completed: true}
			}
			if p.Item.Type == "Extension" && p.Item.Kind == codexImageExtension && p.Item.Status == "completed" &&
				p.ThreadID != "" && p.ThreadID == meta.NativeID {
				if text := codexGeneratedImage(p.Item.Result, p.Item.SavedPath); text != "" {
					return []Event{{Type: TypeAssistant, Text: text}}, at
				}
			}
		case "task_started":
			meta.CodexTurnID = p.TurnID
			meta.CodexPrompt = nil
			meta.CodexOpenTurnID = p.TurnID
			// A desktop update may abort a scheduled turn, then resume it
			// without emitting the automation_run input a second time.
			resumed := p.TurnAttribution.Trigger == "app_update_resume" && meta.CodexAutomationID != ""
			meta.CodexAutomationTurn = p.TurnAttribution.Trigger == codexScheduledAutomation || resumed
			if !resumed {
				meta.CodexAutomationID = ""
			}
			meta.State = StateOpen
		case "task_complete", "turn_aborted":
			if meta.CodexPrompt != nil && (p.TurnID == "" || p.TurnID == meta.CodexPrompt.TurnID) {
				meta.CodexPrompt = nil
			}
			if meta.CodexOpenTurnID == "" || p.TurnID == "" || p.TurnID == meta.CodexOpenTurnID {
				meta.CodexOpenTurnID = ""
				meta.CodexAutomationTurn = false
				if p.Type != "turn_aborted" {
					meta.CodexAutomationID = ""
				}
				meta.State = StateDone
			}
		case "error":
			meta.State = StateFailed
		case "token_count":
			if p.Info != nil {
				model := firstNonEmpty(p.Info.Model, meta.Model)
				events := codexUsageEvents(meta, p.Info.TotalTokenUsage, p.Info.LastTokenUsage, model)
				if last := p.Info.LastTokenUsage; last != nil && len(events) > 0 {
					snapshot := ContextSnapshot{Tokens: last.usage(model).ContextTokens(), Window: p.Info.Window, Model: model}.event()
					events[0].Kind, events[0].Input = snapshot.Kind, snapshot.Input
				}
				return events, at
			}
		}
		return nil, at
	case "response_item":
	default:
		return nil, at
	}
	switch p.Type {
	case "message":
		value := codexMessageText(p.Content)
		switch {
		case value == "":
		case p.Role == "assistant":
			if title, ok := codex.BrowserCompletion(value); ok {
				return []Event{{Type: TypeNotice, Kind: NoticeComputerComplete, Text: title}}, at
			}
			event := Event{Type: TypeAssistant, Text: value}
			if p.Phase == "final_answer" {
				event.NativeMessageID = CodexForkPoint(meta.CodexTurnID)
				if meta.CodexAutomationTurn {
					if id, message, quiet, ok := codex.ScheduledReply(value); ok && (meta.CodexAutomationID == "" || meta.CodexAutomationID == id) {
						event.Text, event.Kind = message, AssistantUpdate
						if quiet {
							event.Kind = AssistantNoUpdate
						}
						event.Summary = codex.AutomationName(s.DefaultRoot(), meta.NativeID, id)
					}
				}
			}
			// Legacy rollouts without a native start marker fall back to reply phase.
			if meta.CodexOpenTurnID == "" && (p.Phase == "final_answer" || p.Phase == "") {
				meta.State = StateDone
			}
			return []Event{event}, at
		case p.Role == "user":
			events = codexUserText(value)
			if len(events) > 0 && events[0].Type == TypeUser {
				meta.CodexUserRow = CodexUserRow{TurnID: p.MessageMetadata.TurnID}
				meta.State = StateOpen
			}
			return events, at
		}
	case "image_generation_call":
		value := p.SavedPath
		if value == "" && p.Result != "" {
			value = p.Result
			if !strings.HasPrefix(value, "data:") && !strings.HasPrefix(value, "/") && !strings.HasPrefix(value, "https://") {
				format := firstNonEmpty(p.OutputFormat, "png")
				if format == "jpg" {
					format = "jpeg"
				}
				value = "data:image/" + format + ";base64," + value
			}
		}
		if value != "" {
			return []Event{{Type: TypeAssistant, Text: imageMarkdown(value)}}, at
		}
	case "reasoning":
		// Only the summary is readable; the reasoning itself is encrypted and dropped.
		parts := make([]string, 0, len(p.Summary))
		for _, part := range p.Summary {
			parts = append(parts, part.Text)
		}
		if len(parts) > 0 {
			meta.State = StateOpen
			return []Event{{Type: TypeThinking, Text: strings.Join(parts, "\n")}}, at
		}
	case "function_call", "custom_tool_call":
		input := p.Arguments
		if len(input) == 0 {
			input = p.Input
		}
		meta.State = StateOpen
		if p.Name == "request_user_input" {
			meta.State = StateAsking
		}
		event := Event{Type: TypeToolUse, Tool: p.Name, CallID: p.CallID, Input: codexToolInput(input)}
		if title, ok := codex.ComputerActivity(p.Namespace, p.Name, event.Input); ok {
			event.Kind, event.Summary = ToolKindComputer, title
		}
		return []Event{event}, at
	case "function_call_output", "custom_tool_call_output":
		meta.State = StateOpen
		output := flexibleText(p.Output)
		if meta.CodexAutomationTurn && p.Type == "function_call_output" &&
			(p.Name == "automation_run" && p.Namespace == "agent" || p.Name == "automation_update" && p.Namespace == "codex_app") {
			if id, prompt, ok := codex.ScheduledPrompt(output); ok {
				meta.CodexAutomationID = id
				return []Event{{Type: TypeNotice, Kind: NoticeScheduledTask, Text: prompt,
					Summary: codex.AutomationName(s.DefaultRoot(), meta.NativeID, id)}}, at
			}
		}
		return []Event{{Type: TypeToolResult, CallID: p.CallID, Output: output, IsError: codexFailed(p.Output, output)}}, at
	}
	return nil, at
}

// Codex stores function arguments as a JSON document inside a JSON string.
func codexToolInput(raw json.RawMessage) json.RawMessage {
	var text string
	if json.Unmarshal(raw, &text) == nil && json.Valid([]byte(text)) {
		return json.RawMessage(text)
	}
	return raw
}

var codexExitCode = regexp.MustCompile(`(?m)^(?:Exit code: |Process exited with code )(\d+)`)

// codexFailed reads a command's failure from its output: the exit code Codex prints in
// the text, or the metadata of an older rollout.
func codexFailed(raw json.RawMessage, text string) bool {
	var object struct {
		Metadata struct {
			ExitCode *int `json:"exit_code"`
		} `json:"metadata"`
		Success *bool `json:"success"`
	}
	if json.Unmarshal(raw, &object) == nil {
		if object.Success != nil && !*object.Success {
			return true
		}
		if code := object.Metadata.ExitCode; code != nil && *code != 0 {
			return true
		}
	}
	m := codexExitCode.FindStringSubmatch(text)
	return m != nil && m[1] != "0"
}

// textParts decodes either of the two shapes Codex writes for a "summary" field:
// the array of text parts on a reasoning response_item, or the single string
// ("auto") on a turn_context. Anything else decodes to nothing rather than
// failing the line that carried it.
type textParts []struct {
	Text string `json:"text"`
}

func (p *textParts) UnmarshalJSON(data []byte) error {
	var parts []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &parts); err == nil {
		*p = parts
		return nil
	}
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		if one == "" {
			*p = nil
		} else {
			*p = []struct {
				Text string `json:"text"`
			}{{Text: one}}
		}
		return nil
	}
	*p = nil
	return nil
}

// codexUsageSnapshot is one token_count payload. Codex's input_tokens includes the
// cached tokens, so the uncached input is what is left after subtracting them; the
// cached tokens become CacheRead. Output already includes reasoning output
// (total = input + output), and cache-write tokens are not billed separately by
// current OpenAI SKUs, so they stay in Input, as multica accounts them.
type codexUsageSnapshot struct {
	Input           int64 `json:"input_tokens"`
	Output          int64 `json:"output_tokens"`
	CachedInput     int64 `json:"cached_input_tokens"`
	CacheReadInput  int64 `json:"cache_read_input_tokens"`
	CacheReadTokens int64 `json:"cache_read_tokens"`
}

func (s *codexUsageSnapshot) usage(model string) TokenUsage {
	cached := s.CachedInput
	if cached == 0 {
		cached = s.CacheReadInput
	}
	if cached == 0 {
		cached = s.CacheReadTokens
	}
	input := s.Input - cached
	if input < 0 {
		input, cached = s.Input, 0
	}
	return TokenUsage{Model: model, Input: input, Output: s.Output, CacheRead: cached}
}

func (s codexUsageSnapshot) zero() bool {
	return s.Input == 0 && s.Output == 0 && s.CachedInput == 0 && s.CacheReadInput == 0 && s.CacheReadTokens == 0
}

// codexUsageEvents turns one token_count line into at most one usage event.
// A line that carries a total is cumulative and wins over the last snapshot it
// also carries: only the growth since the last total is recorded, less the
// per-call usage recorded after it, which this total includes again. A per-call
// snapshot is one model call and is recorded once; the same snapshot arriving a
// second time is a repeat. The two baselines are kept apart, so a file that
// reports one shape and later the other counts every call once.
func codexUsageEvents(meta *SessionMeta, total, last *codexUsageSnapshot, model string) []Event {
	if total != nil && !total.zero() {
		return codexTotalUsage(meta, total.usage(model))
	}
	if last != nil && !last.zero() {
		return codexLastUsage(meta, last.usage(model))
	}
	return nil
}

func codexTotalUsage(meta *SessionMeta, now TokenUsage) []Event {
	// A fork's first total is the parent's cumulative at the fork; the parent's
	// own file already recorded those calls. It is the baseline, not usage.
	if meta.Forked && !meta.UsageTotal {
		meta.UsageTotalLast = now
		meta.UsagePending = TokenUsage{}
		meta.UsageTotal = true
		return nil
	}
	// The pending part was already recorded as per-call usage and is inside this
	// total too, so it is not new. A total below the baseline (a file replaced
	// under the same id) restarts the count instead of going negative.
	delta := usageDiff(now, usageSum(meta.UsageTotalLast, meta.UsagePending))
	meta.UsageTotalLast = now
	meta.UsagePending = TokenUsage{}
	meta.UsageTotal = true
	if delta == (TokenUsage{}) {
		return nil
	}
	delta.Model = now.Model
	return []Event{{Type: TypeUsage, Usage: &delta}}
}

func codexLastUsage(meta *SessionMeta, now TokenUsage) []Event {
	if now == meta.UsageLast {
		return nil
	}
	meta.UsageLast = now
	meta.UsagePending = usageSum(meta.UsagePending, now)
	return []Event{{Type: TypeUsage, Usage: &now}}
}

// usageSum adds two counters token by token, ignoring the model.
func usageSum(a, b TokenUsage) TokenUsage {
	return TokenUsage{
		Input: a.Input + b.Input, Output: a.Output + b.Output,
		CacheRead: a.CacheRead + b.CacheRead, CacheWrite: a.CacheWrite + b.CacheWrite,
	}
}

// usageDiff is a - b, token by token, never negative.
func usageDiff(a, b TokenUsage) TokenUsage {
	return TokenUsage{
		Input: max(0, a.Input-b.Input), Output: max(0, a.Output-b.Output),
		CacheRead: max(0, a.CacheRead-b.CacheRead), CacheWrite: max(0, a.CacheWrite-b.CacheWrite),
	}
}
