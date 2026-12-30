package view

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func TestQuotaBar(t *testing.T) {
	src := newFakeSource(t)
	app := New(src)
	now := time.Now()
	report := func(id, plan string, windows ...engine.UsageWindow) *settingsQuotaReport {
		return &settingsQuotaReport{quotaTip: quotaTip{engine: id, name: engineLabel(id),
			quota: source.AgentQuota{Engine: id, Supported: true, Plan: plan, Windows: windows}}, lastSuccess: now}
	}
	q := &settingsQuotas{checked: now, reports: []*settingsQuotaReport{
		report("codex", "Prolite", engine.UsageWindow{Name: "Weekly Limit", UsedPercent: 63, ResetsAt: now.Add(150*time.Hour + time.Minute)}),
		report("agy", "",
			engine.UsageWindow{Name: "Gemini Models · Five Hour Limit", UsedPercent: 4, ResetsAt: now.Add(299 * time.Minute)},
			engine.UsageWindow{Name: "Gemini Models · Weekly Limit", UsedPercent: 8, ResetsAt: now.Add(79*time.Hour + time.Minute)},
			engine.UsageWindow{Name: "Claude and GPT models · Five Hour Limit"},
			engine.UsageWindow{Name: "Claude and GPT models · Weekly Limit"}),
		report("claude", ""),
		report("grok", "", engine.UsageWindow{Name: "Current session"}, engine.UsageWindow{Name: "Disabled", UsedPercent: 95, Disabled: true}),
		{quotaTip: quotaTip{engine: "pi"}},
	}}
	app.settingsQuotas = map[string]*settingsQuotas{"": q}
	win := ui.NewTester(app.View, 1120, 760)
	if !win.HasText("周 63%") || !win.HasText("Gemini 5h 4%") {
		t.Fatal(win.Texts())
	}
	if err := win.Click("已用"); err != nil {
		t.Fatal(err)
	}
	win.Frame()
	for _, label := range []string{"本机 · 所有智能体", "Antigravity", "Gemini 周", "6天 6小时后重置", "Prolite", "使用详情与历史"} {
		if !win.HasText(label) {
			t.Fatalf("missing %q: %v", label, win.Texts())
		}
	}
	for _, label := range []string{"Claude/GPT", "0%", "无订阅额度", "暂不支持", "未启用", "Grok", "Pi"} {
		if win.HasText(label) {
			t.Fatalf("empty quota still visible %q: %v", label, win.Texts())
		}
	}
	if out := os.Getenv("ONEAGENT_RENDER_DIR"); out != "" {
		f, err := os.Create(filepath.Join(out, "oneagent-quota.png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err = png.Encode(f, win.Image()); err != nil {
			t.Fatal(err)
		}
	}
	win.SetSize(760, 520)
	for _, label := range []string{"使用量", "管理智能体与远程额度", "已用"} {
		if r, ok := win.Find(label); !ok || r.Y < 0 || r.Y+r.H > 520 || r.X+r.W > 760 {
			t.Fatalf("out of window %s: %+v", label, r)
		}
	}
	win.Key(0, ui.KeyEscape)
	if app.quotaOpen {
		t.Fatal("escape did not dismiss the quota panel")
	}
	app.showQuota("codex", "", "Codex")
	app.watching.Wait()
	if len(src.quotaCalls) != 0 || app.quota.quota.Plan != "Prolite" {
		t.Fatal("slash quota did not reuse the local reading")
	}
	if err := win.Click("已用"); err != nil {
		t.Fatal(err)
	}
	win.Frame()
	if err := win.Click("使用详情与历史"); err != nil {
		t.Fatal(err)
	}
	app.watching.Wait()
	if app.quotaOpen || app.settings == nil || app.settings.tab != settingsUsageTab {
		t.Fatalf("history link: open=%v, settings=%v, texts=%v", app.quotaOpen, app.settings != nil, win.Texts())
	}
}

func TestQuotaBarHidesEmptyReadings(t *testing.T) {
	app := New(newFakeSource(t))
	r := &settingsQuotaReport{quotaTip: quotaTip{engine: "codex", quota: source.AgentQuota{
		Supported: true, Windows: []engine.UsageWindow{{Name: "Weekly Limit"}},
	}}}
	app.settingsQuotas = map[string]*settingsQuotas{"": {checked: time.Now(), reports: []*settingsQuotaReport{r}}}
	win := ui.NewTester(app.quotaBar, 760, 520)
	if win.HasText("已用") {
		t.Fatal(win.Texts())
	}
	r.quota.Windows[0].UsedPercent = 0.2
	win.Frame()
	if !win.HasText("周 <1%") {
		t.Fatal(win.Texts())
	}
	if err := win.Click("已用"); err != nil {
		t.Fatal(err)
	}
	win.Frame()
	r.quota.Windows[0].UsedPercent = 0
	win.Frame()
	if app.quotaOpen || win.HasText("已用") || win.HasText("使用详情与历史") {
		t.Fatal(win.Texts())
	}
}

func TestQuotaSummary(t *testing.T) {
	now := time.Now()
	w := engine.UsageWindow{Name: "Weekly Limit", UsedPercent: 95, ResetsAt: now.Add(89 * time.Minute)}
	if got := quotaCountdown(w, now); got != "1小时 29分钟后重置" {
		t.Fatal(got)
	}
	if got := quotaCountdown(w, w.ResetsAt); got != "待刷新" {
		t.Fatal(got)
	}
	r := &settingsQuotaReport{quotaTip: quotaTip{quota: source.AgentQuota{Supported: true, Windows: []engine.UsageWindow{{Disabled: true}, w}}}}
	if s, peak := quotaSummary(r, now); s != "周 95% · 1小时 29分钟" || peak == nil || peak.UsedPercent != 95 {
		t.Fatalf("%s %+v", s, peak)
	}
}

func TestQuotaBarReadsOnlyActiveWindowAndSharesQueries(t *testing.T) {
	src := newFakeSource(t)
	app := New(src)
	app.quotaRefreshCtx = t.Context()
	win := ui.NewTester(func(c *ui.Context) { ui.Column(c).Fill().Children(func() { ui.Spacer(c); app.quotaBar(c) }) }, 900, 520)
	win.SetWindowActive(true)
	win.Frame()
	app.watching.Wait()
	win.Frame()
	if len(src.quotaCalls) != 1 || !win.HasText("32%") {
		t.Fatalf("startup: %v %v", src.quotaCalls, win.Texts())
	}
	win.SetWindowActive(false)
	q := app.settingsQuotas[""]
	q.checked = time.Now().Add(-time.Hour)
	win.Frame()
	app.watching.Wait()
	if len(src.quotaCalls) != 1 {
		t.Fatal("inactive window started a quota read")
	}
	win.SetWindowActive(true)
	win.Frame()
	app.watching.Wait()
	if len(src.quotaCalls) != 2 {
		t.Fatal("reactivating a stale window did not refresh")
	}
	win.Frame()
	if err := win.Click("刷新本机额度"); err != nil {
		t.Fatal(err)
	}
	app.watching.Wait()
	if len(src.quotaCalls) != 3 {
		t.Fatal("manual refresh skipped")
	}
	q.checked = time.Time{}
	app.refreshQuotaReports("", q, []source.EngineInfo{{ID: "claude", Installed: true}})
	app.showQuota("claude", "", "Claude")
	app.watching.Wait()
	if len(src.quotaCalls) != 4 || app.quota.loading || app.quota.quota.Plan != "Max plan" {
		t.Fatalf("concurrent /usage: %v %+v", src.quotaCalls, app.quota)
	}
}
