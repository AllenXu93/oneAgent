package engine

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Canonicalize fills the fields every transcript consumer reads, so a session
// collected from any CLI reaches storage in one shape. It is deterministic: the
// same events always produce the same turn ids and call ids, which keeps a
// rewritten event's identity stable.
//
//   - Every event belongs to a turn. A CLI that records turn ids keeps them; for
//     one that does not, a user message starts the next turn and the event gets
//     an id of its own.
//   - A tool_use carries its Kind, its Summary and the canonical argument
//     fields, and a stable CallID even when the CLI numbered none.
//   - A tool_result without a CallID is attached to the tool call it answers, so
//     a host pairs calls and results the same way for every CLI.
//
// The caller passes a whole conversation in transcript order. A partial page
// cannot assign turns correctly, since the turn depends on the user messages
// before it.
func Canonicalize(events []Event) []Event {
	return canonicalize(events, false)
}

// CanonicalizeWindow joins separately loaded history pages. The turn key
// derives from the starting message, so loading an older page does not renumber it.
func CanonicalizeWindow(events []Event) []Event {
	return canonicalize(events, true)
}

func canonicalize(events []Event, window bool) []Event {
	out := make([]Event, len(events))
	copy(out, events)
	turn := ""
	ordinal := 0
	haveTurnBoundary := false
	var open []int
	toolNo := 0
	for i := range out {
		e := &out[i]
		e.Type = NormalizeType(e.Type)
		if window && LegacyTurnID(e.TurnID) {
			if strings.HasPrefix(e.CallID, e.TurnID+":tool:") {
				e.CallID = ""
			}
			e.TurnID, e.Turn = "", 0
		}
		isUser := e.Type == TypeUser && (strings.TrimSpace(e.Text) != "" || window && len(e.Parts) > 0)
		switch {
		case e.TurnID != "":
			haveTurnBoundary = true
			if e.TurnID != turn {
				turn = e.TurnID
				open, toolNo = nil, 0
			}
			// Keep the counter in step with a recorded turn number, so an
			// unlabelled event that follows it gets a sensible number too. It
			// may not rewind: a managed turn merged into a native transcript
			// carries its own small numbering, and adopting it would give the
			// next native prompt an id already used earlier in the same
			// conversation, folding two unrelated turns into one.
			if e.Turn != 0 {
				ordinal = max(ordinal, e.Turn)
			} else {
				ordinal++
				e.Turn = ordinal
			}
		case isUser && haveTurnBoundary && e.Kind != UserSteer:
			ordinal++
			turn = canonicalTurnID(*e, ordinal, window)
			open, toolNo = nil, 0
			e.TurnID, e.Turn = turn, ordinal
		default:
			if turn == "" {
				ordinal++
				turn = canonicalTurnID(*e, ordinal, window)
			}
			e.TurnID, e.Turn = turn, ordinal
		}
		haveTurnBoundary = haveTurnBoundary || isUser

		switch e.Type {
		case TypeToolUse:
			fillToolFields(e)
			if e.Summary == "" {
				e.Summary = e.Tool
			}
			if e.CallID == "" {
				toolNo++
				e.CallID = fmt.Sprintf("%s:tool:%d", turn, toolNo)
			}
			open = append(open, i)
		case TypeToolResult:
			match := -1
			if e.CallID != "" {
				for j, idx := range open {
					if out[idx].CallID == e.CallID {
						match = j
						break
					}
				}
			} else {
				// The oldest open call of the same tool: a CLI that omits call
				// ids writes one result per call, in the order the calls were
				// made, so the first result belongs to the first call. A bare
				// result (agy names neither the call nor the tool) takes the
				// oldest call whatever it was.
				for j := 0; j < len(open); j++ {
					idx := open[j]
					if e.Tool == "" || out[idx].Tool == e.Tool {
						match = j
						break
					}
				}
				if match >= 0 {
					e.CallID = out[open[match]].CallID
					if e.Tool == "" {
						e.Tool = out[open[match]].Tool
					}
				}
			}
			if match >= 0 {
				open = append(open[:match], open[match+1:]...)
			}
		}
	}
	return out
}

// LegacyTurnID reports whether an ID came from a page-relative ordinal.
func LegacyTurnID(id string) bool {
	_, err := strconv.Atoi(strings.TrimPrefix(id, "c"))
	return strings.HasPrefix(id, "c") && err == nil
}

// IndexTranscript assigns identities and order from the whole conversation.
// anchors supplies a durable source message ID for each event, independent of
// the display message ID kept by a merged worker transcript.
func IndexTranscript(events []Event, anchors []string) []Event {
	input := make([]Event, len(events))
	copy(input, events)
	for i := range input {
		if anchors != nil && anchors[i] != "" {
			input[i].MessageID = anchors[i]
		}
	}
	out := CanonicalizeWindow(input)
	anchorsByTurn := make(map[string]string)
	for _, e := range out {
		if e.Type == TypeUser && strings.HasPrefix(e.TurnID, "history_") && anchorsByTurn[e.TurnID] == "" && e.MessageID != "" {
			anchorsByTurn[e.TurnID] = "history_" + e.MessageID
		}
	}
	orders := make(map[string]int)
	started := make(map[string]time.Time)
	for i := range out {
		e := &out[i]
		e.MessageID = events[i].MessageID
		if id := anchorsByTurn[e.TurnID]; id != "" && id != e.TurnID {
			if tail, ok := strings.CutPrefix(e.CallID, e.TurnID+":tool:"); ok {
				e.CallID = id + ":tool:" + tail
			}
			e.TurnID = id
		}
		e.Position = i + 1
		if orders[e.TurnID] == 0 {
			orders[e.TurnID] = len(orders) + 1
			started[e.TurnID] = e.Time
		}
		e.TurnOrder, e.TurnStarted = orders[e.TurnID], started[e.TurnID]
	}

	return out
}

// CompareTranscriptPosition keeps entries without a backend position (legacy
// events or drafts) in encounter order after the indexed part.
func CompareTranscriptPosition(a, b int) int {
	if a == 0 {
		if b == 0 {
			return 0
		}
		return 1
	}
	if b == 0 {
		return -1
	}
	return cmp.Compare(a, b)
}

// SortTranscript orders persisted events according to the backend. Unindexed
// sources retain the order in which they were received.
func SortTranscript(events []Event) {
	slices.SortStableFunc(events, func(a, b Event) int { return CompareTranscriptPosition(a.Position, b.Position) })
}

// TranscriptWindow assembles event pages. Overlaps are replaced by message
// identity, and only older backends still need client-side turn recovery.
func TranscriptWindow(events []Event) []Event {
	seen := make(map[string]bool, len(events))
	out := make([]Event, 0, len(events))
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e.MessageID != "" {
			if seen[e.MessageID] {
				continue
			}
			seen[e.MessageID] = true
		}
		out = append(out, e)
	}
	slices.Reverse(out)
	SortTranscript(out)
	if len(out) > 0 && out[0].Position == 0 {
		return CanonicalizeWindow(out)
	}
	return out
}

func canonicalTurnID(event Event, ordinal int, window bool) string {
	if window && event.MessageID != "" {
		return "history_" + event.MessageID
	}
	return fmt.Sprintf("c%d", ordinal)
}

// fillToolFields gives a tool_use the canonical shape every reader expects:
// its Kind, its one-line Summary, and the arguments a host renders. The caller
// may have set any of them already, as a driver that knows its own tool names
// does.
func fillToolFields(e *Event) {
	if e.Kind == "" {
		e.Kind = ToolKind(e.Tool)
	}
	if e.Summary == "" {
		e.Summary = Summary(e.Tool, e.Input)
	}
	if e.Command == "" {
		e.Command = inputText(e.Input, "command", "cmd", "script")
	}
	if e.Path == "" {
		e.Path = inputText(e.Input, "file_path", "path", "filename", "notebook_path", "target_file", "target")
	}
	if e.Pattern == "" {
		e.Pattern = inputText(e.Input, "pattern", "query", "regex")
	}
	if e.OldText == "" {
		e.OldText = inputText(e.Input, "old_string", "old_text", "oldString", "oldText", "before")
	}
	if e.NewText == "" {
		e.NewText = inputText(e.Input, "new_string", "new_text", "newString", "newText", "after", "content")
	}
}

// inputText returns the first key present as text, in the caller's key order.
// An array of strings, as a shell tool's command can be, joins with spaces.
func inputText(input json.RawMessage, keys ...string) string {
	fields := topLevelFields(input)
	for _, key := range keys {
		for _, f := range fields {
			if f.key == key {
				return f.text()
			}
		}
	}
	return ""
}
