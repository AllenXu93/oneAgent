//go:build darwin || linux

package gateway

import (
	"cmp"
	"errors"
	"net/http"
	"slices"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/pricing"
	"github.com/AllenXu93/oneAgent/store"
)

// pricedUsage is a usage row with the money its tokens cost. A client without
// the price table (the phone) can add these up; the desktop keeps pricing its
// own cached rows for the filters and aliases only it knows.
type pricedUsage struct {
	store.UsageRow
	CostUSD float64 `json:"cost_usd"`
	Priced  bool    `json:"priced"`
}

func priceUsage(row store.UsageRow) (float64, bool) {
	rates, ok := pricing.RatesAt(row.Model, row.Time)
	if !ok {
		return 0, false
	}
	// The store already split the hour by prompt size. The aggregate cannot be
	// re-thresholded: many short calls in one hour would otherwise look like a
	// single long-context request.
	if row.LongContext {
		if long, has := pricing.LongContextRates(row.Model, row.Time); has {
			rates = long
		}
	}
	return rates.Cost(engine.TokenUsage{
		Model:      row.Model,
		Input:      row.Input,
		Output:     row.Output,
		CacheRead:  row.CacheRead,
		CacheWrite: row.CacheWrite,
	}), true
}

type costModel struct {
	Model      string  `json:"model"`
	Calls      int64   `json:"calls"`
	Input      int64   `json:"input"`
	Output     int64   `json:"output"`
	CacheRead  int64   `json:"cache_read"`
	CacheWrite int64   `json:"cache_write"`
	CostUSD    float64 `json:"cost_usd"`
	Priced     bool    `json:"priced"`
}

type sessionCost struct {
	CostUSD    float64     `json:"cost_usd"`
	Calls      int64       `json:"calls"`
	Input      int64       `json:"input"`
	Output     int64       `json:"output"`
	CacheRead  int64       `json:"cache_read"`
	CacheWrite int64       `json:"cache_write"`
	CacheHit   float64     `json:"cache_hit"`
	Unpriced   []string    `json:"unpriced,omitempty"`
	Models     []costModel `json:"models"`
}

// sumCost prices rows and rolls them up per reported model.
func sumCost(rows []store.UsageRow) sessionCost {
	var out sessionCost
	models := map[string]*costModel{}
	unpriced := map[string]bool{}
	for _, row := range rows {
		usd, priced := priceUsage(row)
		out.Calls += row.Calls
		out.Input += row.Input
		out.Output += row.Output
		out.CacheRead += row.CacheRead
		out.CacheWrite += row.CacheWrite
		if priced {
			out.CostUSD += usd
		} else {
			unpriced[row.Model] = true
		}
		m := models[row.Model]
		if m == nil {
			m = &costModel{Model: row.Model, Priced: true}
			models[row.Model] = m
		}
		m.Calls += row.Calls
		m.Input += row.Input
		m.Output += row.Output
		m.CacheRead += row.CacheRead
		m.CacheWrite += row.CacheWrite
		if priced {
			m.CostUSD += usd
		} else {
			m.Priced = false
		}
	}
	if prompt := out.Input + out.CacheRead + out.CacheWrite; prompt > 0 {
		out.CacheHit = float64(out.CacheRead) / float64(prompt)
	}
	out.Models = make([]costModel, 0, len(models))
	for _, m := range models {
		out.Models = append(out.Models, *m)
	}
	slices.SortFunc(out.Models, func(a, b costModel) int {
		if c := cmp.Compare(b.CostUSD, a.CostUSD); c != 0 {
			return c
		}
		return cmp.Compare(a.Model, b.Model)
	})
	for name := range unpriced {
		out.Unpriced = append(out.Unpriced, name)
	}
	slices.Sort(out.Unpriced)
	return out
}

// sessionCost prices the usage of one collected session. The rows carry calls,
// not transcript entries, so a resumed or forked copy of the same API call is
// counted once.
func (g *Gateway) sessionCost(w http.ResponseWriter, r *http.Request) error {
	querier, ok := g.store.(store.UsageQuerier)
	if !ok {
		return statusError{http.StatusNotImplemented, errors.New("this gateway cannot report usage")}
	}
	ref, err := g.parseRef(r)
	if err != nil {
		return err
	}
	if _, err = fleet.Get(r.Context(), g.store, ref); err != nil {
		return notFound(err)
	}
	rows, err := querier.Usage(r.Context(), store.UsageOptions{
		Session: ref.NativeID, Machine: ref.Machine, Engine: ref.Engine,
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, sumCost(rows))
	return nil
}
