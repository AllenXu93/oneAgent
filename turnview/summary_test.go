package turnview

import (
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

func TestSummarizeFoldsATurnWithoutItsBlocks(t *testing.T) {
	at := time.Now().UTC()
	events := []engine.Event{
		{Type: engine.TypeUser, Text: "fix the build", Time: at, TurnID: "t1"},
		{Type: engine.TypeThinking, StreamID: "th", Text: "look", Time: at.Add(time.Second), TurnID: "t1"},
		{Type: engine.TypeToolUse, CallID: "c1", Tool: "shell", Summary: "go build", Time: at.Add(2 * time.Second), TurnID: "t1"},
		{Type: engine.TypeToolResult, CallID: "c1", Output: "ok", Time: at.Add(3 * time.Second), TurnID: "t1"},
		{Type: engine.TypeAssistant, StreamID: "a", Text: "it builds now", Time: at.Add(4 * time.Second), TurnID: "t1"},
		{Type: engine.TypeNotice, Kind: engine.NoticeCompact, Text: "compacted", Time: at.Add(5 * time.Second), TurnID: "t1"},
		{Type: engine.TypeUser, Text: "thanks", Time: at.Add(6 * time.Second), TurnID: "t2"},
	}
	turns := Build(events, "", "")
	views := Summarize(turns)
	if len(views) != 2 {
		t.Fatalf("summaries = %+v, want two turns", views)
	}
	first := views[0]
	if first.Key != "id:t1" || first.User != "fix the build" || first.Reply != "it builds now" {
		t.Fatalf("first summary = %+v", first)
	}
	if first.Tools != 1 || first.Thinking != 1 {
		t.Fatalf("counts = tools %d thinking %d", first.Tools, first.Thinking)
	}
	if len(first.Notices) != 1 || first.Notices[0] != "compact: compacted" {
		t.Fatalf("notices = %v", first.Notices)
	}
	// The second turn has no reply yet, so it is still running.
	if views[1].Status != "running" || views[1].Reply != "" {
		t.Fatalf("second summary = %+v", views[1])
	}
}

func TestSummarizeNamesTheLiveTurn(t *testing.T) {
	at := time.Now().UTC()
	turns := Build([]engine.Event{
		{Type: engine.TypeUser, Text: "one", Time: at, TurnID: "t1"},
		{Type: engine.TypeAssistant, Text: "done", Time: at.Add(time.Second), TurnID: "t1"},
		{Type: engine.TypeUser, Text: "two", Time: at.Add(2 * time.Second), TurnID: "t2"},
	}, "", "")
	view := SessionOf("session", "in_progress", "", turns)
	if view.LiveTurnID != "t2" {
		t.Fatalf("live turn = %q, summaries = %+v", view.LiveTurnID, view.Turns)
	}
	// A caller that knows the live turn keeps it even before the turn's first
	// event has been read.
	view = SessionOf("session", "in_progress", "t9", turns)
	if view.LiveTurnID != "t9" {
		t.Fatalf("live turn = %q", view.LiveTurnID)
	}
}

func TestCountTurnsCountsGroupsNotEvents(t *testing.T) {
	at := time.Now().UTC()
	events := []engine.Event{
		{Type: engine.TypeUser, Text: "a", Time: at, TurnID: "t1"},
		{Type: engine.TypeAssistant, Text: "b", Time: at.Add(time.Second), TurnID: "t1"},
		{Type: engine.TypeUser, Text: "c", Time: at.Add(2 * time.Second), TurnID: "t2"},
		{Type: engine.TypeAssistant, Text: "d", Time: at.Add(3 * time.Second), TurnID: "t2"},
		{Type: engine.TypeAssistant, Text: "e", Time: at.Add(4 * time.Second), TurnID: "t2"},
	}
	if got := CountTurns(events); got != 2 {
		t.Fatalf("CountTurns = %d, want 2", got)
	}
	if got := CountTurns(nil); got != 0 {
		t.Fatalf("CountTurns(nil) = %d", got)
	}
}

func TestPreviewKeepsTheStartOfALongReply(t *testing.T) {
	long := strings.Repeat("字", 240)
	got := preview("  " + long + "  ")
	if !strings.HasPrefix(got, "字") || !strings.HasSuffix(got, "…") {
		t.Fatalf("preview = %q", got)
	}
	if n := len([]rune(got)); n != 201 {
		t.Fatalf("preview holds %d runes, want 201", n)
	}
}
