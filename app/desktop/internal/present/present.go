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
	}
	if len(events) == 0 {
		return d
	}

	turns := map[string]*model.Turn{}
	turnEvents := map[string][]engine.Event{}
	var order []string
	tools := map[string]*model.Block{}
	streams := map[string]*model.Block{}
	// Collected transcripts have no turn columns: every event comes back with
	// Turn 0 and no TurnID. A user message starts the next turn there, which
	// is the same rule the managed transcript records explicitly.
	auto, currentAuto := 0, ""

	for _, e := range events {
		key := turnKey(e)
		kind := engine.NormalizeType(e.Type)
		if e.TurnID == "" && e.Turn == 0 {
			if currentAuto == "" ||
				(kind == engine.TypeUser && strings.TrimSpace(e.Text) != "" &&
					turns[currentAuto] != nil && len(turns[currentAuto].Blocks) > 0) {
				currentAuto = fmt.Sprintf("auto:%d", auto)
				auto++
			}
			key = currentAuto
		}
		t, ok := turns[key]
		if !ok {
			t = &model.Turn{
				ID:     e.TurnID,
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
			if strings.TrimSpace(e.Text) == "" {
				continue
			}
			t.Blocks = append(t.Blocks, &model.Block{
				Kind: model.BlockUser,
				Time: e.Time,
				Text: e.Text,
			})

		case engine.TypeAssistant:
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
				Kind: model.BlockAssistant,
				Time: e.Time,
				Text: e.Text,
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
				Kind: model.BlockTool,
				Time: e.Time,
				Tool: tool,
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

		case engine.TypeNotice:
			if strings.TrimSpace(e.Text) == "" {
				continue
			}
			t.Blocks = append(t.Blocks, &model.Block{
				Kind: model.BlockNotice,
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

// turnKey groups events of one turn. TurnID is preferred; older transcripts
// have only Turn, and a session-level event with neither gets a turn of its
// own.
func turnKey(e engine.Event) string {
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

// tool builds a tool card from a tool_use event.
func tool(e engine.Event) *model.Tool {
	t := &model.Tool{
		CallID:  e.CallID,
		Name:    e.Tool,
		Kind:    e.Kind,
		Summary: e.Summary,
		Status:  "pending",
	}
	if t.Name == "" {
		t.Name = "tool"
	}
	if t.Kind == "" {
		t.Kind = engine.ToolKind(t.Name)
	}
	if t.Kind == "" {
		t.Kind = model.ToolOther
	}

	in := parseInput(e.Input)
	t.Input = pretty(e.Input)
	t.Command = fieldString(in, "command", "cmd", "script")
	t.Path = fieldString(in, "file_path", "path", "filename", "notebook_path", "target_file", "target")
	t.Pattern = fieldString(in, "pattern", "query", "regex")
	t.OldText = fieldString(in, "old_string", "old_text", "oldString", "oldText", "before")
	t.NewText = fieldString(in, "new_string", "new_text", "newString", "newText", "after", "content")

	if t.Summary == "" {
		t.Summary = engine.Summary(t.Name, e.Input)
	}
	if t.Summary == "" {
		t.Summary = t.Name
	}
	return t
}

func applyResult(t *model.Tool, e engine.Event) {
	t.Output = e.Output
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

func parseInput(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}

// fieldString returns the first key present as text. An array of strings, as a
// shell tool's command can be, joins with spaces.
func fieldString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		v, ok := m[k]
		if !ok {
			continue
		}
		switch v := v.(type) {
		case string:
			return v
		case []any:
			var parts []string
			for _, p := range v {
				if s, ok := p.(string); ok {
					parts = append(parts, s)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, " ")
			}
		}
	}
	return ""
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
