package engine

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type agySessions struct{ plainFiles }

// AgyToolOutputVersion changes when an already parsed transcript row means
// something else, so the collector reads it again. Version 1 reads the
// MODEL/GENERIC rows as the tool results they are; before it, every one was an
// assistant reply. Version 2 removes agy's own timestamps from those results.
// Version 3 retains native media and error-only rows.
const AgyToolOutputVersion = 3

func (agySessions) WatchPlan() SessionWatchPlan {
	return SessionWatchPlan{
		Trees:       []string{"brain"},
		Transcripts: []string{"brain/*/.system_generated/logs/transcript_full.jsonl", "brain/*/.system_generated/logs/transcript.jsonl"},
		Sidecars:    []string{"conversation_summaries.db", "conversation_summaries.db-wal", "history.jsonl", "cache/last_conversations.json"},
	}
}

func (agySessions) DefaultRoot() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

// agy encrypts its conversation stream. Its brain transcript is the plaintext record;
// the workspace comes from two index files, the cache being newer.
func (agySessions) Discover(root string) ([]SessionFile, error) {
	entries, err := os.ReadDir(filepath.Join(root, "brain"))
	if err != nil {
		// A conversation database may outlive the transcript's directory.
		entries = nil
	}
	var files []SessionFile
	for _, entry := range entries {
		dir := filepath.Join(root, "brain", entry.Name(), ".system_generated", "logs")
		// The compact transcript truncates long replies, including their Markdown.
		for _, name := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
			path := filepath.Join(dir, name)
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() &&
				(name != "transcript_full.jsonl" || info.Size() > 0) {
				files = append(files, SessionFile{NativeID: entry.Name(), Path: path})
				break
			}
		}
	}
	// Newer transcripts carry each model row's tokens, but older sessions kept
	// them only in the conversation database, whose protobuf steps are the only
	// record of what a call cost. A separate usage source holds them so the
	// transcript's byte offsets stay put.
	if dbs, err := filepath.Glob(filepath.Join(root, "conversations", "*.db")); err == nil {
		for _, path := range dbs {
			id := strings.TrimSuffix(filepath.Base(path), ".db")
			if id == "" {
				continue
			}
			files = append(files, SessionFile{
				NativeID: id + "/usage", Path: path, Parent: id, Compressed: true,
			})
		}
	}
	agySessions{}.RefreshMetadata(root, files)
	return files, nil
}

func (agySessions) RefreshMetadata(root string, files []SessionFile) {
	summaries := agySummaries(root)
	workspaces := agyWorkspaces(root, summaries)
	for i := range files {
		if parent := files[i].Parent; parent != "" {
			// A usage sidecar belongs to its conversation's workspace.
			files[i].CWD = workspaces[parent]
			continue
		}
		id := files[i].NativeID
		files[i].CWD = workspaces[id]
		files[i].Title = summaries[id].title
		files[i].State = summaries[id].state
	}
}

// Open reads a transcript, or renders a conversation database's model calls as
// one synthetic line each. The lines follow step order and only append as agy
// records calls, so an offset read later still lands on the same call.
func (agySessions) Open(path string) (io.ReadCloser, error) {
	if !strings.HasSuffix(path, ".db") {
		return os.Open(path)
	}
	data, err := agyUsageLines(path)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// agyUsageLine is one synthetic usage line. Source names the shape so the
// transcript parser can tell it from agy's own rows.
type agyUsageLine struct {
	Source    string      `json:"source"`
	CreatedAt string      `json:"created_at"`
	Usage     *TokenUsage `json:"usage"`
	UsageID   string      `json:"usage_id"`
}

// agyUsageLines reads the conversation database's model steps. agy writes them as
// protobuf blobs; the token counts are field 9 of a step (2 input, 3 output,
// 5 cache read) and the call id is field 11 of that record. The model a session
// used is field 19 inside a generation record in gen_metadata.
func agyUsageLines(path string) ([]byte, error) {
	db, err := openEngineDB(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	model := agyUsageModel(db)
	rows, err := db.Query(`SELECT metadata FROM steps WHERE step_type = 15 ORDER BY idx`)
	if err != nil {
		// A database from before agy recorded model steps has nothing to add.
		return nil, nil
	}
	defer rows.Close()
	var out bytes.Buffer
	for rows.Next() {
		var meta []byte
		if rows.Scan(&meta) != nil {
			continue
		}
		at, usage, id := agyStepUsage(meta)
		if usage == nil || (usage.Input == 0 && usage.Output == 0 && usage.CacheRead == 0) {
			continue
		}
		usage.Model = model
		line, err := json.Marshal(agyUsageLine{Source: "USAGE", CreatedAt: at.Format(time.RFC3339Nano), Usage: usage, UsageID: id})
		if err != nil {
			continue
		}
		out.Write(line)
		out.WriteByte('\n')
	}
	return out.Bytes(), nil
}

// agyUsageModel takes the model id from the generation records. agy stores one
// model per conversation, so the first record that names one is the session's.
func agyUsageModel(db *sql.DB) string {
	rows, err := db.Query(`SELECT data FROM gen_metadata`)
	if err != nil {
		return ""
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if rows.Scan(&data) != nil {
			continue
		}
		for _, generation := range agyProtoFields(data) {
			if generation.num != 1 {
				continue
			}
			for _, field := range agyProtoFields(generation.data) {
				if field.num == 19 && len(field.data) > 0 {
					return string(field.data)
				}
			}
		}
	}
	return ""
}

// agyStepUsage takes a model step's time and tokens. Field 1 is the step's time
// {seconds, nanos}; field 9 is its usage record.
func agyStepUsage(meta []byte) (time.Time, *TokenUsage, string) {
	var at time.Time
	var usage *TokenUsage
	var id string
	for _, field := range agyProtoFields(meta) {
		switch field.num {
		case 1:
			var sec, nano int64
			for _, part := range agyProtoFields(field.data) {
				switch part.num {
				case 1:
					sec = int64(part.val)
				case 2:
					nano = int64(part.val)
				}
			}
			if sec > 0 {
				at = time.Unix(sec, nano).UTC()
			}
		case 9:
			u := &TokenUsage{}
			for _, part := range agyProtoFields(field.data) {
				switch part.num {
				case 2:
					u.Input = int64(part.val)
				case 3:
					u.Output = int64(part.val)
				case 5:
					u.CacheRead = int64(part.val)
				case 11:
					id = string(part.data)
				}
			}
			usage = u
		}
	}
	return at, usage, id
}

// agyProtoField is one field of a schemaless protobuf message.
type agyProtoField struct {
	num  int
	wire int
	val  uint64
	data []byte
}

// agyProtoFields walks a protobuf message without its schema. Groups are not
// used by agy's records, so a group ends the walk.
func agyProtoFields(buf []byte) []agyProtoField {
	var out []agyProtoField
	for len(buf) > 0 {
		tag, n := agyProtoVarint(buf)
		if n == 0 {
			return out
		}
		buf = buf[n:]
		field := agyProtoField{num: int(tag >> 3), wire: int(tag & 7)}
		switch field.wire {
		case 0:
			val, n := agyProtoVarint(buf)
			if n == 0 {
				return out
			}
			field.val, buf = val, buf[n:]
		case 1:
			if len(buf) < 8 {
				return out
			}
			buf = buf[8:]
		case 2:
			size, n := agyProtoVarint(buf)
			if n == 0 || size > uint64(len(buf)-n) {
				return out
			}
			buf = buf[n:]
			field.data, buf = buf[:size], buf[size:]
		case 5:
			if len(buf) < 4 {
				return out
			}
			buf = buf[4:]
		default:
			return out
		}
		out = append(out, field)
	}
	return out
}

func agyProtoVarint(buf []byte) (uint64, int) {
	var val uint64
	for i := 0; i < len(buf) && i < 10; i++ {
		b := buf[i]
		val |= uint64(b&0x7f) << (7 * i)
		if b < 0x80 {
			return val, i + 1
		}
	}
	return 0, 0
}

// agySummary is what agy's summaries database says about a conversation: the name it
// gave it, the workspace it ran in, and whether it is running now. The database is
// newer than the transcript, and the transcript alone cannot tell a turn's end from a
// step that merely finished.
type agySummary struct {
	title     string
	workspace string
	state     string
}

// agySummaries reads agy's summaries database. A title appears after the first turn
// ends, so a session may have none yet, and an aborted one keeps only the preview agy
// recorded from the first request.
func agySummaries(root string) map[string]agySummary {
	out := map[string]agySummary{}
	path := filepath.Join(root, "conversation_summaries.db")
	if _, err := os.Stat(path); err != nil {
		return out
	}
	db, err := openEngineDB(path)
	if err != nil {
		return out
	}
	defer db.Close()
	// COALESCE keeps a row that predates one of the newer columns: a NULL in any of
	// them would make Scan skip the whole row, title included.
	rows, err := db.Query(`SELECT conversation_id, COALESCE(title, ''), COALESCE(preview, ''), COALESCE(workspace_uris, ''), COALESCE(status, ''), COALESCE(not_fully_idle, 0) FROM conversation_summaries`)
	if err != nil {
		// An older database has only the name columns.
		rows, err = db.Query(`SELECT conversation_id, COALESCE(title, ''), COALESCE(preview, ''), '', '', 0 FROM conversation_summaries`)
		if err != nil {
			return out
		}
	}
	defer rows.Close()
	for rows.Next() {
		var id, title, preview, workspaceURIs, status string
		var notIdle int64
		if rows.Scan(&id, &title, &preview, &workspaceURIs, &status, &notIdle) != nil || id == "" {
			continue
		}
		if title == "" {
			title = preview
		}
		summary := agySummary{workspace: agyWorkspace(workspaceURIs)}
		if title != "" {
			summary.title = Title(title)
		}
		if status == "CASCADE_RUN_STATUS_RUNNING" || notIdle != 0 {
			// StateRunning, not open: an open state goes stale after ActiveWindow even
			// while a long tool keeps the transcript unchanged.
			summary.state = StateRunning
		}
		out[id] = summary
	}
	return out
}

// agyWorkspace takes the first workspace URI agy recorded. It is a file:// URI in
// agy's own format, and the path is what the collector needs.
func agyWorkspace(uris string) string {
	var list []string
	if json.Unmarshal([]byte(uris), &list) != nil {
		return ""
	}
	for _, raw := range list {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if u.Scheme == "file" {
			return u.Path
		}
		if u.Scheme != "" {
			return raw
		}
	}
	return ""
}

func agyWorkspaces(root string, summaries map[string]agySummary) map[string]string {
	out := map[string]string{}
	if f, err := os.Open(filepath.Join(root, "history.jsonl")); err == nil {
		defer f.Close()
		reader := bufio.NewReader(f)
		for {
			line, err := reader.ReadBytes('\n')
			var row struct {
				ConversationID string `json:"conversationId"`
				Workspace      string `json:"workspace"`
			}
			if json.Unmarshal(line, &row) == nil && row.ConversationID != "" && row.Workspace != "" {
				out[row.ConversationID] = row.Workspace
			}
			if err != nil {
				break
			}
		}
	}
	if data, err := os.ReadFile(filepath.Join(root, "cache", "last_conversations.json")); err == nil {
		var byWorkspace map[string]string
		if json.Unmarshal(data, &byWorkspace) == nil {
			for workspace, id := range byWorkspace {
				out[id] = workspace
			}
		}
	}
	// The summaries database covers conversations the two index files have forgotten.
	for id, summary := range summaries {
		if out[id] == "" && summary.workspace != "" {
			out[id] = summary.workspace
		}
	}
	return out
}

type agyMedia struct {
	MIME string `json:"mime_type"`
	URI  string `json:"uri"`
}

func agyWithMedia(text string, media []agyMedia) string {
	if len(media) == 0 {
		return text
	}
	for _, item := range media {
		source := item.URI
		if strings.HasPrefix(item.MIME, "image/") {
			text += "\n\n" + imageMarkdown(source)
		} else if source != "" {
			// Keep the recorded reference as text. A link alone does not
			// authorize reading or publishing an arbitrary document.
			text += "\n\n附件 (" + item.MIME + "): " + source
		}
	}
	return strings.TrimSpace(text)
}

func (agySessions) ParseLine(line []byte, meta *SessionMeta) ([]Event, time.Time) {
	var row struct {
		StepIndex    int             `json:"step_index"`
		Source       string          `json:"source"`
		Type         string          `json:"type"`
		CreatedAt    string          `json:"created_at"`
		Status       string          `json:"status"`
		Model        string          `json:"model"`
		InputTokens  int64           `json:"input_tokens"`
		OutputTokens int64           `json:"output_tokens"`
		CacheRead    int64           `json:"cache_read_tokens"`
		Content      json.RawMessage `json:"content"`
		Error        string          `json:"error"`
		Media        []agyMedia      `json:"media"`
		Thinking     json.RawMessage `json:"thinking"`
		Usage        *TokenUsage     `json:"usage"`
		UsageID      string          `json:"usage_id"`
		ToolCalls    []struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"args"`
		} `json:"tool_calls"`
	}
	if json.Unmarshal(line, &row) != nil {
		return nil, time.Time{}
	}
	at := parseTime(row.CreatedAt)
	if row.Source == "USAGE" && row.Usage != nil {
		if row.Usage.Model != "" {
			meta.Model = row.Usage.Model
		}
		return []Event{{Type: TypeUsage, Usage: row.Usage, UsageID: row.UsageID}}, at
	}
	content := flexibleText(row.Content)
	var events []Event
	switch row.Source {
	case "USER_EXPLICIT":
		// A row that carries only agy's own metadata has no user turn, so it must not
		// reopen a finished session.
		if text := agyUserText(content, row.Media...); text != "" {
			meta.State = StateOpen
			events = append(events, Event{Type: TypeUser, Text: text})
		}
	case "MODEL":
		// agy records on each model row the model it ran and the tokens the call
		// spent. Without this the session had no model and no usage at all.
		if row.Model != "" {
			meta.Model = row.Model
		}
		if row.InputTokens > 0 || row.OutputTokens > 0 || row.CacheRead > 0 {
			events = append(events, Event{Type: TypeUsage, UsageID: fmt.Sprintf("step-%d", row.StepIndex), Usage: &TokenUsage{
				Model: row.Model, Input: row.InputTokens, Output: row.OutputTokens, CacheRead: row.CacheRead,
			}})
		}
		// Thinking and tool calls belong to every status: a running tool or a failed
		// step still happened.
		if thinking := flexibleText(row.Thinking); thinking != "" {
			events = append(events, Event{Type: TypeThinking, Text: thinking})
		}
		if row.Type == "GENERIC" {
			// A GENERIC row is a tool's return value, not the model's words: agy
			// writes one per call, headed by its own Created/Completed times. The
			// status is the call's, so neither a finished nor a failed call ends
			// the turn.
			if meta.State != StateFailed {
				meta.State = StateOpen
			}
			if row.Status == "RUNNING" {
				// A backgrounded call reaches its transcript only as "running", and
				// its result never follows. A notice keeps the call open, so a
				// result that does arrive still pairs with it.
				if text := agyToolOutput(content); text != "" {
					events = append(events, Event{Type: TypeNotice, Text: text})
				}
				return events, at
			}
			// A non-zero exit is the command's failure even though agy marks the
			// call itself DONE, as its live step updates do.
			output := agyWithMedia(agyToolOutput(content), row.Media)
			events = append(events, Event{
				Type: TypeToolResult, Output: output,
				IsError: row.Status == "ERROR" || row.Status == "INVALID" || agyCommandFailed(output),
			})
			return events, at
		}
		switch row.Status {
		case "RUNNING":
			// A step still running is not the turn's reply; its text is progress
			// chatter, such as a tool running in the background.
			meta.State = StateOpen
			if content != "" {
				events = append(events, Event{Type: TypeNotice, Text: content})
			}
		case "ERROR", "INVALID":
			// agy records the failure's own words in content, not the model's reply.
			meta.State = StateFailed
			if content != "" {
				events = append(events, Event{Type: TypeError, Text: content})
			}
		default:
			// A finished reply with words and no tool call ends the turn.
			meta.State = StateOpen
			if content != "" && len(row.ToolCalls) == 0 {
				meta.State = StateDone
			}
			if content != "" {
				events = append(events, Event{Type: TypeAssistant, Text: content})
			}
		}
		for _, call := range row.ToolCalls {
			// The transcript keeps no call id or output for a tool, so the event
			// carries what it does: the name, the canonical Kind and Summary, and
			// the arguments. Canonicalize assigns a CallID later.
			events = append(events, toolUseFor(agyDriver{}, call.Name, "", call.Args))
		}
	case "SYSTEM":
		// A notice after a failure does not make the failure go away.
		if meta.State != StateFailed {
			meta.State = StateOpen
		}
		if row.Type == "ERROR_MESSAGE" && row.Error != "" && !strings.Contains(content, row.Error) {
			content = strings.TrimSpace(content + "\n" + row.Error)
		}
		if content != "" {
			events = append(events, Event{Type: TypeNotice, Tool: row.Type, Text: content})
		}
	}
	return events, at
}

// Agy saves the branch's historical images next to fresh attachments in the
// native user row. The history header identifies those already in the branch.
func agyHistoryImageCount(body string) int {
	const open = "<oneagent-task-context>"
	for rest := strings.TrimSpace(body); strings.HasPrefix(rest, open); {
		block, next, ok := strings.Cut(rest[len(open):], "</oneagent-task-context>")
		if !ok {
			break
		}
		first, _, _ := strings.Cut(strings.TrimSpace(block), "\n")
		if number, found := strings.CutPrefix(first, "oneagent-history-images: "); found {
			count, err := strconv.Atoi(number)
			if err == nil && count > 0 {
				return count
			}
		}
		rest = strings.TrimSpace(next)
	}
	return 0
}

func agyUserText(content string, media ...agyMedia) string {
	body := agyUserBody(content)
	if len(media) > 0 {
		count := agyHistoryImageCount(body)
		media = media[min(count, len(media)):]
	}
	return agyWithMedia(StripTaskContext(body), media)
}

// Agy wraps the request with session metadata that is separate from the user's words.

func agyUserBody(content string) string {
	text := strings.TrimSpace(content)
	rest := text
	for {
		next, ok := agyCutContextPrefix(rest)
		if !ok {
			break
		}
		rest = next
	}
	if !strings.HasPrefix(rest, "<USER_REQUEST>") {
		// A row that is only agy's context has no user words. Anything else is passed
		// through as written, even when it merely mentions the tag.
		if strings.TrimSpace(rest) == "" {
			return ""
		}
		return content
	}
	rest = strings.TrimPrefix(rest, "<USER_REQUEST>")
	// Context blocks after the request are agy's, even when they contain a closing tag
	// of their own; strip them before looking for the request's end.
	body := rest
	for {
		next, ok := agyCutContextSuffix(body)
		if !ok {
			break
		}
		body = next
	}
	// A prompt that mentions the closing tag itself stays whole, so cut at the last one.
	if end := strings.LastIndex(body, "</USER_REQUEST>"); end >= 0 {
		return strings.TrimSpace(body[:end])
	}
	// An unclosed request has no end to tell agy's context from the user's words, so
	// keep the row as it was written.
	return strings.TrimSpace(rest)
}

// agyToolOutput is what a tool returned, without agy's framing: the Created
// At/Completed At header a GENERIC row opens with (a call's own timestamps can
// repeat the pair), and the instructions a backgrounded call appends for the
// model. Only a line whose value is a timestamp is a header, so a tool that
// prints these words itself keeps them.
func agyToolOutput(content string) string {
	for {
		line, rest, ok := strings.Cut(content, "\n")
		if !ok {
			break
		}
		stamp, header := "", false
		for _, prefix := range [...]string{"Created At: ", "Completed At: "} {
			if value, found := strings.CutPrefix(line, prefix); found {
				stamp, header = value, true
				break
			}
		}
		if !header || parseTime(stamp).IsZero() {
			break
		}
		content = rest
	}
	if cut := strings.Index(content, "\nYOU MUST TAKE ONE OF THE FOLLOWING"); cut >= 0 {
		content = content[:cut]
	}
	return strings.TrimSpace(content)
}

// agyCutContextPrefix removes one complete context block from the start of text.
func agyCutContextPrefix(text string) (string, bool) {
	text = strings.TrimLeftFunc(text, unicode.IsSpace)
	for _, tag := range [...]string{"USER_SETTINGS_CHANGE", "ADDITIONAL_METADATA"} {
		open, close := "<"+tag+">", "</"+tag+">"
		if !strings.HasPrefix(text, open) {
			continue
		}
		if end := strings.Index(text, close); end >= 0 {
			return text[end+len(close):], true
		}
	}
	return text, false
}

// agyCutContextSuffix removes one complete context block from the end of text.
func agyCutContextSuffix(text string) (string, bool) {
	text = strings.TrimRightFunc(text, unicode.IsSpace)
	for _, tag := range [...]string{"USER_SETTINGS_CHANGE", "ADDITIONAL_METADATA"} {
		open, close := "<"+tag+">", "</"+tag+">"
		if !strings.HasSuffix(text, close) {
			continue
		}
		if start := strings.LastIndex(text, open); start >= 0 {
			return text[:start], true
		}
	}
	return text, false
}
