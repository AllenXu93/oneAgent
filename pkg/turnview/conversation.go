package turnview

import (
	"encoding/json"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// StepGroup describes consecutive execution blocks. [From, To) indexes the
// original turn, so opening one group never expands another group's output.
type StepGroup struct {
	From       int            `json:"from"`
	To         int            `json:"to"`
	Tools      int            `json:"tools"`
	Thinking   int            `json:"thinking"`
	Kinds      map[string]int `json:"kinds,omitempty"`
	Pending    int            `json:"pending,omitempty"`
	Failed     int            `json:"failed,omitempty"`
	DurationMS int64          `json:"duration_ms,omitempty"`
}

func Group(blocks []*Block, start int) (*StepGroup, time.Time) {
	g := &StepGroup{From: start, To: start, Kinds: map[string]int{}}
	var first, last time.Time
	for _, b := range blocks[start:] {
		if b.Kind != BlockThinking && b.Kind != BlockTool {
			break
		}
		g.To++
		begin := b.Started
		if begin.IsZero() {
			begin = b.Time
		}
		if first.IsZero() || !begin.IsZero() && begin.Before(first) {
			first = begin
		}
		if b.Time.After(last) {
			last = b.Time
		}
		if b.Kind == BlockThinking {
			g.Thinking++
			continue
		}
		g.Tools++
		if t := b.Tool; t != nil {
			kind := t.Kind
			if kind == "" {
				kind = "other"
			}
			g.Kinds[kind]++
			switch t.Status {
			case "failed":
				g.Failed++
			case "pending":
				g.Pending++
			}
		}
	}
	if !first.IsZero() && last.After(first) {
		g.DurationMS = last.Sub(first).Milliseconds()
	}
	return g, first
}

// ConversationPage packs whole turns newest first and returns them in
// transcript order. The budget can reduce the page to one oversized turn,
// never to a preview. Legacy columns are only needed by older readers.
func ConversationPage(turns []*Turn, driver string, legacy bool) []TurnView {
	const budget = 512 << 10
	remaining := budget
	n := min(20, len(turns))
	rows := make([]TurnView, n)
	for i := n - 1; i >= 0; i-- {
		t := turns[len(turns)-n+i]
		row := view(t)
		if !legacy {
			row = TurnView{Key: t.Key, ID: t.ID, Order: t.Order, Index: t.Index, Started: t.Started, Finished: t.Finished,
				Status: row.Status, Cost: t.Cost, Scheduled: t.Scheduled, Tools: row.Tools, Thinking: row.Thinking}
		}
		for j := 0; j < len(t.Blocks); {
			b := t.Blocks[j]
			if b.Kind == BlockTool || b.Kind == BlockThinking {
				group, at := Group(t.Blocks, j)
				row.Blocks = append(row.Blocks, &Block{Kind: BlockSteps, Time: at, Steps: group})
				j = group.To
				continue
			}
			copy := *b
			if b.Kind == BlockUser {
				copy.UserDisplay = engine.DisplayPrompt(driver, b.Text, b.Parts)
			}
			row.Blocks = append(row.Blocks, &copy)
			j++
		}
		raw, _ := json.Marshal(row)
		if i < n-1 && len(raw) > remaining {
			return rows[i+1:]
		}
		rows[i] = row
		remaining -= len(raw)
		if remaining <= 0 {
			return rows[i:]
		}
	}
	return rows
}
