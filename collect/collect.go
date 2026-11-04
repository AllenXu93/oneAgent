// Package collect reads the session files agent CLIs write for themselves, whoever
// started the session.
//
// These are small readers on purpose: they take what a transcript needs and ignore
// the rest. The formats were checked against AgentsView's parsers and test samples
// (MIT, github.com/kenn-io/agentsview, internal/parser); no code is copied from it.
package collect

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
)

const titleLimit = 300

// Source is one session's file. All three formats are append-only JSONL, so a byte
// offset is a stable position. Offsets count decompressed bytes, which stay valid
// when Codex compresses an old rollout.
type Source struct {
	Engine   string
	NativeID string
	Path     string
	// CWD is set when it comes from outside the session file.
	CWD string
}

// Meta accumulates a session's metadata across incremental reads.
type Meta struct {
	CWD     string    `json:"cwd,omitempty"`
	Title   string    `json:"title,omitempty"`
	Started time.Time `json:"started,omitzero"`
}

// Record is an event with its position. (Offset, Index) identifies it, so writing the
// same record twice has no effect.
type Record struct {
	Offset int64
	Index  int
	Event  engine.Event
}

// Discover lists the session files on this machine.
func Discover(cfg config.Config) ([]Source, error) {
	var sources []Source
	claude, err := filepath.Glob(filepath.Join(cfg.Collect.ClaudeDir, "projects", "*", "*.jsonl"))
	if err != nil {
		return nil, err
	}
	for _, path := range claude {
		id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		sources = append(sources, Source{Engine: "claude", NativeID: id, Path: path})
	}
	sources = append(sources, discoverCodex(cfg.Collect.CodexDir)...)
	sources = append(sources, discoverAgy(cfg.Collect.AgyDir)...)
	return sources, nil
}

var codexUUID = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func discoverCodex(root string) []Source {
	byID := map[string]Source{}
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
			if existing, ok := byID[id]; !ok || (strings.HasSuffix(existing.Path, ".zst") && !compressed) {
				byID[id] = Source{Engine: "codex", NativeID: id, Path: path}
			}
			return nil
		})
	}
	sources := make([]Source, 0, len(byID))
	for _, source := range byID {
		sources = append(sources, source)
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].NativeID < sources[j].NativeID })
	return sources
}

// agy encrypts its conversation stream. Its brain transcript is the plaintext record;
// the workspace comes from two index files, the cache being newer.
func discoverAgy(root string) []Source {
	entries, err := os.ReadDir(filepath.Join(root, "brain"))
	if err != nil {
		return nil
	}
	workspaces := agyWorkspaces(root)
	var sources []Source
	for _, entry := range entries {
		path := filepath.Join(root, "brain", entry.Name(), ".system_generated", "logs", "transcript.jsonl")
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		sources = append(sources, Source{Engine: "agy", NativeID: entry.Name(), Path: path, CWD: workspaces[entry.Name()]})
	}
	return sources
}

func agyWorkspaces(root string) map[string]string {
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
	return out
}

// Read returns up to limit lines' worth of records after offset, and the next offset.
// A line without its newline is still being written and is left for the next read.
func Read(source Source, offset int64, limit int, meta *Meta) ([]Record, int64, error) {
	if source.CWD != "" {
		meta.CWD = source.CWD
	}
	f, err := os.Open(source.Path)
	if err != nil {
		return nil, offset, err
	}
	defer f.Close()
	var input io.Reader = f
	if strings.HasSuffix(source.Path, ".zst") {
		decoder, err := zstd.NewReader(f)
		if err != nil {
			return nil, offset, err
		}
		defer decoder.Close()
		if _, err = io.CopyN(io.Discard, decoder, offset); err != nil {
			if errors.Is(err, io.EOF) {
				return nil, offset, nil
			}
			return nil, offset, err
		}
		input = decoder
	} else if _, err = f.Seek(offset, io.SeekStart); err != nil {
		return nil, offset, err
	}
	reader := bufio.NewReader(input)
	var records []Record
	for lines := 0; lines < limit; lines++ {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return records, offset, nil
			}
			return records, offset, err
		}
		for index, event := range parseLine(source.Engine, line, meta) {
			records = append(records, Record{Offset: offset, Index: index, Event: event})
		}
		offset += int64(len(line))
	}
	return records, offset, nil
}

func parseLine(engineName string, line []byte, meta *Meta) []engine.Event {
	var events []engine.Event
	var at time.Time
	switch engineName {
	case "claude":
		events, at = parseClaude(line, meta)
	case "codex":
		events, at = parseCodex(line, meta)
	case "agy":
		events, at = parseAgy(line)
	}
	if meta.Started.IsZero() {
		meta.Started = at
	}
	for i := range events {
		events[i].Time = at
		if meta.Title == "" && events[i].Type == "user" {
			meta.Title = title(events[i].Text)
		}
	}
	return events
}

func title(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > titleLimit {
		text = strings.ToValidUTF8(text[:titleLimit], "")
	}
	return text
}

func parseTime(value string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return at.UTC()
}

func parseClaude(line []byte, meta *Meta) ([]engine.Event, time.Time) {
	var row struct {
		Type        string `json:"type"`
		Timestamp   string `json:"timestamp"`
		CWD         string `json:"cwd"`
		IsSidechain bool   `json:"isSidechain"`
		IsMeta      bool   `json:"isMeta"`
		Message     struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil {
		return nil, time.Time{}
	}
	if row.CWD != "" {
		meta.CWD = row.CWD
	}
	at := parseTime(row.Timestamp)
	if row.IsSidechain || row.IsMeta || (row.Type != "user" && row.Type != "assistant") {
		return nil, at
	}
	textType := "text"
	if row.Type == "user" {
		textType = "user"
	}
	var text string
	if json.Unmarshal(row.Message.Content, &text) == nil {
		if text == "" {
			return nil, at
		}
		return []engine.Event{{Type: textType, Text: text}}, at
	}
	var blocks []struct {
		Type      string          `json:"type"`
		Text      string          `json:"text"`
		Thinking  string          `json:"thinking"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
	}
	if json.Unmarshal(row.Message.Content, &blocks) != nil {
		return nil, at
	}
	var events []engine.Event
	for _, block := range blocks {
		switch block.Type {
		case "text":
			if block.Text != "" {
				events = append(events, engine.Event{Type: textType, Text: block.Text})
			}
		case "thinking":
			if block.Thinking != "" {
				events = append(events, engine.Event{Type: "thinking", Text: block.Thinking})
			}
		case "tool_use":
			events = append(events, engine.Event{Type: "tool_use", Tool: block.Name, CallID: block.ID, Input: block.Input})
		case "tool_result":
			events = append(events, engine.Event{Type: "tool_result", CallID: block.ToolUseID, Output: flexibleText(block.Content)})
		}
	}
	return events, at
}

// flexibleText reads a value that is a string, a list of text blocks, or an object
// holding either under "content" or "output".
func flexibleText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		for _, block := range blocks {
			text += block.Text
		}
		return text
	}
	var object struct {
		Content json.RawMessage `json:"content"`
		Output  json.RawMessage `json:"output"`
	}
	if json.Unmarshal(raw, &object) == nil {
		if len(object.Content) > 0 {
			return flexibleText(object.Content)
		}
		if len(object.Output) > 0 {
			return flexibleText(object.Output)
		}
	}
	return string(raw)
}

// Codex adds these to the user role itself; they are not what the user typed.
var codexInjected = []string{"<environment_context>", "<user_instructions>", "<permissions instructions>", "# AGENTS.md instructions"}

func parseCodex(line []byte, meta *Meta) ([]engine.Event, time.Time) {
	var row struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
		Payload   struct {
			Type    string `json:"type"`
			CWD     string `json:"cwd"`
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
			return []engine.Event{{Type: "text", Text: value}}, at
		case p.Role == "user":
			for _, prefix := range codexInjected {
				if strings.HasPrefix(strings.TrimSpace(value), prefix) {
					return nil, at
				}
			}
			return []engine.Event{{Type: "user", Text: value}}, at
		}
	case "reasoning":
		parts := make([]string, 0, len(p.Summary))
		for _, part := range p.Summary {
			parts = append(parts, part.Text)
		}
		if len(parts) > 0 {
			return []engine.Event{{Type: "thinking", Text: strings.Join(parts, "\n")}}, at
		}
	case "function_call", "custom_tool_call":
		input := p.Arguments
		if len(input) == 0 {
			input = p.Input
		}
		return []engine.Event{{Type: "tool_use", Tool: p.Name, CallID: p.CallID, Input: toolInput(input)}}, at
	case "function_call_output", "custom_tool_call_output":
		return []engine.Event{{Type: "tool_result", CallID: p.CallID, Output: flexibleText(p.Output)}}, at
	}
	return nil, at
}

// Codex stores function arguments as a JSON document inside a JSON string.
func toolInput(raw json.RawMessage) json.RawMessage {
	var text string
	if json.Unmarshal(raw, &text) == nil && json.Valid([]byte(text)) {
		return json.RawMessage(text)
	}
	return raw
}

func parseAgy(line []byte) ([]engine.Event, time.Time) {
	var row struct {
		Source    string `json:"source"`
		Type      string `json:"type"`
		CreatedAt string `json:"created_at"`
		Content   string `json:"content"`
		Thinking  string `json:"thinking"`
		ToolCalls []struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"args"`
		} `json:"tool_calls"`
	}
	if json.Unmarshal(line, &row) != nil {
		return nil, time.Time{}
	}
	at := parseTime(row.CreatedAt)
	var events []engine.Event
	switch row.Source {
	case "USER_EXPLICIT":
		if row.Content != "" {
			events = append(events, engine.Event{Type: "user", Text: row.Content})
		}
	case "MODEL":
		if row.Thinking != "" {
			events = append(events, engine.Event{Type: "thinking", Text: row.Thinking})
		}
		if row.Content != "" {
			events = append(events, engine.Event{Type: "text", Text: row.Content})
		}
		for _, call := range row.ToolCalls {
			events = append(events, engine.Event{Type: "tool_use", Tool: call.Name, Input: call.Args})
		}
	case "SYSTEM":
		if row.Content != "" {
			events = append(events, engine.Event{Type: "status", Tool: row.Type, Text: row.Content})
		}
	}
	return events, at
}
