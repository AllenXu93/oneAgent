//go:build darwin || linux

package gateway

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/pkg/pricing"
	"github.com/AllenXu93/oneAgent/store"
)

type costStore struct {
	*memstore.Store
	opts store.UsageOptions
	rows []store.UsageRow
}

func (s *costStore) Usage(_ context.Context, opts store.UsageOptions) ([]store.UsageRow, error) {
	s.opts = opts
	return s.rows, nil
}

func TestSessionCostPricesOneSessionsUsage(t *testing.T) {
	now := time.Now().UTC()
	rows := []store.UsageRow{
		{Time: now, Machine: "gpu-1", Engine: "claude", Model: "claude-opus-4.5",
			Calls: 2, Input: 1_000_000, Output: 500_000, CacheRead: 2_000_000, CacheWrite: 250_000},
		{Time: now, Machine: "gpu-1", Engine: "claude", Model: "mystery-model", Calls: 1, Input: 10},
	}
	db := &costStore{Store: memstore.New(), rows: rows}
	ref := store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "managed"}
	if err := db.WriteBatch(context.Background(), store.Session{Ref: ref, CWD: "/repo"}, nil); err != nil {
		t.Fatal(err)
	}
	f := newFixtureWithStore(t, db, "gpu-1")

	rec := f.request(t, http.MethodGet, "/v1/sessions/gpu-1:claude:managed/cost", readToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", rec.Code, rec.Body)
	}
	var body sessionCost
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if db.opts.Session != "managed" || db.opts.Machine != "gpu-1" || db.opts.Engine != "claude" {
		t.Fatalf("usage options = %+v, want one session on gpu-1", db.opts)
	}
	if body.Calls != 3 {
		t.Fatalf("calls = %d, want 3", body.Calls)
	}
	if body.Input != 1_000_010 || body.Output != 500_000 ||
		body.CacheRead != 2_000_000 || body.CacheWrite != 250_000 {
		t.Fatalf("token totals = %+v", body)
	}
	rates, ok := pricing.RatesAt("claude-opus-4.5", now)
	if !ok {
		t.Fatal("claude-opus-4.5 has no price")
	}
	want := rates.Cost(engine.TokenUsage{
		Model: "claude-opus-4.5", Input: 1_000_000, Output: 500_000,
		CacheRead: 2_000_000, CacheWrite: 250_000,
	})
	if math.Abs(body.CostUSD-want) > 1e-9 {
		t.Fatalf("cost = %v, want %v", body.CostUSD, want)
	}
	// Cache hit is cache reads over every prompt token, including cache writes.
	if wantHit := 2_000_000.0 / 3_250_010; math.Abs(body.CacheHit-wantHit) > 1e-9 {
		t.Fatalf("cache hit = %v, want %v", body.CacheHit, wantHit)
	}
	if len(body.Unpriced) != 1 || body.Unpriced[0] != "mystery-model" {
		t.Fatalf("unpriced = %v, want [mystery-model]", body.Unpriced)
	}
	if len(body.Models) != 2 {
		t.Fatalf("models = %+v, want two rows", body.Models)
	}
	for _, model := range body.Models {
		if model.Model == "claude-opus-4.5" && (!model.Priced || math.Abs(model.CostUSD-want) > 1e-9) {
			t.Fatalf("opus model = %+v, want cost %v", model, want)
		}
		if model.Model == "mystery-model" && model.Priced {
			t.Fatalf("unpriced model reported as priced: %+v", model)
		}
	}
}

func TestSessionCostNeedsAStoreThatAggregatesUsage(t *testing.T) {
	f := newFixture(t, "gpu-1")
	rec := f.request(t, http.MethodGet, "/v1/sessions/gpu-1:claude:managed/cost", readToken, "")
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("got %d, want 501: %s", rec.Code, rec.Body)
	}
}
