//go:build darwin || linux

package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/store"
)

// The report prints one line per period and model with the priced cost, then a
// total line naming any model no rate row knows.
func TestPrintUsageReport(t *testing.T) {
	rows := []store.UsageRow{
		{Period: "2026-11-06", Model: "deepseek-flash", Calls: 10, Input: 2_000_000, Output: 100_000, CacheRead: 4_000_000},
		{Period: "2026-11-06", Model: "mystery", Calls: 1, Input: 100},
		{Period: "2026-11-07", Model: "deepseek-flash", Calls: 5, Input: 1_000_000, Output: 50_000},
	}
	var out strings.Builder
	if err := printUsageReport(rows, &options{}, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	// deepseek-flash $0.56/$1.12, cache read $0.0112: day 1 = 2*.56 + .1*1.12
	// + 4*.0112 = 1.2768; day 2 = .56 + .05*1.12 = .616.
	for _, want := range []string{
		"PERIOD", "MODEL", "CALLS",
		"deepseek-flash",
		"$1.277",
		"$0.616",
		"mystery",
		"-- total ~$1.893; unpriced: mystery",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("report misses %q:\n%s", want, text)
		}
	}
}

func TestParseUsageBounds(t *testing.T) {
	bounds, err := parseUsageBounds("2026-11-01", "2026-11-07")
	if err != nil {
		t.Fatal(err)
	}
	if bounds[0].Day() != 1 || bounds[1].Day() != 8 {
		t.Fatalf("bounds = %v, want Nov 1 to Nov 8 (exclusive)", bounds)
	}
	if _, err := parseUsageBounds("2026-11-07", "2026-11-01"); err == nil {
		t.Fatal("from after to should fail")
	}
	if _, err := parseUsageBounds("nope", ""); err == nil {
		t.Fatal("bad date should fail")
	}
	bounds, err = parseUsageBounds("", "")
	if err != nil || !bounds[0].IsZero() || !bounds[1].IsZero() {
		t.Fatalf("empty bounds = %v, %v", bounds, err)
	}
}

// A cost command over a store with no usage says so instead of printing a table.
func TestCostCommandEmpty(t *testing.T) {
	h := newHarness(t)
	// Session discovery walks $HOME; point it at the empty temp dir so nothing
	// is collected and the store stays empty.
	t.Setenv("HOME", filepath.Dir(h.state))

	stdout, code := h.main("cost", "--state-dir", h.state)
	if code != 0 {
		t.Fatalf("cost: exit %d: %s", code, stdout)
	}
	if !strings.Contains(stdout, "no usage recorded") {
		t.Fatalf("empty store should say so:\n%s", stdout)
	}

	_, code = h.main("cost", "--state-dir", h.state, "--week", "--month")
	if code == 0 {
		t.Fatal("passing both --week and --month should fail")
	}
}
