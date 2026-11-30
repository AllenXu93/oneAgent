package present

import (
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/turnview"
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
