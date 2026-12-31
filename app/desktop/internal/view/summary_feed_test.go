package view

import (
	"context"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
)

// summarySourceFake answers the folded reads a summary feed makes. The tests
// install their pages directly, so nothing runs in the background.
type summarySourceFake struct {
	*fakeSource
	turn     *turnview.Turn
	summary  source.SummaryWindow
	turnKeys []string
}

func (f *summarySourceFake) ReadSummary(context.Context, string, int64, int, bool) (source.SummaryWindow, error) {
	return f.summary, nil
}

func (f *summarySourceFake) ReadTurn(_ context.Context, _, turnKey string) (*turnview.Turn, error) {
	f.turnKeys = append(f.turnKeys, turnKey)
	return f.turn, nil
}

// TestSummaryWindowBuildsRowsWithoutTheTranscript: one folded page is enough
// to show the conversation, with its price and turn count.
func TestSummaryWindowBuildsRowsWithoutTheTranscript(t *testing.T) {
	app := New(&summarySourceFake{fakeSource: newFakeSource(t)})
	key := app.selected
	feed := feedFor(t, app, key)

	app.applySummaryWindow(feed, source.SummaryWindow{Turns: []turnview.TurnView{{
		Key: "id:t1", ID: "t1", User: "first", Reply: "done", Tools: 2,
		Cost: model.CostSummary{CostUSD: 0.25},
	}}})

	d := app.details[key]
	if d == nil || len(d.Turns) != 1 {
		t.Fatalf("detail = %+v, want the folded row", d)
	}
	row := d.Turns[0]
	if !row.Summary || row.ToolCount != 2 || row.Blocks[0].Text != "first" {
		t.Fatalf("row = %+v, want a summary of the first turn", row)
	}
	if d.Cost.CostUSD != 0.25 || d.CostPartial {
		t.Fatalf("cost = %v partial=%v, want the page's whole price", d.Cost, d.CostPartial)
	}
	if got := app.costs[key]; got.CostUSD != 0.25 {
		t.Fatalf("sidebar price = %v, want the page's", got)
	}
}

// TestSummaryRowsMergeWithTheLiveTail: the follow's tail stays a full turn
// while the page above it stays folded, and the order is the transcript's.
func TestSummaryRowsMergeWithTheLiveTail(t *testing.T) {
	app := New(&summarySourceFake{fakeSource: newFakeSource(t)})
	key := app.selected
	feed := feedFor(t, app, key)

	app.applySummaryWindow(feed, source.SummaryWindow{Turns: []turnview.TurnView{
		{Key: "id:t1", ID: "t1", User: "first", Reply: "done", Tools: 2},
		{Key: "id:t2", ID: "t2", User: "second"},
	}})
	app.applyWindowFrame(feed, key, source.ConversationWindow{
		Events: []engine.Event{
			userEvent(0, 2, "t2", "second"),
			{Time: feedAt(1), Turn: 2, TurnID: "t2", Type: engine.TypeAssistant, Text: "answer"},
		},
		Status: "completed",
	})

	d := app.details[key]
	if len(d.Turns) != 2 {
		t.Fatalf("turns = %d, want the folded row and the live tail", len(d.Turns))
	}
	if !d.Turns[0].Summary || d.Turns[0].ToolCount != 2 {
		t.Fatalf("first row = %+v, want it still folded", d.Turns[0])
	}
	if d.Turns[1].Summary || len(d.Turns[1].Blocks) != 2 {
		t.Fatalf("live turn = %+v, want its blocks from the tail", d.Turns[1])
	}
}

// TestOpeningASummaryRowLoadsItsTurn: opening a folded row brings its blocks
// and keeps the row open, without another transcript read.
func TestOpeningASummaryRowLoadsItsTurn(t *testing.T) {
	full := &turnview.Turn{Key: "id:t1", ID: "t1", Blocks: []*model.Block{
		{Kind: model.BlockUser, Text: "first"},
		{Kind: model.BlockTool, Tool: &model.Tool{CallID: "c1", Name: "shell"}},
		{Kind: model.BlockAssistant, Text: "done"},
	}}
	app := New(&summarySourceFake{fakeSource: newFakeSource(t), turn: full})
	key := app.selected
	feed := feedFor(t, app, key)

	app.applySummaryWindow(feed, source.SummaryWindow{Turns: []turnview.TurnView{
		{Key: "id:t1", ID: "t1", User: "first", Reply: "done", Tools: 1},
		{Key: "id:t2", ID: "t2", User: "second"},
	}})
	// The click marks the row open before the read lands.
	app.details[key].Turns[0].Open = true
	app.applyLoadedTurn(feed, "id:t1", full, nil)

	d := app.details[key]
	if len(d.Turns) != 2 {
		t.Fatalf("turns = %d, want the loaded one in place", len(d.Turns))
	}
	got := d.Turns[0]
	if got.Summary || len(got.Blocks) != 3 || !got.Open {
		t.Fatalf("loaded row = %+v, want the full turn left open", got)
	}
	if d.Turns[1].Summary != true {
		t.Fatal("opening one row folded another")
	}
}

// TestEarlierSummaryPageGoesAbove: the page read at the top is prepended, and
// a row the reader had opened keeps its state as the indices shift.
func TestEarlierSummaryPageGoesAbove(t *testing.T) {
	app := New(&summarySourceFake{fakeSource: newFakeSource(t)})
	key := app.selected
	feed := feedFor(t, app, key)

	app.applySummaryWindow(feed, source.SummaryWindow{Turns: []turnview.TurnView{
		{Key: "id:t3", ID: "t3", User: "third", Reply: "done"},
	}})
	app.details[key].Turns[0].Open = true
	feed.summaryEarlier, feed.summaryPrev = true, 9

	app.applyEarlierSummary(feed, source.SummaryWindow{
		Turns: []turnview.TurnView{
			{Key: "id:t1", ID: "t1", User: "first", Reply: "old"},
			{Key: "id:t2", ID: "t2", User: "second", Reply: "older"},
		},
		Previous: 5, HasEarlier: true,
	})

	d := app.details[key]
	if len(d.Turns) != 3 {
		t.Fatalf("turns = %d, want the older page above", len(d.Turns))
	}
	if d.Turns[0].ID != "t1" || d.Turns[1].ID != "t2" || d.Turns[2].ID != "t3" {
		t.Fatalf("order = %s,%s,%s", d.Turns[0].ID, d.Turns[1].ID, d.Turns[2].ID)
	}
	if !d.Turns[2].Open {
		t.Fatal("prepending a page moved the open state to another turn")
	}
	if feed.summaryPrev != 5 || !feed.summaryEarlier {
		t.Fatalf("cursor = %d earlier=%v, want the page's", feed.summaryPrev, feed.summaryEarlier)
	}
}

// TestSummaryCostIsPartialUntilTheSweepEnds: the header is a lower bound while
// older pages are unread, and the sidebar only takes a finished price.
func TestSummaryCostIsPartialUntilTheSweepEnds(t *testing.T) {
	app := New(&summarySourceFake{fakeSource: newFakeSource(t)})
	key := app.selected
	feed := feedFor(t, app, key)

	app.applySummaryWindow(feed, source.SummaryWindow{Turns: []turnview.TurnView{
		{Key: "id:t1", ID: "t1", User: "first", Cost: model.CostSummary{CostUSD: 1}},
	}})
	feed.summaryCostDone = false
	feed.addSummaryCost([]turnview.TurnView{{Key: "id:t2", ID: "t2", Cost: model.CostSummary{CostUSD: 2}}})
	d := app.details[key]
	app.applySummaryCost(feed, d)

	if d.Cost.CostUSD != 3 || !d.CostPartial {
		t.Fatalf("cost = %v partial=%v, want the loaded pages and a lower bound", d.Cost, d.CostPartial)
	}
	if _, ok := app.costs[key]; ok {
		t.Fatal("a partial price reached the sidebar")
	}

	feed.summaryCostDone = true
	app.applySummaryCost(feed, d)
	if d.CostPartial || app.costs[key].CostUSD != 3 {
		t.Fatalf("cost = %v partial=%v sidebar=%v, want the whole price", d.Cost, d.CostPartial, app.costs[key])
	}
}
