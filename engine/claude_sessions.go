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
		Timestamp   string `json:"timestamp"`
		CWD         string `json:"cwd"`
		IsSidechain bool   `json:"isSidechain"`
		IsMeta      bool   `json:"isMeta"`
		Message     struct {
			Model   string          `json:"model"`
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
	// The file does not record the effort. A synthetic message is Claude's own, not a model's.
	if row.Message.Model != "" && row.Message.Model != "<synthetic>" {
		meta.Model = row.Message.Model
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
		return []Event{{Type: textType, Text: text}}, at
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
	return events, at
}
