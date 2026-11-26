package turnview

import (
	"math"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

func usageEvent(at time.Time, usageID, model string, input int64) engine.Event {
	return engine.Event{
		Time:    at,
		Type:    engine.TypeUsage,
		UsageID: usageID,
		Usage:   &engine.TokenUsage{Model: model, Input: input},
	}
}

func TestSumCountsAUsageIDOnce(t *testing.T) {
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	events := []engine.Event{
		usageEvent(at, "msg-1", "claude-opus-5.5", 1_000_000),
		// A resumed transcript carries the same call again.
		usageEvent(at, "msg-1", "claude-opus-5.5", 1_000_000),
	}
	sum := Sum(events, "")
	if sum.Input != 1_000_000 {
		t.Fatalf("input = %d, want 1000000", sum.Input)
	}
	if math.Abs(sum.CostUSD-4) > 1e-9 {
		t.Fatalf("cost = %v, want 4", sum.CostUSD)
	}
}

// Cache tokens are priced at their own rates, not as input: dropping them, or
// billing them as input, would miss most of what a Claude session spends.
func TestSumPricesCacheTokensAtTheirOwnRates(t *testing.T) {
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	sum := Sum([]engine.Event{{
		Time: at,
		Type: engine.TypeUsage,
		Usage: &engine.TokenUsage{
			Model: "claude-sonnet-4.5", Input: 1_000_000, Output: 1_000_000,
			CacheRead: 1_000_000, CacheWrite: 1_000_000,
		},
	}}, "")

	// 3 input + 15 output + 0.3 cache read + 3.75 cache write, each per million.
	if math.Abs(sum.CostUSD-22.05) > 1e-9 {
		t.Fatalf("cost = %v, want 22.05", sum.CostUSD)
	}
	if sum.CacheRead != 1_000_000 || sum.CacheWrite != 1_000_000 {
		t.Fatalf("cache totals = %d/%d, want both counts kept", sum.CacheRead, sum.CacheWrite)
	}
}

func TestSumFallsBackToSessionModelAndRecordsUnpriced(t *testing.T) {
	at := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	sum := Sum([]engine.Event{
		usageEvent(at, "", "", 2_000_000),
		usageEvent(at, "", "not-a-model", 1000),
	}, "claude-opus-5.5")

	if math.Abs(sum.CostUSD-8) > 1e-9 {
		t.Fatalf("cost = %v, want 8", sum.CostUSD)
	}
	if len(sum.Unpriced) != 1 || sum.Unpriced[0] != "not-a-model" {
		t.Fatalf("unpriced = %v, want [not-a-model]", sum.Unpriced)
	}
	if len(sum.ByModel) != 2 {
		t.Fatalf("by model = %d rows, want 2", len(sum.ByModel))
	}
	if sum.ByModel[0].Model != "claude-opus-5.5" {
		t.Fatalf("first model = %q, want the priced one", sum.ByModel[0].Model)
	}
}
