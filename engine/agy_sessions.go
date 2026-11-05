package engine

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type agySessions struct{ plainFiles }

func (agySessions) DefaultRoot() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

// agy encrypts its conversation stream. Its brain transcript is the plaintext record;
// the workspace comes from two index files, the cache being newer.
func (agySessions) Discover(root string) ([]SessionFile, error) {
	entries, err := os.ReadDir(filepath.Join(root, "brain"))
	if err != nil {
		return nil, nil
	}
	workspaces := agyWorkspaces(root)
	titles := agyTitles(root)
	var files []SessionFile
	for _, entry := range entries {
		path := filepath.Join(root, "brain", entry.Name(), ".system_generated", "logs", "transcript.jsonl")
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		id := entry.Name()
		files = append(files, SessionFile{NativeID: id, Path: path, CWD: workspaces[id], Title: titles[id]})
	}
	return files, nil
}

// agyTitles reads the name agy gives each conversation. Its summaries database is the
// only place a session has one; a title appears after the first turn ends, so a session
// may have none yet, and an aborted one keeps only the preview agy recorded from the
// first request.
func agyTitles(root string) map[string]string {
	out := map[string]string{}
	path := filepath.Join(root, "conversation_summaries.db")
	if _, err := os.Stat(path); err != nil {
		return out
	}
	db, err := openEngineDB(path)
	if err != nil {
		return out
	}
	defer db.Close()
	rows, err := db.Query(`SELECT conversation_id, title, preview FROM conversation_summaries`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, title, preview string
		if rows.Scan(&id, &title, &preview) != nil {
			continue
		}
		if title == "" {
			title = preview
		}
		if id != "" && title != "" {
			out[id] = Title(title)
		}
	}
	return out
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

func (agySessions) ParseLine(line []byte, meta *SessionMeta) ([]Event, time.Time) {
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
	var events []Event
	switch row.Source {
	case "USER_EXPLICIT":
		meta.State = StateOpen
		if text := agyUserText(row.Content); text != "" {
			events = append(events, Event{Type: TypeUser, Text: text})
		}
	case "MODEL":
		// A reply with words and no tool call ends the turn.
		meta.State = StateOpen
		if row.Content != "" && len(row.ToolCalls) == 0 {
			meta.State = StateDone
		}
		if row.Thinking != "" {
			events = append(events, Event{Type: TypeThinking, Text: row.Thinking})
		}
		if row.Content != "" {
			events = append(events, Event{Type: TypeAssistant, Text: row.Content})
		}
		for _, call := range row.ToolCalls {
			events = append(events, Event{Type: TypeToolUse, Tool: call.Name, Input: call.Args})
		}
	case "SYSTEM":
		meta.State = StateOpen
		if row.Content != "" {
			events = append(events, Event{Type: TypeNotice, Tool: row.Type, Text: row.Content})
		}
	}
	return events, at
}

// agy records the caller's prompt inside <USER_REQUEST> and appends context of its own
// after it: <ADDITIONAL_METADATA> and <USER_SETTINGS_CHANGE> blocks. Only what is inside
// the request is the user's words, and agy's own conversation preview keeps just that.
func agyUserText(content string) string {
	rest, ok := strings.CutPrefix(strings.TrimSpace(content), "<USER_REQUEST>")
	if !ok {
		return content
	}
	inner, _, found := strings.Cut(rest, "</USER_REQUEST>")
	if !found {
		inner = rest
	}
	return strings.TrimSpace(inner)
}
