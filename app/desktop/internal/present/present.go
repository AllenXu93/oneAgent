// Package present turns a transcript's raw engine events into the structured
// turns the desktop shows: one turn per human message, with assistant text,
// thinking, tool calls and their results assembled in the order they ran. The
// stored transcript is the source of truth; nothing here adds a second
// protocol.
package present

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/cost"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
)

// Detail builds one session's structured conversation. Events are expected in
// transcript order; turns are kept in the order they first appear.
func Detail(s model.Session, events []engine.Event) *model.Detail {
	d := &model.Detail{
		Session: s,
		Cost:    cost.Sum(events, s.Model),
		Raw:     raw(events),
		Actions: engine.PendingActions(events),
	}
	if len(events) == 0 {
		return d
	}

	turns := map[string]*model.Turn{}
	turnEvents := map[string][]engine.Event{}
	var order []string
	tools := map[string]*model.Block{}
	streams := map[string]*model.Block{}

	for _, e := range events {
		// Every stored event carries its turn; Canonicalize assigned one to
		// transcripts whose CLI recorded none. A legacy row without either
		// still groups under Turn 0 instead of being guessed at here.
		key := TurnKey(e)
		t, ok := turns[key]
		if !ok {
			t = &model.Turn{
				ID:     e.TurnID,
				Key:    TurnKey(e),
				Index:  len(order) + 1,
				Status: "done",
			}
			turns[key] = t
			order = append(order, key)
		}
		turnEvents[key] = append(turnEvents[key], e)
		if t.Started.IsZero() {
			t.Started = e.Time
		}
		t.Finished = e.Time

		switch engine.NormalizeType(e.Type) {
		case engine.TypeUser:
			if strings.TrimSpace(e.Text) == "" && len(e.Parts) == 0 {
				continue
			}
			if watch, ok := watchNotice(e.Text); ok {
				// A watch notification is a message the daemon wrote, not one
				// the user sent: show the outcome rather than its fixed text.
				t.Blocks = append(t.Blocks, &model.Block{
					Kind:  model.BlockWatch,
					Time:  e.Time,
					Text:  e.Text,
					Watch: watch,
				})
				continue
			}
			t.Blocks = append(t.Blocks, &model.Block{
				Kind:     model.BlockUser,
				Time:     e.Time,
				Text:     e.Text,
				Parts:    e.Parts,
				NativeID: e.NativeMessageID,
			})

		case engine.TypeAssistant:
			if e.StreamID != "" {
				if b := streams[e.StreamID]; b != nil {
					b.Text, b.Streaming, b.Time = e.Text, false, e.Time
					b.Parts = e.Parts
					if e.NativeMessageID != "" {
						b.NativeID = e.NativeMessageID
					}
					continue
				}
			}
			if strings.TrimSpace(e.Text) == "" && len(e.Parts) == 0 {
				continue
			}
			b := &model.Block{
				Kind:     model.BlockAssistant,
				Time:     e.Time,
				Text:     e.Text,
				Parts:    e.Parts,
				NativeID: e.NativeMessageID,
			}
			t.Blocks = append(t.Blocks, b)
			if e.StreamID != "" {
				streams[e.StreamID] = b
			}

		case engine.TypeAssistantDelta:
			b := streams[e.StreamID]
			if b == nil {
				b = &model.Block{
					Kind:      model.BlockAssistant,
					Time:      e.Time,
					Streaming: true,
				}
				t.Blocks = append(t.Blocks, b)
				if e.StreamID != "" {
					streams[e.StreamID] = b
				}
			}
			b.Text += e.Text
			b.Time = e.Time

		case engine.TypeThinking:
			if e.StreamID != "" {
				if b := streams[e.StreamID]; b != nil {
					b.Text, b.Streaming, b.Time = e.Text, false, e.Time
					continue
				}
			}
			if strings.TrimSpace(e.Text) == "" {
				continue
			}
			b := &model.Block{
				Kind: model.BlockThinking,
				Time: e.Time,
				Text: e.Text,
			}
			t.Blocks = append(t.Blocks, b)
			if e.StreamID != "" {
				streams[e.StreamID] = b
			}

		case engine.TypeThinkingDelta:
			b := streams[e.StreamID]
			if b == nil {
				b = &model.Block{
					Kind:      model.BlockThinking,
					Time:      e.Time,
					Streaming: true,
				}
				t.Blocks = append(t.Blocks, b)
				if e.StreamID != "" {
					streams[e.StreamID] = b
				}
			}
			b.Text += e.Text
			b.Time = e.Time

		case engine.TypeToolUse:
			tool := tool(e)
			b := &model.Block{
				Kind:     model.BlockTool,
				Time:     e.Time,
				Tool:     tool,
				NativeID: e.NativeMessageID,
			}
			t.Blocks = append(t.Blocks, b)
			if e.CallID != "" {
				tools[e.CallID] = b
			}

		case engine.TypeToolResult:
			b := tools[e.CallID]
			if b == nil {
				b = &model.Block{
					Kind: model.BlockTool,
					Time: e.Time,
					Tool: &model.Tool{
						CallID: e.CallID,
						Name:   e.Tool,
						Kind:   model.ToolOther,
						Status: "ok",
					},
				}
				if b.Tool.Name == "" {
					b.Tool.Name = "tool"
				}
				t.Blocks = append(t.Blocks, b)
			}
			applyResult(b.Tool, e)
			b.Time = e.Time
			if e.NativeMessageID != "" {
				// The result is a later native message than the call, and a
				// branch taken after it keeps the result too.
				b.NativeID = e.NativeMessageID
			}

		case engine.TypeNotice:
			if strings.TrimSpace(e.Text) == "" {
				continue
			}
			if before, after, ok := compactNotice(e); ok {
				t.Blocks = append(t.Blocks, &model.Block{
					Kind:         model.BlockCompact,
					Time:         e.Time,
					Text:         e.Text,
					TokensBefore: before,
					TokensAfter:  after,
				})
				continue
			}
			kind := model.BlockNotice
			if e.Kind == engine.NoticeWriterBusy {
				kind = model.BlockWriterWait
			}
			t.Blocks = append(t.Blocks, &model.Block{
				Kind: kind,
				Time: e.Time,
				Text: e.Text,
			})

		case engine.TypeError:
			// A refused start is a turn that never ran, not a broken session or a
			// failed reply; the caller could send it again once the writer is free.
			if engine.IsWriterConflict(e.Text) {
				t.Status = "incomplete"
			} else {
				t.Status = "failed"
			}
			if strings.TrimSpace(e.Text) == "" {
				continue
			}
			t.Blocks = append(t.Blocks, &model.Block{
				Kind:  model.BlockError,
				Time:  e.Time,
				Text:  e.Text,
				Error: e.Text,
			})
		}
	}

	d.Turns = make([]*model.Turn, 0, len(order))
	for _, key := range order {
		t := turns[key]
		t.Cost = cost.Sum(turnEvents[key], s.Model)
		if t.Model == "" {
			t.Model = firstModel(turnEvents[key], s.Model)
		}
		if t.Effort == "" {
			t.Effort = s.Effort
		}
		if t.Status != "failed" && t.Status != "incomplete" {
			t.Status = turnStatus(t)
		}
		d.Turns = append(d.Turns, t)
	}
	return d
}

// TurnKey groups events of one turn. TurnID is preferred; older transcripts
// have only Turn, and a session-level event with neither gets a turn of its
// own. The window uses the same key to match a turn's whole-session price.
func TurnKey(e engine.Event) string {
	if e.TurnID != "" {
		return "id:" + e.TurnID
	}
	return fmt.Sprintf("n:%d", e.Turn)
}

func firstModel(events []engine.Event, fallback string) string {
	for _, e := range events {
		if e.Usage != nil && e.Usage.Model != "" {
			return e.Usage.Model
		}
	}
	return fallback
}

// turnStatus says what the turn is doing: a pending tool or a user message
// without a reply is still running; an explicit error made it failed.
func turnStatus(t *model.Turn) string {
	for _, b := range t.Blocks {
		if b.Kind == model.BlockTool && b.Tool != nil && b.Tool.Status == "pending" {
			return "running"
		}
	}
	if n := len(t.Blocks); n > 0 && t.Blocks[n-1].Kind == model.BlockUser {
		return "running"
	}
	if len(t.Blocks) == 0 {
		return "running"
	}
	return "done"
}

// tool builds a tool card from a canonical tool_use event. The Kind, Summary
// and argument fields were fixed when the event was stored, so this does not
// translate any CLI's names.
func tool(e engine.Event) *model.Tool {
	t := &model.Tool{
		CallID:  e.CallID,
		Name:    e.Tool,
		Kind:    e.Kind,
		Summary: e.Summary,
		Command: e.Command,
		Path:    e.Path,
		Pattern: e.Pattern,
		OldText: e.OldText,
		NewText: e.NewText,
		Input:   pretty(e.Input),
		Status:  "pending",
	}
	if t.Name == "" {
		t.Name = "tool"
	}
	if t.Kind == "" {
		t.Kind = model.ToolOther
	}
	if t.Summary == "" {
		t.Summary = t.Name
	}
	return t
}

func applyResult(t *model.Tool, e engine.Event) {
	t.Output = e.Output
	t.OutputParts = e.Parts
	t.OutputBytes = e.OutputBytes
	if t.OutputBytes == 0 {
		t.OutputBytes = len(e.Output)
	}
	t.IsError = e.IsError
	if e.IsError {
		t.Status = "failed"
	} else {
		t.Status = "ok"
	}
	if e.Tool != "" && t.Name == "" {
		t.Name = e.Tool
	}
}

// pretty indents a tool's input for the details panel.
func pretty(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return string(raw)
	}
	return string(b)
}

// raw is a compact, ordered event log for the raw view: time, type and a
// one-line description of each event.
func raw(events []engine.Event) string {
	var b strings.Builder
	for _, e := range events {
		b.WriteString(e.Time.Format("15:04:05.000"))
		b.WriteString("  ")
		b.WriteString(fmt.Sprintf("%-14s", engine.NormalizeType(e.Type)))
		b.WriteString("  ")
		b.WriteString(rawLine(e))
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// watchHeader starts every message `oneagent watch` delivers.
const watchHeader = "[oneAgent session notification]"

// watchNotice reads a session notification. The daemon writes one fixed text
// for every watch, so a message that does not carry it is an ordinary prompt
// that happens to be quoted, not a notification.
func watchNotice(text string) (*model.Watch, bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(text), watchHeader)
	if !found {
		return nil, false
	}
	w := &model.Watch{}
	lines := strings.Split(strings.TrimSpace(rest), "\n")
fields:
	for i, line := range lines {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch key {
		case "session":
			w.Session = value
		case "turn":
			w.Turn = value
		case "status":
			w.Status = value
		case "error":
			// The error is the rest of the message; it may span lines, and a
			// line inside it is not another field.
			w.Error = strings.TrimSpace(strings.Join(append([]string{value}, lines[i+1:]...), "\n"))
			break fields
		}
	}
	if w.Session == "" {
		return nil, false
	}
	return w, true
}

// compactNotice reads a compaction notice and the context sizes it reported.
// Every driver writes the counts as "compacted: before → after tokens" (pi
// marks its estimate with ~), and codex only says "context compacted". A
// transcript written before notices carried a kind is recognized by its text.
func compactNotice(e engine.Event) (before, after int64, ok bool) {
	if e.Kind != "" && e.Kind != engine.NoticeCompact {
		return 0, 0, false
	}
	before, after = compactCounts(e.Text)
	return before, after, e.Kind == engine.NoticeCompact || before > 0 || e.Text == "context compacted"
}

func compactCounts(text string) (int64, int64) {
	rest, found := strings.CutPrefix(text, "compacted: ")
	if !found {
		return 0, 0
	}
	beforeText, rest, found := strings.Cut(rest, " → ")
	if !found {
		return 0, 0
	}
	afterText, found := strings.CutSuffix(rest, " tokens")
	if !found {
		return 0, 0
	}
	before, err := strconv.ParseInt(beforeText, 10, 64)
	if err != nil {
		return 0, 0
	}
	after, err := strconv.ParseInt(strings.TrimPrefix(afterText, "~"), 10, 64)
	if err != nil {
		return 0, 0
	}
	return before, after
}

func rawLine(e engine.Event) string {
	var line string
	switch engine.NormalizeType(e.Type) {
	case engine.TypeToolUse:
		line = strings.TrimSpace(e.Tool + "  " + e.Summary)
	case engine.TypeToolResult:
		line, _, _ = strings.Cut(e.Output, "\n")
	default:
		line, _, _ = strings.Cut(e.Text, "\n")
	}
	if e.Usage != nil {
		u := *e.Usage
		usage := fmt.Sprintf("%s in=%d out=%d cache_read=%d cache_write=%d",
			u.Model, u.Input, u.Output, u.CacheRead, u.CacheWrite)
		if line == "" {
			return usage
		}
		return line + "  ·  " + usage
	}
	return line
}

// SortSessions orders sessions most recently updated first, active ones ahead
// of idle ones at the same time. A stable tie-break keeps the tree from
// reshuffling between frames.
func SortSessions(sessions []model.Session) {
	sort.SliceStable(sessions, func(i, j int) bool {
		a, b := sessions[i], sessions[j]
		if a.Pinned != b.Pinned {
			return a.Pinned
		}
		if a.Active != b.Active {
			return a.Active
		}
		if !a.Updated.Equal(b.Updated) {
			return a.Updated.After(b.Updated)
		}
		return a.Key < b.Key
	})
}
