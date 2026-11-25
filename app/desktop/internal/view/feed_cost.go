package view

import (
	"context"
	"fmt"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/cost"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/engine"
)

// sessionCost is a session's usage over the whole transcript, kept apart from
// the rows on screen. The transcript is paged, so pricing only what is loaded
// would make the session's total grow a page at a time; this ledger counts
// each call once however many pages or full reads bring it.
type sessionCost struct {
	model     string
	entries   []engine.Event
	seen      map[string]bool
	seenTurns map[string]bool
	total     model.CostSummary
	turns     map[string]model.CostSummary
}

func newSessionCost(fallbackModel string) *sessionCost {
	return &sessionCost{model: fallbackModel, seen: map[string]bool{}, seenTurns: map[string]bool{},
		turns: map[string]model.CostSummary{}}
}

// add takes the events a page or the whole transcript brought. Usage events
// already counted are skipped — pages, the live stream and the full read
// overlap — while every turn seen is counted, priced or not.
func (c *sessionCost) add(events []engine.Event) {
	added := false
	for _, e := range events {
		key := present.TurnKey(e)
		if !c.seenTurns[key] {
			c.seenTurns[key] = true
		}
		if e.Usage == nil {
			continue
		}
		usage := usageEventKey(e)
		if c.seen[usage] {
			continue
		}
		c.seen[usage] = true
		c.entries = append(c.entries, e)
		added = true
	}
	if added {
		c.recount()
	}
}

func (c *sessionCost) recount() {
	c.total = cost.Sum(c.entries, c.model)
	byTurn := map[string][]engine.Event{}
	for _, e := range c.entries {
		key := present.TurnKey(e)
		byTurn[key] = append(byTurn[key], e)
	}
	c.turns = make(map[string]model.CostSummary, len(byTurn))
	for key, events := range byTurn {
		c.turns[key] = cost.Sum(events, c.model)
	}
}

// usageEventKey names one API call. A stored usage id is the call's own name;
// an older transcript without one is identified by the event it carries.
func usageEventKey(e engine.Event) string {
	if e.UsageID != "" {
		return "id:" + e.UsageID
	}
	u := e.Usage
	return fmt.Sprintf("ev:%s|%d|%d|%s|%d|%d|%d|%d", e.TurnID, e.Turn, e.Time.UnixNano(),
		u.Model, u.Input, u.Output, u.CacheRead, u.CacheWrite)
}

// applySessionCost puts the ledger's price on the detail the window shows, so
// reading older pages above does not change what the header reads. complete
// says the ledger holds the whole transcript; until then the total covers only
// the pages loaded so far, and the header says so instead of showing a price
// that will grow once the background read lands.
func (a *App) applySessionCost(key string, d *model.Detail, c *sessionCost, complete bool) {
	if d == nil || c == nil {
		return
	}
	d.Cost, d.CostPartial = c.total, !complete
	// The header counts the session's turns, not the rows a page brought.
	d.TotalTurns = len(c.seenTurns)
	for _, turn := range d.Turns {
		if price, ok := c.turns[turn.Key]; ok {
			turn.Cost = price
		}
	}
	// A sidebar row shows one price; a partial one would look like the
	// session's and then change by itself.
	if complete {
		a.costs[key] = d.Cost
	} else {
		delete(a.costs, key)
	}
}

// loadSessionCost reads the whole transcript once, so the header prices the
// session rather than the pages loaded so far. A transcript already short
// enough to fit in the window needs no read of its own.
func (a *App) loadSessionCost(feed *conversationFeed, key string, retry bool) {
	if feed.costFull || feed.costLoading || (feed.costFailed && !retry) || a.win == nil {
		return
	}
	feed.costLoading = true
	base := feed.ctx
	if base == nil {
		base = context.Background()
	}
	win := a.win
	go func() {
		// Leaving the session stops the read with the feed.
		ctx, cancel := context.WithTimeout(base, 30*time.Second)
		defer cancel()
		events, err := a.src.Events(ctx, key)
		win.Update(func() {
			if a.conversationFeed != feed {
				return
			}
			feed.costLoading = false
			if err != nil {
				// The window still shows what it has loaded; the next page the
				// reader asks for tries the whole read again.
				feed.costFailed = true
				return
			}
			feed.costFailed, feed.costFull = false, true
			feed.cost.add(events)
			a.applySessionCost(key, a.details[key], feed.cost, true)
			win.Invalidate()
		})
	}()
}
