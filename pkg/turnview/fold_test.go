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

// A driver reports a writer conflict with the kind, not a phrase the host has to
// know. The block and the turn carry it through to the view.
func TestWriterBusyKindMarksIncompleteWithoutMatchingText(t *testing.T) {
	at := time.Now().UTC()
	events := []engine.Event{
		{Type: engine.TypeUser, Text: "hello", Time: at, TurnID: "t1"},
		{Type: engine.TypeError, Text: "the remote agent refused this turn", ErrorKind: engine.ErrorKindBusy, Time: at.Add(time.Second), TurnID: "t1"},
	}
	turns := Build(events, "", "")
	if len(turns) != 1 {
		t.Fatalf("built %d turns, want 1", len(turns))
	}
	if turns[0].Status != "incomplete" {
		t.Fatalf("status = %q, want incomplete", turns[0].Status)
	}
	last := turns[0].Blocks[len(turns[0].Blocks)-1]
	if last.Kind != BlockError || last.ErrorKind != engine.ErrorKindBusy {
		t.Fatalf("block = %+v, want an error block carrying ErrorKindBusy", last)
	}
}

// Older transcripts have no kind, so the shared phrase matcher still has to work.
func TestWriterBusyTextStillMarksIncomplete(t *testing.T) {
	at := time.Now().UTC()
	events := []engine.Event{
		{Type: engine.TypeUser, Text: "hello", Time: at, TurnID: "t1"},
		{Type: engine.TypeError, Text: "Session is already in use", Time: at.Add(time.Second), TurnID: "t1"},
	}
	turns := Build(events, "", "")
	if turns[0].Status != "incomplete" {
		t.Fatalf("status = %q, want incomplete", turns[0].Status)
	}
	last := turns[0].Blocks[len(turns[0].Blocks)-1]
	if last.ErrorKind != engine.ErrorKindBusy {
		t.Fatalf("ErrorKind = %q, want busy", last.ErrorKind)
	}
}

func TestComputerCompletionReplacesStreamAndFolds(t *testing.T) {
	turn := &Turn{Key: "k"}
	events := []engine.Event{
		{Type: engine.TypeToolUse, Kind: engine.ToolKindComputer, Summary: "检查输入框", CallID: "c"},
		{Type: engine.TypeToolResult, CallID: "c"},
		{Type: engine.TypeAssistantDelta, StreamID: "s", Text: "::browser-com"},
		{Type: engine.TypeNotice, Kind: engine.NoticeComputerComplete, StreamID: "s", Text: "Closed window"},
		{Type: engine.TypeAssistant, Text: "done"},
	}
	var window []engine.Event
	for _, e := range events {
		if !Apply(turn, e) {
			t.Fatal(e)
		}
		window = MergeWindowEvent(window, e)
	}
	if len(window) != 4 || len(turn.Blocks) != 3 || turn.Blocks[1].Kind != BlockNotice {
		t.Fatalf("%+v", turn.Blocks)
	}
	blocks := ConversationPage([]*Turn{turn}, "codex", false)[0].Blocks
	if len(blocks) != 2 || blocks[1].Text != "done" {
		t.Fatalf("%+v", blocks)
	}
	g := blocks[0].Steps
	if g == nil || g.To != 2 || g.Tools != 1 || g.Kinds["computer"] != 1 || g.ComputerTitle != "Closed window" || g.Pending != 0 {
		t.Fatalf("%+v", g)
	}
}

func TestComputerCommandCountPreservesCodeMode(t *testing.T) {
	code := &Tool{Name: "exec", Kind: ToolOther}
	turn := &Turn{Blocks: []*Block{
		{Kind: BlockTool, Tool: &Tool{Kind: engine.ToolKindComputer}},
		{Kind: BlockTool, Tool: code},
	}}
	other := ConversationPage([]*Turn{turn}, "claude", false)[0]
	if other.Blocks[0].Steps.Kinds[ToolShell] != 0 {
		t.Fatal("Codex command wrapper applied to another driver")
	}
	row := ConversationPage([]*Turn{turn}, "codex", false)[0]
	if g := row.Blocks[0].Steps; g.Tools != 2 || g.Kinds[ToolShell] != 1 || code.Kind != ToolOther {
		t.Fatalf("group %+v, tool %+v", g, code)
	}
}
