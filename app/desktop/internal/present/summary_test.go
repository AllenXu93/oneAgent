package present

import (
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
)

// TestSummariesKeepTheLiveTailAndFoldTheRest: the tail the follow holds stays
// a full turn, the pages above it become folded rows, and the order is the
// transcript's.
func TestSummariesKeepTheLiveTailAndFoldTheRest(t *testing.T) {
	live := &model.Turn{Key: "id:t2", ID: "t2", Status: "running", Blocks: []*model.Block{
		{Kind: model.BlockUser, Text: "second"},
		{Kind: model.BlockTool, Tool: &model.Tool{CallID: "c1", Name: "shell"}},
	}}
	d := &model.Detail{Session: model.Session{Key: "s"}, Turns: []*model.Turn{live}}
	rows := []turnview.TurnView{
		{Key: "id:t1", ID: "t1", User: "first", Reply: "done", Tools: 4},
		{Key: "id:t2", ID: "t2", User: "second"},
	}
	Summaries(d, rows, nil)

	if len(d.Turns) != 2 {
		t.Fatalf("turns = %d, want the folded row and the live tail", len(d.Turns))
	}
	first, second := d.Turns[0], d.Turns[1]
	if !first.Summary || first.ToolCount != 4 || first.Blocks[0].Kind != model.BlockUser {
		t.Fatalf("first row = %+v, want a folded summary", first)
	}
	if second != live {
		t.Fatal("the live tail was replaced by its summary")
	}
}

// TestSummariesPreferALoadedTurn: a turn the reader opened replaces the folded
// row wherever the rows place it.
func TestSummariesPreferALoadedTurn(t *testing.T) {
	loaded := &model.Turn{Key: "id:t1", ID: "t1", Open: true, Blocks: []*model.Block{
		{Kind: model.BlockUser, Text: "first"},
		{Kind: model.BlockTool, Open: true, Tool: &model.Tool{CallID: "c1", Name: "shell"}},
		{Kind: model.BlockAssistant, Text: "done"},
	}}
	d := &model.Detail{Session: model.Session{Key: "s"}}
	Summaries(d, []turnview.TurnView{
		{Key: "id:t1", ID: "t1", User: "first", Reply: "done", Tools: 1},
		{Key: "id:t2", ID: "t2", User: "second"},
	}, map[string]*model.Turn{"id:t1": loaded})

	if len(d.Turns) != 2 || d.Turns[0] != loaded {
		t.Fatalf("turns = %+v, want the loaded turn first", d.Turns)
	}
	if !d.Turns[1].Summary {
		t.Fatal("the unopened row is not folded")
	}
}

func TestSummariesPreserveImagesWhenThePromptIsAboveTheWindow(t *testing.T) {
	reply := &model.Block{Kind: model.BlockAssistant, MessageID: "reply", Text: "complete reply",
		Parts: []engine.MessagePart{{Type: "image", AttachmentID: "shot", Status: "ready"}}}
	turn := &model.Turn{Key: "id:turn", ID: "turn", Blocks: []*model.Block{reply}}
	detail := &model.Detail{Turns: []*model.Turn{turn}}
	Summaries(detail, []turnview.TurnView{{
		Key: turn.Key, ID: turn.ID, User: "original prompt", Reply: "preview", ReplyMessageID: reply.MessageID,
	}}, nil)
	got := detail.Turns[0]
	if got.Summary || len(got.Blocks) != 2 || got.Blocks[0].Text != "original prompt" || got.Blocks[1] != reply {
		t.Fatalf("the full reply should survive the summary merge: %+v", got)
	}
}

// TestSummariesMatchByIDWhenKeysDisagree: the summary and the live window can
// key the same turn differently; its id still keeps it from appearing twice.
func TestSummariesMatchByIDWhenKeysDisagree(t *testing.T) {
	full := &model.Turn{Key: "n:7", ID: "t7", Blocks: []*model.Block{{Kind: model.BlockUser, Text: "seven"}}}
	d := &model.Detail{Session: model.Session{Key: "s"}, Turns: []*model.Turn{full}}
	Summaries(d, []turnview.TurnView{
		{Key: "id:t7", ID: "t7", User: "seven", Tools: 3},
		{Key: "id:t8", ID: "t8", User: "eight"},
	}, nil)

	if len(d.Turns) != 2 {
		t.Fatalf("turns = %d, want two rows, got %+v", len(d.Turns), d.Turns)
	}
	if d.Turns[0] != full || d.Turns[1].ID != "t8" {
		t.Fatalf("turns = %+v, want the full turn kept and the other folded", d.Turns)
	}
}

func TestSummariesMergeOverlappingWindowsInTranscriptOrder(t *testing.T) {
	at := func(second int) time.Time { return time.Unix(int64(second), 0) }
	// The follow page cuts through a long turn and names the fragment
	// from its first tool instead of the original prompt.
	fragment := &model.Turn{
		Key: "id:history_fragment", ID: "history_fragment", Started: at(20), Finished: at(30),
		Blocks: []*model.Block{{Kind: model.BlockAssistant, MessageID: "reply", Text: "same answer"}},
	}
	between := &model.Turn{Key: "id:between", ID: "between", Started: at(35), Finished: at(36)}
	live := &model.Turn{Key: "id:live", ID: "live", Started: at(60), Finished: at(61)}
	rows := []turnview.TurnView{
		{Key: "id:history_old", ID: "history_old", User: "old question", Reply: "same answer",
			ReplyMessageID: "reply", Started: at(10), Finished: at(30)},
		{Key: "id:newer", ID: "newer", User: "next question", Started: at(40), Finished: at(50)},
	}
	for _, tail := range [][]*model.Turn{{fragment, between, live}, {fragment, live}, {fragment, between, live}} {
		d := &model.Detail{Turns: tail}
		Summaries(d, rows, nil)
		var got []string
		for _, turn := range d.Turns {
			got = append(got, turn.ID)
		}
		want := []string{"history_old", "newer", "live"}
		if len(tail) == 3 {
			want = []string{"history_old", "between", "newer", "live"}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("turn order = %v, want %v", got, want)
		}
	}
}

func TestClippedTailKeepsSteersWithoutDuplicates(t *testing.T) {
	row := turnview.TurnView{Key: "id:t", ID: "t", User: "start", UserMessageID: "prompt", Reply: "done", ReplyMessageID: "reply",
		Steers: []turnview.Steer{{Text: "one", MessageID: "1"}, {Text: "two", MessageID: "2"}}}
	for _, cut := range []int{0, 1, 2, 3} {
		turn := turnview.SummaryTurn(row)
		turn.Blocks = turn.Blocks[cut:]
		turn.Summary = false
		d := &model.Detail{Turns: []*model.Turn{turn}}
		Summaries(d, []turnview.TurnView{row}, nil)
		var ids []string
		for _, b := range d.Turns[0].Blocks {
			ids = append(ids, b.MessageID)
		}
		if !slices.Equal(ids, []string{"prompt", "1", "2", "reply"}) {
			t.Fatalf("cut %d: %v", cut, ids)
		}
	}
}

func TestOrderedSummaryKeepsHistoryAndNewerLiveTextAfterOpeningDetails(t *testing.T) {
	row := turnview.TurnView{Key: "id:t", ID: "t", Finished: time.Unix(2, 0), Blocks: []*model.Block{
		{Kind: model.BlockUser, Text: "question", MessageID: "u"}, {Kind: model.BlockAssistant, Text: "progress", MessageID: "a"},
	}}
	loaded := map[string]*model.Turn{row.Key: {ID: row.ID, Key: row.Key, Blocks: []*model.Block{{Kind: model.BlockTool}}}}
	live := &model.Turn{ID: row.ID, Key: row.Key, Finished: row.Finished, Blocks: []*model.Block{row.Blocks[1]}}
	d := &model.Detail{Turns: []*model.Turn{live}}
	Summaries(d, []turnview.TurnView{row}, loaded)
	if len(d.Turns[0].Blocks) != 2 || d.Turns[0].Blocks[0].Text != "question" {
		t.Fatal("detail displaced the prompt")
	}
	live.Blocks = append(row.Blocks, &model.Block{Kind: model.BlockAssistant, Text: "new", Streaming: true})
	d.Turns = []*model.Turn{live}
	Summaries(d, []turnview.TurnView{row}, loaded)
	if d.Turns[0] != live {
		t.Fatal("detail displaced live text")
	}
	live.Blocks = live.Blocks[1:]
	d.Turns = []*model.Turn{live}
	Summaries(d, []turnview.TurnView{row}, loaded)
	if b := d.Turns[0].Blocks; len(b) != 3 || b[0].Text != "question" || b[1].Text != "progress" || b[2].Text != "new" {
		t.Fatal("clipped streaming window lost earlier messages")
	}
}
