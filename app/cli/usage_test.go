//go:build darwin || linux

package cli

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

// The report folds hours into one line per period and model, prices each hour
// with its own rate, and names any model no rate row knows.
func TestPrintUsageReport(t *testing.T) {
	// Noon UTC is outside DeepSeek's 01:00-04:00 and 06:00-10:00 peak windows,
	// whatever the machine's zone, so every row takes the off-peak rate.
	at := func(day, hour int) time.Time { return time.Date(2026, 11, day, hour, 0, 0, 0, time.UTC) }
	rows := []store.UsageRow{
		{Time: at(6, 12), Model: "deepseek-flash", Calls: 6, Input: 1_000_000, Output: 50_000, CacheRead: 2_000_000},
		{Time: at(6, 13), Model: "deepseek-flash", Calls: 4, Input: 1_000_000, Output: 50_000, CacheRead: 2_000_000},
		{Time: at(6, 12), Model: "mystery", Calls: 1, Input: 100},
		{Time: at(7, 12), Model: "deepseek-flash", Calls: 5, Input: 1_000_000, Output: 50_000},
	}
	var out strings.Builder
	if err := printUsageReport(rows, store.UsageDay, &options{}, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	day := periodLabel(at(6, 12), store.UsageDay)
	next := periodLabel(at(7, 12), store.UsageDay)
	// deepseek-flash off-peak $0.15/$0.60, cache read $0.003: day 1 = 2*.15
	// + .1*.6 + 4*.003 = .372; day 2 = .15 + .05*.6 = .18.
	for _, want := range []string{
		"PERIOD", "MODEL", "CALLS",
		"deepseek-flash",
		"$0.372",
		"$0.18",
		"mystery",
		"-- total ~$0.552; unpriced: mystery",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("report misses %q:\n%s", want, text)
		}
	}
	lines := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, day+" ") && strings.Contains(line, "deepseek-flash") {
			lines++
		}
		if strings.HasPrefix(line, next+" ") && strings.Contains(line, "deepseek-flash") {
			lines++
		}
	}
	if lines != 2 {
		t.Errorf("each day's hours should fold into one line:\n%s", text)
	}
}

// A row the store marked long-context is priced at the tier rate: 2x input and
// cached tokens, 1.5x output. A model with no long-context tier, like Claude,
// stays on its base rate even in such a row.
func TestPrintUsageReportLongContext(t *testing.T) {
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	rows := []store.UsageRow{
		{Time: at, Model: "gpt-5.5", Calls: 1, Input: 300_000, Output: 1_000_000},
		{Time: at, Model: "gpt-5.5", Calls: 1, Input: 300_000, Output: 1_000_000, LongContext: true},
		{Time: at, Model: "claude-opus-5", Calls: 1, Input: 900_000, LongContext: true},
	}
	var out strings.Builder
	if err := printUsageReport(rows, store.UsageDay, &options{}, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	// gpt-5.5 base: .3*5 + 1*30 = 31.5; tier: .3*10 + 1*45 = 48, folded to 79.5.
	// claude-opus-5: .9*5 = 4.5, no tier.
	for _, want := range []string{"$79.5", "$4.5", "-- total ~$84"} {
		if !strings.Contains(text, want) {
			t.Errorf("report misses %q:\n%s", want, text)
		}
	}
}

// A session's report folds its hours into one line per model and prices each
// hour with its own rate, long-context rows at the tier rate.
func TestPrintSessionCostReport(t *testing.T) {
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	rows := []store.UsageRow{
		{Time: at, Model: "gpt-5.5", Calls: 2, Input: 300_000, Output: 1_000_000},
		{Time: at, Model: "gpt-5.5", Calls: 1, Input: 300_000, Output: 1_000_000, LongContext: true},
		{Time: at, Model: "mystery", Calls: 1, Input: 100},
	}
	var out strings.Builder
	if err := printSessionCostReport("codex:x", rows, &options{}, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	// gpt-5.5 base: .3*5 + 1*30 = 31.5; tier: .3*10 + 1*45 = 48, folded to 79.5.
	for _, want := range []string{"MODEL", "CALLS", "gpt-5.5", "$79.5", "mystery",
		"-- codex:x total ~$79.5; unpriced: mystery"} {
		if !strings.Contains(text, want) {
			t.Errorf("report misses %q:\n%s", want, text)
		}
	}
	var buf strings.Builder
	if err := printSessionCostReport("codex:x", rows, &options{json: true}, &buf); err != nil {
		t.Fatal(err)
	}
	var got sessionUsageReport
	if err := json.Unmarshal([]byte(buf.String()), &got); err != nil {
		t.Fatalf("json %q: %v", buf.String(), err)
	}
	if got.Session != "codex:x" || len(got.Models) != 2 || math.Abs(got.CostUSD-79.5) > 1e-9 ||
		len(got.Unpriced) != 1 || got.Unpriced[0] != "mystery" {
		t.Fatalf("json = %+v", got)
	}
	empty := strings.Builder{}
	if err := printSessionCostReport("claude:none", nil, &options{}, &empty); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(empty.String(), "-- no usage recorded for claude:none") {
		t.Fatalf("empty report = %q", empty.String())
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

	if out, code := h.main("cost", "--state-dir", h.state, "--session", "claude:x", "--week"); code == 0 {
		t.Fatalf("--session with --week should fail:\n%s", out)
	}
}
