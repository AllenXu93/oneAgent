package session

import (
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// View says how much of a transcript a reader wants. Most of a transcript is tool
// output and tool input, which people rarely read, so the default leaves them out.
type View string

const (
	// ViewDefault is the conversation, with one "tool" event for each tool call that
	// joins the call and its result. A failed call keeps the tail of its output.
	ViewDefault View = ""
	// ViewChat is only what was said: the user, the replies and errors.
	ViewChat View = "chat"
	// ViewFull is everything stored, with thinking and the tools' input and output.
	ViewFull View = "full"
	// ViewSummary is the transcript's turns folded to their summaries: the
	// prompt, the start of the reply, notices and counts, without blocks. A
	// shell renders its rows from these and asks for one turn's blocks with
	// ViewTurn when a row is opened. It is not a projection of events, so a
	// caller folds it with turnview rather than passing it to Project.
	ViewSummary View = "summary"
	// ViewTurn is one turn's blocks, named by the request's turn key.
	ViewTurn View = "turn"
)

// Tool events of the default view say how the call went in Text.
const (
	ToolOK      = "ok"
	ToolFailed  = "failed"
	ToolPending = "pending" // no result yet
)

// ToolEvent is the view event kind that joins a call and its result.
const ToolEvent = "tool"

// Project shows a transcript in a view. A "tool" event has the call's Tool, CallID and
// Summary, Text for how it went, OutputBytes for the size of its output, and Output
// only when it failed. The transcript's cursor is unchanged.
func Project(t store.Transcript, view View) store.Transcript {
	t.Events, _ = ProjectWith(t.Events, view, nil)
	return t
}

// ProjectWith projects a page of events and returns the tool calls still waiting for
// their result. Passing that list as pending to the next page lets a result that lands
// on a later page join its call instead of showing up as an anonymous tool event.
func ProjectWith(events []engine.Event, view View, pending []engine.Event) ([]engine.Event, []engine.Event) {
	if view == ViewFull {
		return events, nil
	}
	out := make([]engine.Event, 0, len(events))
	// A call waiting for its result. Index is where it was written in out, or -1 when
	// an earlier page already showed it. A CLI that gives no ID (agy) is matched in order.
	type call struct {
		event engine.Event
		index int
		done  bool
	}
	byID := map[string]*call{}
	var anonymous, order []*call
	for _, e := range pending {
		c := &call{event: e, index: -1}
		order = append(order, c)
		if e.CallID != "" {
			byID[e.CallID] = c
		} else {
			anonymous = append(anonymous, c)
		}
	}
	for _, e := range events {
		switch e.Type {
		case engine.TypeUser, engine.TypeAssistant, engine.TypeError:
			out = append(out, e)
		case engine.TypeUsage:
			// Token accounting rides through every view; the display layer skips the
			// events themselves and totals them in the page footer.
			out = append(out, e)
		case engine.TypeNotice:
			if view == ViewDefault || e.Kind == engine.ActionRequested || e.Kind == engine.ActionResolved {
				out = append(out, e)
			}
		case engine.TypeToolUse:
			if view != ViewDefault {
				continue
			}
			summary := e.Summary
			if summary == "" {
				summary = engine.Summary(e.Tool, e.Input)
			}
			shown := engine.Event{Time: e.Time, Turn: e.Turn, TurnID: e.TurnID, Position: e.Position, TurnOrder: e.TurnOrder, TurnStarted: e.TurnStarted, MessageID: e.MessageID, Type: ToolEvent, Tool: e.Tool, CallID: e.CallID, Summary: summary, Text: ToolPending}
			c := &call{event: shown, index: len(out)}
			order = append(order, c)
			if e.CallID != "" {
				byID[e.CallID] = c
			} else {
				anonymous = append(anonymous, c)
			}
			out = append(out, shown)
		case engine.TypeToolResult:
			if view != ViewDefault {
				continue
			}
			var c *call
			if e.CallID != "" {
				c, byID[e.CallID] = byID[e.CallID], nil
			} else if len(anonymous) > 0 {
				c, anonymous = anonymous[0], anonymous[1:]
			}
			done := engine.Event{Time: e.Time, Turn: e.Turn, TurnID: e.TurnID, Position: e.Position, TurnOrder: e.TurnOrder, TurnStarted: e.TurnStarted, MessageID: e.MessageID, Type: ToolEvent, Tool: e.Tool, CallID: e.CallID, Text: ToolOK, IsError: e.IsError, Parts: e.Parts}
			done.OutputBytes = e.OutputBytes
			if done.OutputBytes == 0 {
				done.OutputBytes = len(e.Output)
			}
			if e.IsError {
				done.Text, done.Output = ToolFailed, e.Output
			}
			if c != nil {
				c.done = true
			}
			if c != nil && c.index >= 0 {
				// The call is on this page: fill in the event already written for it.
				s := &out[c.index]
				s.Parts = done.Parts
				s.Text, s.IsError, s.OutputBytes, s.Output = done.Text, done.IsError, done.OutputBytes, done.Output
				continue
			}
			if c != nil {
				// The call was shown on an earlier page.
				if done.Tool == "" {
					done.Tool = c.event.Tool
				}
				done.Summary = c.event.Summary
			}
			out = append(out, done)
		}
	}
	var waiting []engine.Event
	for _, c := range order {
		if !c.done {
			waiting = append(waiting, c.event)
		}
	}
	return out, waiting
}
