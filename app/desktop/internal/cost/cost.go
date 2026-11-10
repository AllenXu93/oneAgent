// Package cost rolls a session's usage events up into money. It prices calls
// with the static table in package pricing and counts a call once even when a
// resumed or forked transcript carries it again under the same usage_id.
package cost

import (
	"cmp"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pricing"
)

// Sum prices a transcript's usage events, falling back to fallbackModel when an
// event's usage names no model. A nonempty UsageID counts once: the same API
// call may appear in more than one transcript after a resume or fork.
func Sum(events []engine.Event, fallbackModel string) model.CostSummary {
	var sum model.CostSummary
	seen := map[string]bool{}
	byModel := map[string]*model.ModelUsage{}
	unpriced := map[string]bool{}

	for _, e := range events {
		if e.Usage == nil {
			continue
		}
		if e.UsageID != "" {
			if seen[e.UsageID] {
				continue
			}
			seen[e.UsageID] = true
		}
		u := *e.Usage
		name := strings.TrimSpace(u.Model)
		if name == "" {
			name = strings.TrimSpace(fallbackModel)
		}
		if name == "" {
			name = "unknown"
		}

		sum.Input += u.Input
		sum.Output += u.Output
		sum.CacheRead += u.CacheRead
		sum.CacheWrite += u.CacheWrite

		m := byModel[name]
		if m == nil {
			m = &model.ModelUsage{Model: name}
			byModel[name] = m
		}
		m.Input += u.Input
		m.Output += u.Output
		m.CacheRead += u.CacheRead
		m.CacheWrite += u.CacheWrite

		usd, ok := pricing.CostAt(engine.TokenUsage{
			Model:      name,
			Input:      u.Input,
			Output:     u.Output,
			CacheRead:  u.CacheRead,
			CacheWrite: u.CacheWrite,
		}, e.Time)
		if !ok {
			m.Unpriced = true
			unpriced[name] = true
			continue
		}
		m.CostUSD += usd
		sum.CostUSD += usd
	}

	for name := range unpriced {
		sum.Unpriced = append(sum.Unpriced, name)
	}
	slices.Sort(sum.Unpriced)

	sum.ByModel = make([]model.ModelUsage, 0, len(byModel))
	for _, m := range byModel {
		sum.ByModel = append(sum.ByModel, *m)
	}
	slices.SortFunc(sum.ByModel, func(a, b model.ModelUsage) int {
		if c := cmp.Compare(b.CostUSD, a.CostUSD); c != 0 {
			return c
		}
		return cmp.Compare(a.Model, b.Model)
	})
	return sum
}
