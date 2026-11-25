package view

import (
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
)

// The header names every rate the estimate is built from, cache rates
// included; a session's cache tokens are most of what it spends.
func TestRateLabelListsCacheRates(t *testing.T) {
	got := rateLabel("claude-sonnet-4.5")
	want := "输入 $3/M · 输出 $15/M · 缓存读 $0.3/M · 缓存写 $3.75/M"
	if got != want {
		t.Fatalf("rate label = %q, want %q", got, want)
	}
	if rate := rateLabel("not-a-model"); rate != "" {
		t.Fatalf("unknown model got rate label %q", rate)
	}
}

// The token line carries the cache hit rate: cache reads over the whole
// prompt, so cache writes count too.
func TestTokenLineShowsCacheHitRate(t *testing.T) {
	cases := []struct {
		name  string
		cost  model.CostSummary
		want  string
		found bool
	}{
		{"uncached input counts", model.CostSummary{Input: 25, Output: 10, CacheRead: 75},
			"in 25 · out 10 · cache 75 · 命中 75.0%", true},
		{"writes count", model.CostSummary{CacheRead: 90, CacheWrite: 10},
			"in 0 · out 0 · cache 100 · 命中 90.0%", true},
		{"no prompt tokens", model.CostSummary{Output: 10}, "", false},
	}
	for _, tc := range cases {
		got := tokenLine(tc.cost)
		if tc.found && got != tc.want {
			t.Fatalf("%s: token line = %q, want %q", tc.name, got, tc.want)
		}
		if !tc.found && strings.Contains(got, "命中") {
			t.Fatalf("%s: token line = %q, want no hit rate", tc.name, got)
		}
	}
}
