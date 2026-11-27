// Package present turns a transcript's raw engine events into the structured
// turns the desktop shows. The folding rules live in package turnview, which
// the daemon shares; this package adds the desktop's raw log and session
// metadata to them.
package present

import (
	"fmt"
	"sort"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/turnview"
)

// Detail builds one session's structured conversation. Events are expected in
// transcript order; turns are kept in the order they first appear.
func Detail(s model.Session, events []engine.Event) *model.Detail {
	d := &model.Detail{
		Session: s,
		Cost:    turnview.Sum(events, s.Model),
		Raw:     raw(events),
		Actions: engine.PendingActions(events),
	}
	if len(events) > 0 {
		if s.Engine == "agy" {
			events = foldRecoveredAgyToolErrors(events, s.Status == "in_progress")
		}
		d.Turns = turnview.Build(events, s.Model, s.Effort)
	}
	return d
}

// AGY can record the same tool failure in its native history and the live
// call's result. A later reply confirms that the error did not end the turn.
func foldRecoveredAgyToolErrors(events []engine.Event, running bool) []engine.Event {
	lastReply := map[string]int{}
	toolFailures := map[[2]string]bool{}
	for i, e := range events {
		switch engine.NormalizeType(e.Type) {
		case engine.TypeAssistant:
			if strings.TrimSpace(e.Text) != "" || len(e.Parts) > 0 {
				lastReply[TurnKey(e)] = i
			}
		case engine.TypeToolResult:
			if e.IsError && e.Output != "" {
				message := strings.TrimSpace(e.Output)
				if reason, ok := agyToolError(message); ok {
					message = reason
				}
				toolFailures[[2]string{TurnKey(e), message}] = true
			}
		}
	}

	latest := TurnKey(events[len(events)-1])
	var display []engine.Event
	for i, e := range events {
		if engine.NormalizeType(e.Type) == engine.TypeError {
			key := TurnKey(e)
			reason, toolError := agyToolError(e.Text)
			if toolError && (lastReply[key] > i || running && key == latest) {
				if display == nil {
					display = make([]engine.Event, 0, len(events))
					display = append(display, events[:i]...)
				}
				if toolFailures[[2]string{key, reason}] {
					continue
				}
				e.Type, e.Output, e.Text, e.IsError = engine.TypeToolResult, e.Text, "", true
			}
		}
		if display != nil {
			display = append(display, e)
		}
	}
	if display != nil {
		return display
	}
	return events
}

func agyToolError(text string) (string, bool) {
	created, rest, _ := strings.Cut(text, "\n")
	completed, body, _ := strings.Cut(rest, "\n")
	if !strings.HasPrefix(created, "Created At: ") || !strings.HasPrefix(completed, "Completed At: ") {
		return "", false
	}
	reason, ok := strings.CutPrefix(body, "Encountered error in step execution:")
	reason = strings.TrimSpace(reason)
	return reason, ok && reason != ""
}

// ApplyDelta appends one assistant or thinking delta to the live turn without
// rebuilding the conversation. It reports false when the detail cannot take
// the delta in place — a different turn, or a stream it does not know where to
// put — so the caller rebuilds from the whole window instead.
func ApplyDelta(d *model.Detail, e engine.Event) bool {
	if d == nil || len(d.Turns) == 0 {
		return false
	}
	return turnview.ApplyDelta(d.Turns[len(d.Turns)-1], e)
}

// TurnKey groups events of one turn, matching the key turnview gives the turn
// it builds. The window uses it to match a turn's whole-session price.
func TurnKey(e engine.Event) string {
	return turnview.Key(e)
}

// raw is a compact, ordered event log for the raw view: time, type and a
// one-line description of each event.
func raw(events []engine.Event) []string {
	lines := make([]string, 0, len(events))
	for _, e := range events {
		lines = append(lines, rawEntry(e))
	}
	return lines
}

// rawEntry formats one event for the raw log.
func rawEntry(e engine.Event) string {
	return e.Time.Format("15:04:05.000") + "  " +
		fmt.Sprintf("%-14s", engine.NormalizeType(e.Type)) + "  " + rawLine(e)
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
