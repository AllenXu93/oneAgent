package turnview

import (
	"reflect"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// Build and Apply are the two ways the desktop folds a turn: once from a whole
// transcript, once one live frame at a time. They must agree, or a frame
// applied in place would render differently from a rebuild of the same events.
func TestBuildAndApplyAgree(t *testing.T) {
	at := time.Now().UTC()
	events := []engine.Event{
		{Type: engine.TypeUser, Text: "fix it", Time: at, TurnID: "t1"},
		{Type: engine.TypeThinkingDelta, StreamID: "s1", Text: "look", Time: at.Add(time.Second), TurnID: "t1"},
		{Type: engine.TypeThinking, StreamID: "s1", Text: "look closer", Time: at.Add(2 * time.Second), TurnID: "t1"},
		{Type: engine.TypeToolUse, CallID: "c1", Tool: "shell", Summary: "go test", Time: at.Add(3 * time.Second), TurnID: "t1"},
		{Type: engine.TypeToolResult, CallID: "c1", Output: "ok", Time: at.Add(4 * time.Second), TurnID: "t1"},
		{Type: engine.TypeAssistantDelta, StreamID: "s2", Text: "it ", Time: at.Add(5 * time.Second), TurnID: "t1"},
		{Type: engine.TypeAssistantDelta, StreamID: "s2", Text: "passes", Time: at.Add(6 * time.Second), TurnID: "t1"},
		{Type: engine.TypeAssistant, StreamID: "s2", Text: "it passes", Time: at.Add(7 * time.Second), TurnID: "t1"},
		{Type: engine.TypeNotice, Kind: engine.NoticeCompact, Text: "compacted: 10 → 5 tokens", Time: at.Add(8 * time.Second), TurnID: "t1"},
	}
	built := Build(events, "", "")
	if len(built) != 1 {
		t.Fatalf("built %d turns, want 1", len(built))
	}

	applied := &Turn{ID: "t1", Key: Key(events[0])}
	for _, e := range events {
		if e.Time.After(applied.Finished) {
			applied.Finished = e.Time
		}
		if !Apply(applied, e) {
			t.Fatalf("Apply rejected %+v", e)
		}
	}
	if !reflect.DeepEqual(applied.Blocks, built[0].Blocks) {
		t.Fatalf("incremental blocks differ:\n%+v\n%+v", applied.Blocks, built[0].Blocks)
	}
	if got, want := Status(applied), built[0].Status; got != want {
		t.Fatalf("incremental status = %q, built %q", got, want)
	}
}

// A tool result whose call is not in the same turn still carries output; the
// transcript build shows it as its own card.
func TestBuildKeepsAToolResultWithoutItsCall(t *testing.T) {
	at := time.Now().UTC()
	turns := Build([]engine.Event{
		{Type: engine.TypeUser, Text: "go", Time: at, TurnID: "t1"},
		{Type: engine.TypeToolResult, CallID: "c1", Tool: "shell", Output: "done", Time: at.Add(time.Second), TurnID: "t1"},
	}, "", "")
	if len(turns) != 1 || len(turns[0].Blocks) != 2 {
		t.Fatalf("blocks = %+v, want the prompt and the orphan result", turns)
	}
	b := turns[0].Blocks[1]
	if b.Tool == nil || b.Tool.Status != "ok" || b.Tool.Output != "done" {
		t.Fatalf("orphan result block = %+v", b)
	}
}

// A client may call a turn by the summary's key, the bare id, or the
// prefixed id; all three name the same row.
func TestFindAcceptsEitherTurnName(t *testing.T) {
	turns := Build([]engine.Event{
		{Type: engine.TypeUser, Text: "go", Time: time.Now().UTC(), TurnID: "t1"},
	}, "", "")
	for _, key := range []string{"id:t1", "t1"} {
		if got := Find(turns, key); got == nil || got.Key != "id:t1" {
			t.Fatalf("Find(%q) = %+v", key, got)
		}
	}
	if got := Find(turns, "id:other"); got != nil {
		t.Fatalf("Find(other) = %+v", got)
	}
}
