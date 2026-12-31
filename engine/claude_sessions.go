package engine

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/AllenXu93/oneAgent/engine/driver/claude"
)

type claudeSessions struct{ plainFiles }

// ClaudeSteerVersion marks transcripts checked for mid-turn prompts.
const ClaudeSteerVersion = 1

func ClaudeSteerNeedsReplay(line []byte, subagent bool) bool {
	if !bytes.Contains(line, []byte(`"queued_command"`)) {
		return false
	}
	var row struct {
		Type                string
		IsMeta, IsSidechain bool
		Attachment          claude.Attachment
	}
	return json.Unmarshal(line, &row) == nil && row.Type == "attachment" && !row.IsMeta &&
		(!row.IsSidechain || subagent) && row.Attachment.IsSteer()
}

func (claudeSessions) WatchPlan() SessionWatchPlan {
	return SessionWatchPlan{
		Trees:       []string{"projects"},
		Transcripts: []string{"projects/*/*.jsonl", "projects/*/*/subagents/*.jsonl"},
	}
}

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
	// A session can run subagents, and each writes its own transcript under the
	// session's directory. It holds real model calls the session's own file does
	// not, so it is collected too and named as part of that session.
	subPaths, err := filepath.Glob(filepath.Join(root, "projects", "*", "*", "subagents", "*.jsonl"))
	if err != nil {
		return nil, err
	}
	files := make([]SessionFile, 0, len(paths)+len(subPaths))
	for _, path := range paths {
		files = append(files, SessionFile{NativeID: strings.TrimSuffix(filepath.Base(path), ".jsonl"), Path: path})
	}
	for _, path := range subPaths {
		// projects/<project>/<session>/subagents/agent-<id>.jsonl
		session := filepath.Base(filepath.Dir(filepath.Dir(path)))
		agent := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		files = append(files, SessionFile{NativeID: session + "/" + agent, Path: path, Parent: session})
	}
	return files, nil
}

func (claudeSessions) ParseLine(line []byte, meta *SessionMeta) ([]Event, time.Time) {
	var row struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		Timestamp string `json:"timestamp"`
		CWD       string `json:"cwd"`
		// UUID is the message's ID in Claude's transcript, which is what
		// --resume-session-at takes.
		UUID        string            `json:"uuid"`
		IsSidechain bool              `json:"isSidechain"`
		Attachment  claude.Attachment `json:"attachment"`
		IsMeta      bool              `json:"isMeta"`
		APIError    bool              `json:"isApiErrorMessage"`
		// Claude Code names a session in its own transcript: custom-title when someone
		// sets the name (--name, /rename), ai-title when it generates one.
		CustomTitle string `json:"customTitle"`
		AITitle     string `json:"aiTitle"`
		Message     struct {
			ID         string          `json:"id"`
			Model      string          `json:"model"`
			StopReason string          `json:"stop_reason"`
			Content    json.RawMessage `json:"content"`
			// Usage is on every assistant message: one API call's tokens.
			Usage *struct {
				Input      int64 `json:"input_tokens"`
				Output     int64 `json:"output_tokens"`
				CacheRead  int64 `json:"cache_read_input_tokens"`
				CacheWrite int64 `json:"cache_creation_input_tokens"`
			} `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil {
		return nil, time.Time{}
	}
	if row.CWD != "" {
		meta.CWD = row.CWD
	}
	at := parseTime(row.Timestamp)
	switch row.Type {
	case "attachment":
		if row.IsMeta || (row.IsSidechain && !meta.Subagent) {
			return nil, at
		}
		if row.Attachment.IsSteer() {
			// rendered contains a system reminder wrapping the same message.
			// Read only the original prompt and preserve the attachment UUID.
			var text strings.Builder
			for _, event := range claudeEvents("user", row.Attachment.Prompt) {
				if event.Type == TypeUser {
					text.WriteString(event.Text)
				}
			}
			if strings.TrimSpace(text.String()) != "" {
				meta.State = StateOpen
				return []Event{{Type: TypeUser, Kind: UserSteer, Text: text.String(), NativeMessageID: row.UUID}}, at
			}
		}
		if row.Attachment.Type == "file" && filepath.IsAbs(row.Attachment.Filename) {
			return []Event{{Type: TypeNotice, Kind: NoticeAttachedFile, Text: row.Attachment.Filename}}, at
		}
		return nil, at
	case "custom-title":
		if row.CustomTitle != "" {
			meta.Title, meta.TitleNamed = Title(row.CustomTitle), true
		}
		return nil, at
	case "ai-title":
		// A generated name replaces one derived from a message, but never a chosen one.
		if row.AITitle != "" && !meta.TitleNamed {
			meta.Title = Title(row.AITitle)
		}
		return nil, at
	}
	// A local command such as /usage answers without a model, so no turn ends it.
	if row.Type == "system" && (row.Subtype == "turn_duration" || row.Subtype == "local_command") && meta.State == StateOpen {
		meta.State = StateDone
	}
	if (row.IsSidechain && !meta.Subagent) || row.IsMeta || (row.Type != "user" && row.Type != "assistant") {
		return nil, at
	}
	// The file does not record the effort. A synthetic message is Claude's own, not a model's.
	if row.Message.Model != "" && row.Message.Model != "<synthetic>" {
		meta.Model = row.Message.Model
	}
	events := claudeEvents(row.Type, row.Message.Content)
	if row.UUID != "" && len(events) > 0 {
		events[0].NativeMessageID = row.UUID
	}
	if u := row.Message.Usage; u != nil && (u.Input > 0 || u.Output > 0 || u.CacheRead > 0 || u.CacheWrite > 0) && len(events) > 0 {
		// The counts cover the whole API call behind this message, so they ride on
		// its first event, whatever block kind that is. Claude repeats them on every
		// line for the message, one per content block; count them once. The ID is
		// kept in meta so a line repeated after an incremental read is still known.
		usage := TokenUsage{Model: row.Message.Model, Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite}
		repeat := row.Message.ID != "" && row.Message.ID == meta.UsageLastID && usage == meta.UsageLast
		if !repeat {
			events[0].Usage = &usage
			// A resumed or forked session copies earlier calls into its own file.
			// The id lets the store count a call once across every file.
			events[0].UsageID = row.Message.ID
			if row.Message.ID != "" {
				meta.UsageLastID, meta.UsageLast = row.Message.ID, usage
			}
		}
	}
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
		case e.Type == TypeToolUse && e.Tool == "AskUserQuestion":
			return StateAsking
		case e.Type == TypeNotice && strings.HasPrefix(e.Text, "[Request interrupted"):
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
	// text is one piece of what was said. A user's words go through claudeUserText,
	// which drops what Claude Code wrote into the user role itself.
	text := func(value string) []Event {
		if value == "" {
			return nil
		}
		if kind != "user" {
			return []Event{{Type: TypeAssistant, Text: value}}
		}
		return claudeUserText(value)
	}
	var plain string
	if json.Unmarshal(content, &plain) == nil {
		return text(plain)
	}
	var items []json.RawMessage
	if json.Unmarshal(content, &items) != nil {
		return nil
	}
	var events []Event
	mediaBefore := false
	for i := range items {
		var block claudeContentBlock
		if json.Unmarshal(items[i], &block) != nil {
			continue
		}
		afterMedia := mediaBefore
		mediaBefore = false
		switch block.Type {
		case "text":
			for _, e := range text(block.Text) {
				if n := len(events); n > 0 && events[n-1].Type == e.Type && afterMedia {
					events[n-1].Text += e.Text
				} else {
					events = append(events, e)
				}
			}
		case "image", "document", "file", "resource", "resource_link":
			image, ok := mediaBlock(items[i])
			if !ok {
				continue
			}
			mediaBefore = true
			role := TypeAssistant
			if kind == "user" {
				role = TypeUser
			}
			if n := len(events); n > 0 && events[n-1].Type == role {
				events[n-1].Text += image
			} else {
				events = append(events, Event{Type: role, Text: image})
			}
		case "thinking":
			if block.Thinking != "" {
				events = append(events, Event{Type: TypeThinking, Text: block.Thinking})
			}
		case "tool_use":
			events = append(events, Event{Type: TypeToolUse, Tool: block.Name, CallID: block.ID, Input: block.Input})
		case "tool_result":
			events = append(events, Event{Type: TypeToolResult, CallID: block.ToolUseID, Output: flexibleText(block.Content), IsError: block.IsError})
		}
	}
	return events
}

var (
	claudeCommandName = regexp.MustCompile(`<command-name>([^<]+)</command-name>`)
	claudeCommandMsg  = regexp.MustCompile(`<command-message>([^<]+)</command-message>`)
	claudeCommandArgs = regexp.MustCompile(`<command-args>([^<]*)</command-args>`)
	claudeCommandTags = regexp.MustCompile(`<command-(?:name|message|args)>[^<]*</command-(?:name|message|args)>`)
	claudeSummaryTag  = regexp.MustCompile(`(?s)<summary>(.*?)</summary>`)
)

// claudeUserText decides what a text in the user role is. Claude Code puts its own
// things there too, and what is dropped or turned into a status follows AgentsView's
// parser (MIT, github.com/kenn-io/agentsview, internal/parser/claude.go):
//
//   - leading <system-reminder> blocks go, and what follows them is the user's
//   - a slash command's envelope becomes "/name args"
//   - <local-command-...> output and standalone IDE tags go
//   - a continuation summary, an interruption and a task notification are not the
//     user's words but explain the conversation, so they become status events
func claudeUserText(text string) []Event {
	trimmed := strings.TrimLeftFunc(text, func(r rune) bool { return r == '\uFEFF' || unicode.IsSpace(r) })
	for strings.HasPrefix(trimmed, "<system-reminder>") {
		end := strings.Index(trimmed, "</system-reminder>")
		if end < 0 {
			break
		}
		trimmed = strings.TrimLeftFunc(trimmed[end+len("</system-reminder>"):], unicode.IsSpace)
		text = trimmed
		if trimmed == "" {
			return nil
		}
	}
	switch {
	case strings.HasPrefix(trimmed, "This session is being continued"):
		return []Event{{Type: TypeNotice, Text: "session continued from a summary"}}
	case strings.HasPrefix(trimmed, "[Request interrupted"):
		return []Event{{Type: TypeNotice, Text: oneLine(trimmed)}}
	case strings.HasPrefix(trimmed, "<task-notification>"):
		note := ""
		if m := claudeSummaryTag.FindStringSubmatch(trimmed); m != nil {
			note = oneLine(m[1])
		}
		return []Event{{Type: TypeNotice, Text: strings.TrimSpace("task notification: " + note)}}
	case strings.HasPrefix(trimmed, "<local-command-"):
		return nil
	case isStandaloneTag(trimmed, "ide_opened_file"), isStandaloneTag(trimmed, "ide_selection"):
		return nil
	case strings.HasPrefix(trimmed, "<command-message>") || strings.HasPrefix(trimmed, "<command-name>"):
		if strings.TrimSpace(claudeCommandTags.ReplaceAllString(trimmed, "")) != "" {
			break // prose follows the tags, so it is the user's
		}
		if m := claudeCommandName.FindStringSubmatch(trimmed); m != nil {
			name := "/" + strings.TrimPrefix(m[1], "/")
			if a := claudeCommandArgs.FindStringSubmatch(trimmed); a != nil && strings.TrimSpace(a[1]) != "" {
				name += " " + strings.TrimSpace(a[1])
			}
			return []Event{{Type: TypeUser, Text: name}}
		}
		if m := claudeCommandMsg.FindStringSubmatch(trimmed); m != nil {
			return []Event{{Type: TypeUser, Text: "/" + m[1]}}
		}
		return nil
	}
	return []Event{{Type: TypeUser, Text: text}}
}

// isStandaloneTag reports whether text is one <tag>...</tag> element and nothing else.
func isStandaloneTag(text, tag string) bool {
	return strings.HasPrefix(text, "<"+tag+">") && strings.HasSuffix(strings.TrimSpace(text), "</"+tag+">")
}
