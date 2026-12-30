package engine

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// The text claude 2.1.318 printed for `claude -p /usage --output-format json`.
const claudeUsageText = "You are currently using your subscription to power your Claude Code usage\n\nCurrent session: 35% used · resets Nov 5, 11:39am (Asia/Singapore)\nCurrent week (all models): 41% used · resets Nov 5, 9:59am (Asia/Singapore)\n\nWhat's contributing to your usage?\nApproximate · sessions on this machine only · shares overlap\n\nLast 24h · 440 requests · 17 sessions\n  80%  Start fresh when you switch tasks · run /clear\n  45%  Give simple subagents a cheaper model\n  Top subagents: general-purpose 2%\n\nLast 7d · 1150 requests · 22 sessions\n  80%  Start fresh when you switch tasks · run /clear"

func TestParseClaudeUsage(t *testing.T) {
	now := time.Date(2026, 11, 5, 1, 0, 0, 0, time.UTC)
	usage := parseClaudeUsage(claudeUsageText, now)
	if usage.Plan != "subscription" || usage.Raw != claudeUsageText || len(usage.Windows) != 2 {
		t.Fatalf("usage = %+v", usage)
	}
	session, week := usage.Windows[0], usage.Windows[1]
	if session.Name != "Current session" || session.UsedPercent != 35 || week.Name != "Current week (all models)" || week.UsedPercent != 41 {
		t.Fatalf("windows = %+v", usage.Windows)
	}
	// 11:39 in Singapore (UTC+8) is 03:39 UTC.
	if want := time.Date(2026, 11, 5, 3, 39, 0, 0, time.UTC); !session.ResetsAt.Equal(want) || session.Resets != "" {
		t.Fatalf("reset = %v / %q, want %v", session.ResetsAt, session.Resets, want)
	}
}

func TestParseClaudeReset(t *testing.T) {
	now := time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC)
	cases := []struct {
		text string
		want time.Time
		ok   bool
	}{
		{"Jan 1, 3am (UTC)", time.Date(2027, 1, 1, 3, 0, 0, 0, time.UTC), true}, // next year
		{"Dec 31, 11:30pm (UTC)", time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC), true},
		{"11pm (UTC)", time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC), true},
		{"4pm (UTC)", time.Date(2027, 1, 1, 16, 0, 0, 0, time.UTC), true}, // already past today
		{"Jan 1, 3am (Not/AZone)", time.Time{}, false},
		{"whenever", time.Time{}, false},
	}
	for _, c := range cases {
		got, ok := parseClaudeReset(c.text, now)
		if ok != c.ok || !got.Equal(c.want) {
			t.Errorf("%q = %v, %v; want %v, %v", c.text, got, ok, c.want, c.ok)
		}
	}
	// A reset that cannot be read keeps the CLI's words.
	usage := parseClaudeUsage("Current session: 5% used · resets someday", now)
	if len(usage.Windows) != 1 || usage.Windows[0].Resets != "someday" || !usage.Windows[0].ResetsAt.IsZero() {
		t.Fatalf("usage = %+v", usage)
	}
	if usage = parseClaudeUsage("You are currently using API billing to power x", now); usage.Plan != "API billing" || len(usage.Windows) != 0 || usage.Windows == nil {
		t.Fatalf("no windows = %+v", usage)
	}
}

func TestUsageFromFakeCLIs(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	claude, _ := Lookup("claude")
	h := newHarness(t, claude, "ok")
	got, err := claude.(UsageReporter).Usage(context.Background(), bin, append(h.env, "FAKE_CLI=claude"))
	if err != nil || got.Plan != "max" || len(got.Windows) != 1 || got.Windows[0].UsedPercent != 35 {
		t.Fatalf("claude = %+v, %v", got, err)
	}
	if !strings.Contains(h.logged(), `"skip_behaviors":true`) || strings.Contains(h.logged(), "/usage") {
		t.Fatalf("argv:\n%s", h.logged())
	}

	codex, _ := Lookup("codex")
	got, err = codex.(UsageReporter).Usage(context.Background(), bin, append(h.env, "FAKE_CLI=codex"))
	if err != nil || got.Plan != "plus" || len(got.Windows) != 2 {
		t.Fatalf("codex = %+v, %v", got, err)
	}
	primary, secondary := got.Windows[0], got.Windows[1]
	if primary.Name != "Five Hour Limit" || primary.UsedPercent != 42 || primary.ResetsAt.Unix() != 1793850000 || secondary.Name != "secondary" || !secondary.ResetsAt.IsZero() {
		t.Fatalf("windows = %+v", got.Windows)
	}

	// A CLI that fails reports it, and the others are unaffected.
	if _, err = claude.(UsageReporter).Usage(context.Background(), "", nil); err == nil {
		t.Fatal("no binary, no usage")
	}
	for _, id := range []string{"pi", "grok"} {
		d, _ := Lookup(id)
		if _, ok := d.(UsageReporter); ok {
			t.Errorf("%s claims to report usage", id)
		}
	}
}

func TestAgyUsageFromCLI(t *testing.T) {
	h := newHarness(t, agyDriver{}, "ok")
	req := h.request(false)
	usage, err := agyDriver{}.Usage(context.Background(), req.Bin, req.Env)
	if err != nil || len(usage.Windows) != 3 {
		t.Fatalf("agy quota = %+v, %v", usage, err)
	}
	week, fiveHour, disabled := usage.Windows[0], usage.Windows[1], usage.Windows[2]
	if week.Name != "Gemini Models · Weekly Limit" || week.UsedPercent != 43 ||
		week.ResetsAt.Format(time.RFC3339) != "2026-12-01T02:08:45Z" || fiveHour.UsedPercent != 0 ||
		!disabled.Disabled || disabled.Name != "Claude and GPT models · Five Hour Limit" || !disabled.ResetsAt.IsZero() {
		t.Fatalf("windows = %+v", usage.Windows)
	}
	if !strings.Contains(h.logged(), `"usage" "--output-format" "json"`) || strings.Contains(h.logged(), "/usage") {
		t.Fatalf("quota command = %q", h.logged())
	}
}

// ONEAGENT_REAL_CLAUDE is the claude binary. /usage calls no model and costs nothing.
func TestRealClaudeUsage(t *testing.T) {
	bin := os.Getenv("ONEAGENT_REAL_CLAUDE")
	if bin == "" {
		t.Skip("ONEAGENT_REAL_CLAUDE not set")
	}
	claude, _ := Lookup("claude")
	got, err := claude.(UsageReporter).Usage(context.Background(), bin, AgentEnv())
	if err != nil || got.Plan == "" || len(got.Windows) == 0 || got.Raw == "" {
		t.Fatalf("usage = %+v, %v", got, err)
	}
	for _, w := range got.Windows {
		if w.ResetsAt.IsZero() || !w.ResetsAt.After(time.Now()) {
			t.Fatalf("window %+v: reset time not read or not ahead", w)
		}
		t.Logf("%s: %.0f%% resets %s", w.Name, w.UsedPercent, w.ResetsAt.Local().Format(time.DateTime))
	}
}

// ONEAGENT_REAL_CODEX is the codex binary. Without a login the server answers with an
// error, which must come back as one rather than hang.
func TestRealCodexUsageWithoutLogin(t *testing.T) {
	bin := os.Getenv("ONEAGENT_REAL_CODEX")
	if bin == "" {
		t.Skip("ONEAGENT_REAL_CODEX not set")
	}
	codex, _ := Lookup("codex")
	env := append(AgentEnv(), "CODEX_HOME="+t.TempDir())
	_, err := codex.(UsageReporter).Usage(context.Background(), bin, env)
	if err == nil {
		t.Fatal("usage without a login succeeded")
	}
	t.Logf("error: %v", err)
}

// A throwaway session in a temporary directory, on the cheapest model: two short turns,
// then the compaction. ONEAGENT_REAL_CLAUDE is the claude binary.
func TestRealClaudeCompact(t *testing.T) {
	bin := os.Getenv("ONEAGENT_REAL_CLAUDE")
	if bin == "" {
		t.Skip("ONEAGENT_REAL_CLAUDE not set")
	}
	claude, _ := Lookup("claude")
	dir := t.TempDir()
	turn := func(prompt, resume string) Result {
		req := Request{Bin: bin, CWD: dir, Env: AgentEnv(), Model: "haiku", Effort: "low", Prompt: prompt, Resume: resume, Dir: t.TempDir()}
		o := &outcome{}
		started, err := claude.Start(context.Background(), req, o.sink(nil))
		if err != nil {
			t.Fatal(err)
		}
		return waitResult(t, started)
	}
	first := turn("Reply with exactly the word ONE. Do not use any tools.", "")
	if first.Err != nil || first.NativeID == "" {
		t.Fatalf("first = %+v", first)
	}
	if second := turn("Reply with exactly the word TWO. Do not use any tools.", first.NativeID); second.Err != nil {
		t.Fatalf("second = %+v", second)
	}
	req := Request{Bin: bin, CWD: dir, Env: AgentEnv(), Model: "haiku", Resume: first.NativeID, Dir: t.TempDir()}
	o := &outcome{}
	started, err := claude.(Compactor).Compact(context.Background(), req, o.sink(nil))
	if err != nil {
		t.Fatal(err)
	}
	result := waitResult(t, started)
	if result.Err != nil || result.NativeID != first.NativeID {
		t.Fatalf("compact = %+v", result)
	}
	var status string
	for _, e := range o.events {
		if e.Type == TypeNotice && strings.HasPrefix(e.Text, "compacted") {
			status = e.Text
		}
	}
	if status == "" {
		t.Fatalf("no compaction status: %+v", o.events)
	}
	t.Log(status)
}

func TestQuotaProtocolFallbacks(t *testing.T) {
	h := newHarness(t, claudeDriver{}, "legacy")
	req := h.request(false)
	u, err := claudeDriver{}.Usage(context.Background(), req.Bin, req.Env)
	if err != nil || u.Plan != "subscription" || !strings.Contains(h.logged(), "/usage") {
		t.Fatalf("legacy Claude: %+v, %v", u, err)
	}
	h = newHarness(t, agyDriver{}, "legacy")
	req = h.request(false)
	if _, err = (agyDriver{}).Usage(context.Background(), req.Bin, req.Env); err == nil || h.logged() != "" {
		t.Fatalf("legacy Antigravity must not receive prompts: %v %s", err, h.logged())
	}
}

func TestStructuredQuotaWindows(t *testing.T) {
	u, err := parseClaudeQuota([]byte(`{"subscription_type":"pro","rate_limits":{"five_hour":{"utilization":0},"seven_day":{"utilization":null},"model_scoped":[{"display_name":"Opus","utilization":56.5,"resets_at":"2026-12-31T10:00:00+08:00"}]}}`))
	if err != nil || len(u.Windows) != 2 || u.Windows[0].UsedPercent != 0 || u.Windows[1].UsedPercent != 56.5 || u.Windows[1].ResetsAt.Hour() != 2 {
		t.Fatalf("Claude windows: %+v %v", u, err)
	}
	u, err = parseClaudeQuota([]byte(`{"rate_limits_available":false,"rate_limits":null}`))
	if err != nil || len(u.Windows) != 0 {
		t.Fatalf("non-subscription: %+v %v", u, err)
	}
	if _, err = parseClaudeQuota([]byte(`{"rate_limits_available":true,"rate_limits":null}`)); err == nil {
		t.Fatal("missing subscription response should not replace cached data")
	}
	u, err = parseAgyQuota([]byte(`{"status":"SUCCESS","command":{"name":"usage"},"response":"Gemini Models\tWeekly Limit Remaining\t80%\t"}`))
	if err != nil || len(u.Windows) != 1 || u.Windows[0].UsedPercent != 20 {
		t.Fatalf("Antigravity text: %+v %v", u, err)
	}
}
