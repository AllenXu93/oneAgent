package engine

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type grokSessions struct{ plainFiles }

func (grokSessions) WatchPlan() SessionWatchPlan {
	return SessionWatchPlan{
		Trees:       []string{"sessions"},
		Transcripts: []string{"sessions/*/*/chat_history.jsonl"},
		Sidecars:    []string{"sessions/*/*/summary.json"},
	}
}

func (grokSessions) DefaultRoot() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".grok")
}

func grokRecordedCWD(env []string, id string) string {
	if id == "" || id == "." || id == ".." || filepath.Base(id) != id {
		return ""
	}
	root := envValue(env, "GROK_HOME")
	if root == "" {
		root = (grokSessions{}).DefaultRoot()
	}
	sessions := filepath.Join(root, "sessions")
	dirs, err := os.ReadDir(sessions)
	if err != nil {
		return ""
	}
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		if info, err := os.Stat(filepath.Join(sessions, dir.Name(), id, "chat_history.jsonl")); err == nil && info.Mode().IsRegular() {
			if cwd, err := url.PathUnescape(dir.Name()); err == nil {
				return cwd
			}
		}
	}
	return ""
}

// Discover lists grok's own transcripts. They live at
// ~/.grok/sessions/<percent-encoded cwd>/<session id>/chat_history.jsonl.
// The directory name is the working directory; the file does not repeat it.
func (grokSessions) Discover(root string) ([]SessionFile, error) {
	cwdDirs, err := os.ReadDir(filepath.Join(root, "sessions"))
	if err != nil {
		return nil, nil
	}
	var files []SessionFile
	for _, cwdDir := range cwdDirs {
		if !cwdDir.IsDir() {
			continue
		}
		cwd, err := url.PathUnescape(cwdDir.Name())
		if err != nil || cwd == "" {
			cwd = cwdDir.Name()
		}
		sessionDirs, err := os.ReadDir(filepath.Join(root, "sessions", cwdDir.Name()))
		if err != nil {
			continue
		}
		for _, sessionDir := range sessionDirs {
			if !sessionDir.IsDir() {
				continue
			}
			dir := filepath.Join(root, "sessions", cwdDir.Name(), sessionDir.Name())
			path := filepath.Join(dir, "chat_history.jsonl")
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			files = append(files, SessionFile{
				NativeID: sessionDir.Name(),
				Path:     path,
				CWD:      cwd,
			})
		}
	}
	grokSessions{}.RefreshMetadata(root, files)
	return files, nil
}

func (grokSessions) RefreshMetadata(_ string, files []SessionFile) {
	for i := range files {
		files[i].Title = grokSummaryTitle(filepath.Join(filepath.Dir(files[i].Path), "summary.json"))
	}
}

// grokSummaryTitle is the name grok stored beside the transcript. An empty
// summary leaves the title to the first user message.
func grokSummaryTitle(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var summary struct {
		Text string `json:"session_summary"`
	}
	if json.Unmarshal(data, &summary) != nil {
		return ""
	}
	return Title(summary.Text)
}

func (grokSessions) ParseLine(line []byte, meta *SessionMeta) ([]Event, time.Time) {
	var row struct {
		Type       string          `json:"type"`
		Content    json.RawMessage `json:"content"`
		Summary    json.RawMessage `json:"summary"`
		ModelID    string          `json:"model_id"`
		Effort     string          `json:"reasoning_effort"`
		Synthetic  string          `json:"synthetic_reason"`
		ToolCalls  []grokToolCall  `json:"tool_calls"`
		ToolCallID string          `json:"tool_call_id"`
	}
	if json.Unmarshal(line, &row) != nil || row.Type == "" {
		return nil, time.Time{}
	}
	if row.ModelID != "" {
		meta.Model = row.ModelID
	}
	if row.Effort != "" {
		meta.Effort = row.Effort
	}
	switch row.Type {
	case "system":
		return nil, time.Time{}
	case "user":
		if row.Synthetic != "" {
			return nil, time.Time{}
		}
		text := grokText(row.Content)
		if text == "" {
			return nil, time.Time{}
		}
		if meta.Title == "" {
			meta.Title = Title(text)
		}
		meta.State, meta.StateFromFile = StateOpen, StateOpen
		return []Event{{Type: TypeUser, Text: text}}, time.Time{}
	case "reasoning":
		text := grokText(row.Summary)
		if text == "" {
			return nil, time.Time{}
		}
		meta.State, meta.StateFromFile = StateOpen, StateOpen
		return []Event{{Type: TypeThinking, Text: text}}, time.Time{}
	case "assistant":
		var events []Event
		if text := grokText(row.Content); text != "" {
			events = append(events, Event{Type: TypeAssistant, Text: text})
		}
		for _, call := range row.ToolCalls {
			events = append(events, toolUseFor(grokDriver{}, call.Name, call.ID, grokArgsRaw(call.Arguments)))
		}
		state := StateDone
		if len(row.ToolCalls) > 0 {
			state = StateOpen
		}
		meta.State, meta.StateFromFile = state, state
		return events, time.Time{}
	case "tool_result":
		meta.State, meta.StateFromFile = StateOpen, StateOpen
		return []Event{{
			Type: TypeToolResult, CallID: row.ToolCallID, Output: grokText(row.Content),
		}}, time.Time{}
	default:
		return nil, time.Time{}
	}
}

type grokToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

func grokText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []json.RawMessage
	if json.Unmarshal(raw, &blocks) == nil {
		var b strings.Builder
		for _, rawBlock := range blocks {
			if media, ok := mediaBlock(rawBlock); ok {
				b.WriteString(media)
				continue
			}
			var block struct{ Type, Text string }
			if json.Unmarshal(rawBlock, &block) == nil && (block.Type == "" || block.Type == "text" || block.Type == "summary_text" || block.Type == "input_text" || block.Type == "output_text") {
				b.WriteString(block.Text)
			}
		}
		return b.String()
	}
	return flexibleText(raw)
}

// grokArgsRaw keeps a tool's arguments as JSON. Grok stores them as a string.
func grokArgsRaw(arguments string) json.RawMessage {
	arguments = strings.TrimSpace(arguments)
	if arguments == "" {
		return nil
	}
	if json.Valid([]byte(arguments)) {
		return json.RawMessage(arguments)
	}
	raw, err := json.Marshal(arguments)
	if err != nil {
		return nil
	}
	return raw
}
