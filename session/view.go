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
)

// Tool events of the default view say how the call went in Text.
const (
	ToolOK      = "ok"
	ToolFailed  = "failed"
	ToolPending = "pending" // no result yet
)

// Project shows a transcript in a view. A "tool" event has the call's Tool, CallID and
// Summary, Text for how it went, OutputBytes for the size of its output, and Output
// only when it failed. The transcript's cursor is unchanged.
func Project(t store.Transcript, view View) store.Transcript {
	t.Events = project(t.Events, view)
	return t
}

func project(events []engine.Event, view View) []engine.Event {
	if view == ViewFull {
		return events
	}
	out := make([]engine.Event, 0, len(events))
	// Calls waiting for their result, by ID. A CLI that gives no ID (agy) is matched in order.
	byID := map[string]int{}
	var anonymous []int
	for _, e := range events {
		switch e.Type {
		case "user", "text", "error":
			out = append(out, e)
		case "status":
			if view == ViewDefault {
				out = append(out, e)
			}
		case "tool_use":
			if view != ViewDefault {
				continue
			}
			summary := e.Summary
			if summary == "" {
				summary = engine.Summary(e.Tool, e.Input)
			}
			call := engine.Event{Time: e.Time, Turn: e.Turn, Type: "tool", Tool: e.Tool, CallID: e.CallID, Summary: summary, Text: ToolPending}
			if e.CallID != "" {
				byID[e.CallID] = len(out)
			} else {
				anonymous = append(anonymous, len(out))
			}
			out = append(out, call)
		case "tool_result":
			if view != ViewDefault {
				continue
			}
			index, found := byID[e.CallID]
			if found {
				delete(byID, e.CallID)
			} else if e.CallID == "" && len(anonymous) > 0 {
				index, found, anonymous = anonymous[0], true, anonymous[1:]
			}
			if !found {
				// The call is outside this page of the transcript.
				index = len(out)
				out = append(out, engine.Event{Time: e.Time, Turn: e.Turn, Type: "tool", Tool: e.Tool, CallID: e.CallID})
			}
			call := &out[index]
			call.Text, call.IsError = ToolOK, e.IsError
			call.OutputBytes = e.OutputBytes
			if call.OutputBytes == 0 {
				call.OutputBytes = len(e.Output)
			}
			if e.IsError {
				call.Text, call.Output = ToolFailed, e.Output
			}
		}
	}
	return out
}
