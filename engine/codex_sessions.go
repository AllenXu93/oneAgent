package engine

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

type codexSessions struct{}

func (codexSessions) DefaultRoot() string {
	if dir := os.Getenv("CODEX_HOME"); dir != "" {
		return dir
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".codex")
}

var codexUUID = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func (codexSessions) Discover(root string) ([]SessionFile, error) {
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
	titles := codexTitles(root)
	for id, file := range byID {
		file.Title = titles[id]
		byID[id] = file
	}
	files := make([]SessionFile, 0, len(byID))
	for _, file := range byID {
		files = append(files, file)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].NativeID < files[j].NativeID })
	return files, nil
}

// codexTitles reads the name codex gives a thread. The desktop app keeps its current
// catalog in sqlite/codex*.db; older versions kept a name and the first message in
// state_*.sqlite. Either store may be missing, and a title is a nicety: any failure
// means no name, and the first user message names the session instead.
func codexTitles(root string) map[string]string {
	out := map[string]string{}
	states, _ := filepath.Glob(filepath.Join(root, "state_*.sqlite"))
	for _, path := range states {
		db, err := openEngineDB(path)
		if err != nil {
			continue
		}
		rows, err := db.Query(`SELECT id, coalesce(name, ''), title FROM threads`)
		if err != nil {
			rows, err = db.Query(`SELECT id, '', title FROM threads`)
		}
		if err == nil {
			for rows.Next() {
				var id, name, title string
				if rows.Scan(&id, &name, &title) != nil || id == "" {
					continue
				}
				if name != "" {
					title = name
				}
				if title != "" {
					out[id] = Title(title)
				}
			}
			rows.Close()
		}
		_ = db.Close()
	}
	// The catalog is newer, so its name replaces the older store's.
	catalogs, _ := filepath.Glob(filepath.Join(root, "sqlite", "codex*.db"))
	for _, path := range catalogs {
		db, err := openEngineDB(path)
		if err != nil {
			continue
		}
		rows, err := db.Query(`SELECT thread_id, display_title FROM local_thread_catalog`)
		if err == nil {
			for rows.Next() {
				var id, title string
				if rows.Scan(&id, &title) == nil && id != "" && title != "" {
					out[id] = Title(title)
				}
			}
			rows.Close()
		}
		_ = db.Close()
	}
	return out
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

// Codex adds these to the user role itself; they are not what the user typed. What is
// dropped follows AgentsView's parser (MIT, github.com/kenn-io/agentsview,
// internal/parser/codex.go). A complete envelope at the start of a message goes and any
// prompt after it stays; a message that is only one of the others goes whole.
var codexEnvelopes = []struct{ open, close string }{
	{"# AGENTS.md", "</INSTRUCTIONS>"},
	{"<environment_context>", "</environment_context>"},
	{"<INSTRUCTIONS>", "</INSTRUCTIONS>"},
	{"<recommended_plugins>", "</recommended_plugins>"},
}

var codexInjected = []string{"<user_instructions>", "<permissions instructions>", "<skill>", "<goal_context>", "<codex_internal_context"}

// codexUserText returns what the user wrote in a message of the user role: nothing when
// Codex wrote it, or a status for an aborted turn.
func codexUserText(text string) []Event {
	rest, changed := strings.TrimLeft(text, "\r\n "), false
	for stripped := true; stripped; {
		stripped = false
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

func (codexSessions) ParseLine(line []byte, meta *SessionMeta) ([]Event, time.Time) {
	var row struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
		Payload   struct {
			Type    string `json:"type"`
			CWD     string `json:"cwd"`
			Model   string `json:"model"`
			Effort  string `json:"effort"`
			Role    string `json:"role"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			Summary []struct {
				Text string `json:"text"`
			} `json:"summary"`
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Input     json.RawMessage `json:"input"`
			CallID    string          `json:"call_id"`
			Output    json.RawMessage `json:"output"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &row) != nil {
		return nil, time.Time{}
	}
	at := parseTime(row.Timestamp)
	p := row.Payload
	switch row.Type {
	case "session_meta", "turn_context":
		if p.CWD != "" {
			meta.CWD = p.CWD
		}
		if row.Type == "turn_context" {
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
		case "task_started":
			meta.State = StateOpen
		case "task_complete", "turn_aborted":
			meta.State = StateDone
		case "error":
			meta.State = StateFailed
		}
		return nil, at
	case "response_item":
	default:
		return nil, at
	}
	switch p.Type {
	case "message":
		var text strings.Builder
		for _, block := range p.Content {
			text.WriteString(block.Text)
		}
		value := text.String()
		switch {
		case value == "":
		case p.Role == "assistant":
			meta.State = StateDone
			return []Event{{Type: TypeAssistant, Text: value}}, at
		case p.Role == "user":
			events := codexUserText(value)
			if len(events) > 0 && events[0].Type == "user" {
				meta.State = StateOpen
			}
			return events, at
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
		return []Event{{Type: TypeToolUse, Tool: p.Name, CallID: p.CallID, Input: codexToolInput(input)}}, at
	case "function_call_output", "custom_tool_call_output":
		meta.State = StateOpen
		output := flexibleText(p.Output)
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
