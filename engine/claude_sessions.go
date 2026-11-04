package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type claudeSessions struct{ plainFiles }

func (claudeSessions) DefaultRoot() string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude")
}

func (claudeSessions) Discover(root string) ([]SessionFile, error) {
	paths, err := filepath.Glob(filepath.Join(root, "projects", "*", "*.jsonl"))
	if err != nil {
		return nil, err
	}
	files := make([]SessionFile, 0, len(paths))
	for _, path := range paths {
		files = append(files, SessionFile{NativeID: strings.TrimSuffix(filepath.Base(path), ".jsonl"), Path: path})
	}
	return files, nil
}

func (claudeSessions) ParseLine(line []byte, meta *SessionMeta) ([]Event, time.Time) {
	var row struct {
		Type        string `json:"type"`
		Subtype     string `json:"subtype"`
		Timestamp   string `json:"timestamp"`
		CWD         string `json:"cwd"`
		IsSidechain bool   `json:"isSidechain"`
		IsMeta      bool   `json:"isMeta"`
		APIError    bool   `json:"isApiErrorMessage"`
		Message     struct {
			Model      string          `json:"model"`
			StopReason string          `json:"stop_reason"`
			Content    json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil {
		return nil, time.Time{}
	}
	if row.CWD != "" {
		meta.CWD = row.CWD
	}
	at := parseTime(row.Timestamp)
	if row.Type == "system" && row.Subtype == "turn_duration" && meta.State == StateOpen {
		meta.State = StateDone
	}
	if row.IsSidechain || row.IsMeta || (row.Type != "user" && row.Type != "assistant") {
		return nil, at
	}
	// The file does not record the effort. A synthetic message is Claude's own, not a model's.
	if row.Message.Model != "" && row.Message.Model != "<synthetic>" {
		meta.Model = row.Message.Model
	}
	events := claudeEvents(row.Type, row.Message.Content)
	meta.State = claudeState(row.Type, row.APIError, row.Message.StopReason, events)
	return events, at
}

// claudeState says where a message leaves the conversation: a tool call or result means
// more is coming, the end of a turn ends it, an API error fails it, and a question
// waits for the user.
func claudeState(kind string, apiError bool, stop string, events []Event) string {
	state := StateOpen
	for _, e := range events {
		switch {
		case e.Type == "tool_use" && e.Tool == "AskUserQuestion":
			return StateAsking
		case e.Type == "user" && strings.HasPrefix(e.Text, "[Request interrupted"):
			state = StateDone
		}
	}
	switch {
	case kind != "assistant":
	case apiError:
		state = StateFailed
	case stop == "end_turn" || stop == "stop_sequence":
		state = StateDone
	}
	return state
}

func claudeEvents(kind string, content json.RawMessage) []Event {
	textType := "text"
	if kind == "user" {
		textType = "user"
	}
	var text string
	if json.Unmarshal(content, &text) == nil {
		if text == "" {
			return nil
		}
		return []Event{{Type: textType, Text: text}}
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
	if json.Unmarshal(content, &blocks) != nil {
		return nil
	}
	var events []Event
	for _, block := range blocks {
		switch block.Type {
		case "text":
			if block.Text != "" {
				events = append(events, Event{Type: textType, Text: block.Text})
			}
		case "thinking":
			if block.Thinking != "" {
				events = append(events, Event{Type: "thinking", Text: block.Thinking})
			}
		case "tool_use":
			events = append(events, Event{Type: "tool_use", Tool: block.Name, CallID: block.ID, Input: block.Input})
		case "tool_result":
			events = append(events, Event{Type: "tool_result", CallID: block.ToolUseID, Output: flexibleText(block.Content)})
		}
	}
	return events
}
