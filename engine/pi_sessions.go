package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// piSessions reads pi's session files: <root>/--<path>--/<timestamp>_<id>.jsonl. The
// root is the sessions directory itself. A file may hold several branches (/tree),
// and they are read in file order.
type piSessions struct{ plainFiles }

func (piSessions) WatchPlan() SessionWatchPlan {
	return SessionWatchPlan{
		Trees:       []string{"."},
		Transcripts: []string{"*/*.jsonl"},
	}
}

func (piSessions) DefaultRoot() string {
	if dir := os.Getenv("PI_CODING_AGENT_SESSION_DIR"); dir != "" {
		return dir
	}
	if dir := os.Getenv("PI_CODING_AGENT_DIR"); dir != "" {
		return filepath.Join(dir, "sessions")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".pi", "agent", "sessions")
}

func (piSessions) Discover(root string) ([]SessionFile, error) {
	paths, err := filepath.Glob(filepath.Join(root, "*", "*.jsonl"))
	if err != nil {
		return nil, err
	}
	files := make([]SessionFile, 0, len(paths))
	for _, path := range paths {
		// The timestamp has no underscore, and the ID may.
		_, id, ok := strings.Cut(strings.TrimSuffix(filepath.Base(path), ".jsonl"), "_")
		if ok && id != "" {
			files = append(files, SessionFile{NativeID: id, Path: path})
		}
	}
	return files, nil
}

// ParseLine keeps the conversation. System messages hold the prompt and tools, and
// usage, custom and label entries are bookkeeping, so none of them are events.
func (piSessions) ParseLine(line []byte, meta *SessionMeta) ([]Event, time.Time) {
	var row struct {
		Type      string          `json:"type"`
		Timestamp string          `json:"timestamp"`
		CWD       string          `json:"cwd"`
		Provider  string          `json:"provider"`
		ModelID   string          `json:"modelId"`
		Level     string          `json:"thinkingLevel"`
		Message   json.RawMessage `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil {
		return nil, time.Time{}
	}
	at := parseTime(row.Timestamp)
	switch row.Type {
	case "session":
		meta.CWD = row.CWD
		return nil, at
	case "model_change":
		meta.Model = piModelName(row.Provider, row.ModelID)
		return nil, at
	case "thinking_level_change":
		meta.Effort = row.Level
		return nil, at
	case "message":
	default:
		return nil, at
	}
	var m struct {
		Role         string          `json:"role"`
		Content      json.RawMessage `json:"content"`
		ToolCallID   string          `json:"toolCallId"`
		ToolName     string          `json:"toolName"`
		IsError      bool            `json:"isError"`
		Provider     string          `json:"provider"`
		Model        string          `json:"model"`
		Level        string          `json:"thinkingLevel"`
		StopReason   string          `json:"stopReason"`
		ErrorMessage string          `json:"errorMessage"`
		// ResponseID names the API call behind Usage. It is unique across pi's
		// session files, so a copied file's line counts once.
		ResponseID string `json:"responseId"`
		Usage      *struct {
			Input      int64 `json:"input"`
			Output     int64 `json:"output"`
			CacheRead  int64 `json:"cacheRead"`
			CacheWrite int64 `json:"cacheWrite"`
		} `json:"usage"`
	}
	if json.Unmarshal(row.Message, &m) != nil {
		return nil, at
	}
	if m.Role == "assistant" {
		if m.Model != "" {
			meta.Model = piModelName(m.Provider, m.Model)
		}
		if m.Level != "" {
			meta.Effort = m.Level
		}
	}
	switch m.Role {
	case "user":
		meta.State = StateOpen
		if joined := flexibleText(m.Content); strings.TrimSpace(joined) != "" {
			return []Event{{Type: TypeUser, Text: joined}}, at
		}
	case "assistant":
		meta.State = piState(m.StopReason)
		var events []Event
		for _, block := range piBlocks(m.Content) {
			switch block.Type {
			case "thinking":
				if strings.TrimSpace(block.Thinking) != "" {
					events = append(events, Event{Type: TypeThinking, Text: block.Thinking})
				}
			case "text":
				if strings.TrimSpace(block.Text) != "" {
					events = append(events, Event{Type: TypeAssistant, Text: block.Text})
				}
			case "toolCall":
				events = append(events, Event{Type: TypeToolUse, Tool: block.Name, CallID: block.ID, Input: block.Arguments})
			}
		}
		if m.StopReason == "error" && m.ErrorMessage != "" {
			events = append(events, Event{Type: TypeError, Text: m.ErrorMessage})
		}
		if u := m.Usage; u != nil && (u.Input > 0 || u.Output > 0 || u.CacheRead > 0 || u.CacheWrite > 0) {
			// The model is the id the call reported, which can carry a gateway
			// namespace; meta.Model adds the provider and is only the fallback.
			model := m.Model
			if model == "" {
				model = meta.Model
			}
			usage := TokenUsage{Model: model, Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite}
			if len(events) > 0 {
				events[0].Usage = &usage
				events[0].UsageID = m.ResponseID
			} else {
				// A call that produced no content of its own still cost tokens.
				events = append(events, Event{Type: TypeUsage, Usage: &usage, UsageID: m.ResponseID})
			}
		}
		return events, at
	case "toolResult":
		meta.State = StateOpen
		return []Event{{Type: TypeToolResult, Tool: m.ToolName, CallID: m.ToolCallID, Output: flexibleText(m.Content), IsError: m.IsError}}, at
	}
	return nil, at
}

// piState is what an assistant message's stop reason leaves: a tool call goes on, an
// error fails, and anything else (stop, length, aborted) ends the turn.
func piState(stopReason string) string {
	switch stopReason {
	case "toolUse":
		return StateOpen
	case "error":
		return StateFailed
	}
	return StateDone
}
