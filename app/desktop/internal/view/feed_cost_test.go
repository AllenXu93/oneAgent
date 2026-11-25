package view

import (
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/engine"
)

func usageEvent(turn, id, model string, input int64, at time.Time) engine.Event {
	return engine.Event{
		Type: engine.TypeUsage, TurnID: turn, Time: at, UsageID: id,
		Usage: &engine.TokenUsage{Model: model, Input: input},
	}
}

// A page and the whole transcript overlap, so the ledger must count each call
// once: the session's price is the same whichever pages happen to be loaded.
func TestSessionCostCountsEachCallOnceAcrossPages(t *testing.T) {
	now := time.Now()
	first := usageEvent("t1", "u1", "deepseek-v4-flash", 1_000_000, now.Add(-2*time.Hour))
	second := usageEvent("t2", "u2", "deepseek-v4-flash", 2_000_000, now.Add(-time.Hour))
	samePage := usageEvent("t1", "u1", "deepseek-v4-flash", 1_000_000, now.Add(-2*time.Hour))

	c := newSessionCost("")
	c.add([]engine.Event{second})
	windowCost := c.total.CostUSD
	if c.total.Input != 2_000_000 || windowCost <= 0 {
		t.Fatalf("window total = %+v", c.total)
	}

	// The whole read brings the first turn and repeats the page it overlaps.
	c.add([]engine.Event{first, second, samePage})
	if c.total.Input != 3_000_000 {
		t.Fatalf("whole total = %+v, want each call once", c.total)
	}
	if c.total.CostUSD <= windowCost {
		t.Fatalf("whole cost %.6f did not grow past the window's %.6f", c.total.CostUSD, windowCost)
	}
	if got := c.turns["id:t1"].Input; got != 1_000_000 {
		t.Fatalf("turn t1 input = %d", got)
	}

	// Reading the same page again changes nothing.
	c.add([]engine.Event{second, samePage})
	if c.total.Input != 3_000_000 {
		t.Fatalf("repeated page changed the total: %+v", c.total)
	}

	// A turn that made no priced call still counts as a turn.
	c.add([]engine.Event{{Type: engine.TypeUser, TurnID: "t3", Time: now, Text: "没有调用"}})
	if c.total.Input != 3_000_000 || len(c.seenTurns) != 3 {
		t.Fatalf("unpriced turn: total %+v, turns %d", c.total, len(c.seenTurns))
	}
}

// The header and each turn's hover price come from the ledger, not from the
// events the window happens to hold.
func TestSessionCostPricesAWholeTurnOnTheWindow(t *testing.T) {
	now := time.Now()
	s := model.Session{Key: "k", Model: "deepseek-v4-flash"}
	window := []engine.Event{
		{Type: engine.TypeUser, TurnID: "t2", Time: now, Text: "继续"},
		usageEvent("t2", "u2", "deepseek-v4-flash", 1_000_000, now),
	}
	d := present.Detail(s, window)
	if d.Cost.Input != 1_000_000 {
		t.Fatalf("window detail = %+v", d.Cost)
	}

	c := newSessionCost(s.Model)
	c.add(append([]engine.Event{usageEvent("t1", "u1", "deepseek-v4-flash", 3_000_000, now.Add(-time.Hour))}, window...))
	app := &App{costs: map[string]model.CostSummary{}}
	app.applySessionCost("k", d, c, true)

	if d.Cost.Input != 4_000_000 {
		t.Fatalf("header input = %d, want the whole session", d.Cost.Input)
	}
	if len(d.Turns) != 1 || d.Turns[0].Key != "id:t2" || d.Turns[0].Cost.Input != 1_000_000 {
		t.Fatalf("turn = %+v, want its own price keyed by turn", d.Turns[0])
	}
	if d.TotalTurns != 2 {
		t.Fatalf("total turns = %d, want both turns of the session", d.TotalTurns)
	}
	if app.costs["k"].Input != 4_000_000 {
		t.Fatalf("sidebar cost = %+v", app.costs["k"])
	}
}

// Until the whole transcript is read, the header's total covers only the
// pages loaded so far. It says so, and the sidebar keeps no price that would
// change on its own.
func TestSessionCostMarksAPriceThatIsStillGrowing(t *testing.T) {
	now := time.Now()
	s := model.Session{Key: "k", Model: "deepseek-v4-flash"}
	window := []engine.Event{usageEvent("t2", "u2", "deepseek-v4-flash", 1_000_000, now)}
	d := present.Detail(s, window)
	c := newSessionCost(s.Model)
	c.add(window)
	app := &App{costs: map[string]model.CostSummary{"k": d.Cost}}

	app.applySessionCost("k", d, c, false)
	if !d.CostPartial || d.Cost.CostUSD <= 0 {
		t.Fatalf("partial detail = %+v, want the loaded price marked partial", d)
	}
	if _, ok := app.costs["k"]; ok {
		t.Fatalf("sidebar kept a partial price: %+v", app.costs["k"])
	}

	app.applySessionCost("k", d, c, true)
	if d.CostPartial {
		t.Fatalf("detail still partial after the whole read: %+v", d)
	}
	if got := app.costs["k"]; got.Input != 1_000_000 {
		t.Fatalf("sidebar cost = %+v, want the whole total", got)
	}
}
