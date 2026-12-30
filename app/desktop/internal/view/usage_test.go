package view

import (
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui"
)

// The page names models as the CLIs reported them, prefix and suffix
// included, as `oneagent cost` does. An unprefixed id takes its vendor from
// the price row; a prefixed one is attributed to the route it names.
func TestBuildUsageReportKeepsReportedModels(t *testing.T) {
	now := time.Now()
	rows := []model.UsageRow{
		{Time: now.Add(-time.Hour), Machine: "mac", Engine: "agy", Model: "claude-sonnet-5-5-high", Calls: 1, Input: 1_000_000},
		{Time: now.Add(-time.Hour), Machine: "mac", Engine: "codex", Model: "boss/DeepSeek/deepseek-v4-flash", Calls: 1, Input: 1_000_000},
		{Time: now.Add(-time.Hour), Machine: "linux", Engine: "pi", Model: "deepseek-v4-flash-20260817", Calls: 1, Output: 1_000_000},
	}
	report := buildUsageReport(rows, usageTestStart(now, 7), 7)

	models := map[string]bool{}
	for _, share := range report.Models {
		models[share.Name] = true
	}
	for _, want := range []string{"claude-sonnet-5-5-high", "boss/DeepSeek/deepseek-v4-flash",
		"deepseek-v4-flash-20260817"} {
		if !models[want] {
			t.Fatalf("models = %v, want the reported id %q", models, want)
		}
	}
	if len(models) != 3 {
		t.Fatalf("models = %v, want each reported spelling", models)
	}
	providers := map[string]bool{}
	for _, share := range report.Providers {
		providers[share.Name] = true
	}
	if !providers["anthropic"] || !providers["boss"] || !providers["deepseek"] || len(providers) != 3 {
		t.Fatalf("providers = %v, want the vendor row and the gateway route", providers)
	}
	engines := map[string]bool{}
	for _, share := range report.Engines {
		engines[share.Name] = true
	}
	if !engines["Antigravity"] || !engines["Codex"] || !engines["Pi"] {
		t.Fatalf("engines = %v, want the three CLI labels", engines)
	}
}

// A filter chosen from the summary selects the exact id a CLI reported; a
// different spelling is a different row, not silently folded into it.
func TestUsageFilterMatchesReportedIdentity(t *testing.T) {
	now := time.Now()
	rows := []model.UsageRow{
		{Time: now.Add(-time.Hour), Machine: "mac", Engine: "claude", Model: "claude-sonnet-5-5-high", Calls: 2},
		{Time: now.Add(-time.Hour), Machine: "mac", Engine: "codex", Model: "boss/DeepSeek/deepseek-v4-flash", Calls: 3},
		{Time: now.Add(-time.Hour), Machine: "", Engine: "pi", Model: "deepseek-v4-flash", Calls: 4},
	}
	s := &settingsState{
		usage:       rows,
		usageWindow: spanLast7,
		usageFilter: usageFilter{models: map[string]bool{"boss/DeepSeek/deepseek-v4-flash": true}},
	}
	if filtered := s.filteredUsage(); len(filtered) != 1 ||
		filtered[0].Model != "boss/DeepSeek/deepseek-v4-flash" {
		t.Fatalf("filtered = %+v, want the reported row alone", filtered)
	}

	app := &App{}
	app.computeUsageView(s)
	if got := len(s.usageView.shown.Models); got != 1 {
		t.Fatalf("shown models = %d, want 1", got)
	}
	if s.usageView.shown.Models[0].Name != "boss/DeepSeek/deepseek-v4-flash" {
		t.Fatalf("shown model = %q", s.usageView.shown.Models[0].Name)
	}
	if got := len(s.usageView.groups); got != 1 {
		t.Fatalf("groups = %d, want the filtered route alone", got)
	}
	if len(s.usageView.all.Models) != 3 {
		t.Fatalf("unfiltered report should keep every spelling: %+v", s.usageView.all.Models)
	}
}

// Filtering by provider selects the vendor an unprefixed id names, and by
// machine selects the label the page shows for an unnamed row.
func TestUsageFilterByProviderAndMachine(t *testing.T) {
	now := time.Now()
	rows := []model.UsageRow{
		{Time: now.Add(-time.Hour), Engine: "claude", Model: "claude-sonnet-5.5", Calls: 1},
		{Time: now.Add(-time.Hour), Machine: "linux", Engine: "pi", Model: "deepseek-v4-flash", Calls: 1},
	}
	s := &settingsState{usage: rows, usageWindow: spanLast7}
	s.usageFilter = usageFilter{providers: map[string]bool{"anthropic": true}}
	if filtered := s.filteredUsage(); len(filtered) != 1 || filtered[0].Model != "claude-sonnet-5.5" {
		t.Fatalf("provider filter kept %+v", filtered)
	}
	s.usageFilter = usageFilter{machines: map[string]bool{"本机": true}}
	if filtered := s.filteredUsage(); len(filtered) != 1 || filtered[0].Machine != "" {
		t.Fatalf("machine filter kept %+v", filtered)
	}
}

// A model resold through a gateway keeps the id the gateway reported, and the
// prefix names the route the spend went through. Pricing still resolves the
// id, so the route is priced like the model it resells.
func TestUsageIdentityNamesTheGatewayRoute(t *testing.T) {
	cache := map[string]usageIdentity{}
	if id := resolveUsageIdentity("boss/DeepSeek/deepseek-v4-flash", cache); id.Provider != "boss" || id.Model != "boss/DeepSeek/deepseek-v4-flash" {
		t.Fatalf("priced gateway id = %+v", id)
	}
	if id := resolveUsageIdentity("bailian/no-such-model-zzz", cache); id.Provider != "bailian" || id.Model != "bailian/no-such-model-zzz" {
		t.Fatalf("unpriced gateway id = %+v", id)
	}
	if id := resolveUsageIdentity("no-such-model-zzz", cache); id.Provider != usageUnknownProvider {
		t.Fatalf("bare unpriced id = %+v", id)
	}
}

// Each reported id keeps its own row, attributed to the route its prefix
// names, so a resold model is not hidden under the vendor of the model it
// resells.
func TestUsageGroupKeepsReportedIDs(t *testing.T) {
	now := time.Now()
	rows := []model.UsageRow{
		{Time: now.Add(-time.Hour), Machine: "mac", Engine: "claude", Model: "boss/DeepSeek/deepseek-v4-flash", Calls: 2},
		{Time: now.Add(-time.Hour), Machine: "mac", Engine: "claude", Model: "deepseek-v4-flash", Calls: 3},
		{Time: now.Add(-time.Hour), Machine: "mac", Engine: "codex", Model: "bailian/no-such-model-zzz", Calls: 4},
	}
	groups := groupUsage(rows)
	if len(groups) != 3 {
		t.Fatalf("groups = %+v, want one row per reported id", groups)
	}
	byModel := map[string]usageGroup{}
	for _, g := range groups {
		byModel[g.Model] = g
	}
	if ds := byModel["boss/DeepSeek/deepseek-v4-flash"]; ds.Calls != 2 || ds.Provider != "boss" || ds.Unpriced {
		t.Fatalf("gateway route = %+v, want its own priced row under boss", ds)
	}
	if plain := byModel["deepseek-v4-flash"]; plain.Calls != 3 || plain.Provider != "deepseek" {
		t.Fatalf("plain row = %+v, want the vendor row", plain)
	}
	if route := byModel["bailian/no-such-model-zzz"]; route.Provider != "bailian" || !route.Unpriced {
		t.Fatalf("unpriced route = %+v", route)
	}
}

// A quick span selects only its own days: yesterday never adds today's rows,
// and today starts at local midnight.
func TestUsageSpanBounds(t *testing.T) {
	now := time.Date(2026, 11, 24, 15, 30, 0, 0, time.Local)
	start, days := spanToday.bounds(now)
	if days != 1 || start.Day() != 24 || start.Hour() != 0 {
		t.Fatalf("today = %v over %d days", start, days)
	}
	start, days = spanYesterday.bounds(now)
	if days != 1 || start.Day() != 23 {
		t.Fatalf("yesterday = %v over %d days", start, days)
	}
	start, days = spanLast3.bounds(now)
	if days != 3 || start.Day() != 22 {
		t.Fatalf("last 3 = %v over %d days", start, days)
	}
	start, days = spanLast7.bounds(now)
	if days != 7 || start.Day() != 18 {
		t.Fatalf("last 7 = %v over %d days", start, days)
	}
	start, days = spanLast30.bounds(now)
	if days != 30 || start.Day() != 26 || start.Month() != time.October {
		t.Fatalf("last 30 = %v over %d days", start, days)
	}

	rows := []model.UsageRow{
		{Time: now.AddDate(0, 0, -1), Model: "gpt-5.5", Calls: 2},
		{Time: now, Model: "gpt-5.5", Calls: 3},
	}
	yStart, yDays := spanYesterday.bounds(now)
	if report := buildUsageReport(rows, yStart, yDays); report.Total.Calls != 2 {
		t.Fatalf("yesterday calls = %d, want 2", report.Total.Calls)
	}
	tStart, tDays := spanToday.bounds(now)
	if report := buildUsageReport(rows, tStart, tDays); report.Total.Calls != 3 {
		t.Fatalf("today calls = %d, want 3", report.Total.Calls)
	}

	// Rows cached from a wider window must not leak into today's chart,
	// table or filter choices. The view derives its window from the real
	// clock, so these rows sit at the actual today.
	today := time.Now()
	s := &settingsState{
		usage: []model.UsageRow{
			{Time: today, Model: "gpt-5.5", Calls: 3},
			{Time: today.AddDate(0, 0, -10), Model: "old-model", Calls: 7},
		},
		usageWindow: spanToday,
	}
	(&App{}).computeUsageView(s)
	if s.usageView.shown.Total.Calls != 3 || len(s.usageView.groups) != 1 {
		t.Fatalf("today view = %+v, want only the 3 calls made today", s.usageView.shown.Total)
	}
	for _, share := range s.usageView.facets.models {
		if share.Name == "old-model" {
			t.Fatalf("facet choices include a row outside today: %+v", s.usageView.facets.models)
		}
	}
}

// Each chip's choices come from the rows the other filters accept: a provider
// narrows the models beside it, while the provider list itself stays whole so
// the choice can be replaced.
func TestUsageFacetsFollowOtherFilters(t *testing.T) {
	now := time.Now()
	rows := []model.UsageRow{
		{Time: now.Add(-time.Hour), Machine: "mac", Engine: "claude", Model: "claude-sonnet-5.5", Project: "oneAgent", Calls: 2},
		{Time: now.Add(-time.Hour), Machine: "linux", Engine: "pi", Model: "deepseek-v4-flash", Project: "gateway", Calls: 3},
	}
	s := &settingsState{usage: rows, usageWindow: spanLast7}
	s.usageFilter = usageFilter{providers: map[string]bool{"anthropic": true}}
	(&App{}).computeUsageView(s)

	names := func(list []usageShare) map[string]bool {
		out := map[string]bool{}
		for _, share := range list {
			out[share.Name] = true
		}
		return out
	}
	models := names(s.usageView.facets.models)
	if !models["claude-sonnet-5.5"] || models["deepseek-v4-flash"] || len(models) != 1 {
		t.Fatalf("model choices = %v, want only the anthropic model", models)
	}
	providers := names(s.usageView.facets.providers)
	if !providers["anthropic"] || !providers["deepseek"] {
		t.Fatalf("provider choices = %v, want both vendors", providers)
	}
	if projects := names(s.usageView.facets.projects); !projects["oneAgent"] || len(projects) != 1 {
		t.Fatalf("project choices = %v, want only oneAgent", projects)
	}
	if machines := names(s.usageView.facets.machines); !machines["mac"] || len(machines) != 1 {
		t.Fatalf("machine choices = %v, want only mac", machines)
	}
	if engines := names(s.usageView.facets.engines); !engines["Claude"] || len(engines) != 1 {
		t.Fatalf("engine choices = %v, want only Claude", engines)
	}
}

// usageTestStart is the first local midnight of a window ending today.
func usageTestStart(now time.Time, days int) time.Time {
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	return day.AddDate(0, 0, 1-days)
}

// Usage carries the project of the session that spent it; rows without one
// stay visible under a single label instead of a blank row.
func TestUsageFilterByProject(t *testing.T) {
	now := time.Now()
	rows := []model.UsageRow{
		{Time: now.Add(-time.Hour), Machine: "mac", Engine: "claude", Model: "claude-sonnet-5.5", Project: "oneAgent", Calls: 2},
		{Time: now.Add(-time.Hour), Machine: "mac", Engine: "codex", Model: "gpt-5.5", Calls: 3},
	}
	report := buildUsageReport(rows, usageTestStart(now, 7), 7)
	projects := map[string]bool{}
	for _, share := range report.Projects {
		projects[share.Name] = true
	}
	if !projects["oneAgent"] || !projects["未归属工作区"] || len(projects) != 2 {
		t.Fatalf("projects = %v, want oneAgent and 未归属工作区", projects)
	}
	s := &settingsState{
		usage:       rows,
		usageWindow: spanLast7,
		usageFilter: usageFilter{projects: map[string]bool{"oneAgent": true}},
	}
	filtered := s.filteredUsage()
	if len(filtered) != 1 || filtered[0].Project != "oneAgent" {
		t.Fatalf("project filter kept %+v", filtered)
	}
	groups := groupUsage(filtered)
	if len(groups) != 1 || groups[0].Project != "oneAgent" {
		t.Fatalf("groups = %+v, want one oneAgent row", groups)
	}
}

// The page draws with real rows: the filter chips, the rings and the wider
// table all have to lay out, with and without an active filter.
func TestSettingsUsageRendersWithRows(t *testing.T) {
	now := time.Now()
	f := newFakeSource(t)
	f.usageRows = []model.UsageRow{
		{Time: now.Add(-time.Hour), Machine: "macbook", Engine: "claude", Model: "claude-sonnet-5-5-high", Project: "oneAgent", Calls: 2, Input: 20_000, Output: 3_000},
		{Time: now.Add(-2 * time.Hour), Machine: "linuxbox", Engine: "codex", Model: "gpt-5.5", Project: "gateway", Calls: 1, Input: 10_000, Output: 1_000},
		{Time: now.Add(-3 * time.Hour), Machine: "macbook", Engine: "pi", Model: "deepseek-v4-flash", Calls: 4, Input: 40_000, Output: 5_000},
	}
	app := New(f)
	app.openSettings()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if app.settings != nil && !app.settings.loading && !app.settings.usageLoad &&
			app.settings.usageView != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	for tab, section := range settingsSections {
		if section.title == "消耗统计" {
			app.settings.tab = tab
		}
	}
	if img := ui.Render(app.View, 1000, 700, 1); img == nil {
		t.Fatal("usage tab rendered nil")
	}
	app.settings.usageFilter = usageFilter{
		models:    map[string]bool{"claude-sonnet-5-5-high": true, "gpt-5.5": true},
		providers: map[string]bool{"anthropic": true},
	}
	app.settings.usageView = nil
	app.computeUsageView(app.settings)
	if img := ui.Render(app.View, 1000, 700, 1); img == nil {
		t.Fatal("filtered usage tab rendered nil")
	}
}

// A mapping prices a gateway's own spelling as the model the user chose: the
// charts, the table and the filter all see the target, while the loaded rows
// keep what the CLI reported.
func TestUsageAliasPricesAGatewayModelAsItsTarget(t *testing.T) {
	now := time.Now()
	rows := []model.UsageRow{
		{Time: now.Add(-time.Hour), Machine: "mac", Engine: "claude", Model: "boss/bdx-chat", Calls: 2, Input: 1_000_000, Output: 1_000_000},
		{Time: now.Add(-time.Hour), Machine: "mac", Engine: "claude", Model: "deepseek-v4-flash", Calls: 1, Input: 1_000_000},
	}
	s := &settingsState{usage: rows, usageWindow: spanLast7,
		usageAlias: map[string]string{"boss/bdx-chat": "deepseek-v4-flash"}}
	(&App{}).computeUsageView(s)
	view := s.usageView
	if len(view.all.Models) != 1 || view.all.Models[0].Name != "deepseek-v4-flash" ||
		view.all.Models[0].Calls != 3 {
		t.Fatalf("models = %+v, want both spellings as deepseek-v4-flash", view.all.Models)
	}
	if view.all.Total.Unpriced || view.all.Total.CostUSD <= 0 {
		t.Fatalf("total = %+v, want the mapped row priced", view.all.Total)
	}
	if len(view.groups) != 1 || view.groups[0].Model != "deepseek-v4-flash" || view.groups[0].Calls != 3 {
		t.Fatalf("groups = %+v, want one merged row", view.groups)
	}
	// A filter chosen from the summary catches the mapped row too.
	s.usageFilter = usageFilter{models: map[string]bool{"deepseek-v4-flash": true}}
	if filtered := s.filteredUsage(); len(filtered) != 2 {
		t.Fatalf("filtered = %d rows, want both", len(filtered))
	}
	// The cache is not rewritten: the mapping is an overlay.
	if s.usage[0].Model != "boss/bdx-chat" {
		t.Fatalf("source row = %q, want the reported id", s.usage[0].Model)
	}
}

// The mapping card offers gateway spellings, ids without a price row and
// mappings already chosen, but leaves a bare id the price sheet knows alone.
func TestUsageMappableIDsListsGatewayAndUnpricedModels(t *testing.T) {
	rows := []model.UsageRow{
		{Model: "deepseek-v4-flash"},
		{Model: "boss/DeepSeek/deepseek-v4-flash"},
		{Model: "no-such-model-zzz"},
		{Model: "boss/DeepSeek/deepseek-v4-flash"},
	}
	got := usageMappableIDs(rows, map[string]string{"old/route-model": "deepseek-v4-flash"})
	names := make([]string, len(got))
	for i, entry := range got {
		names[i] = entry.Reported
	}
	want := []string{"no-such-model-zzz", "boss/DeepSeek/deepseek-v4-flash", "old/route-model"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("ids = %v, want %v", names, want)
	}
	if got[0].Auto != "" || got[0].label() != "未定价" || got[0].note() != "价格表未收录" {
		t.Fatalf("unpriced row = %+v", got[0])
	}
	if got[1].Auto != "deepseek-v4-flash" || got[1].label() != "自动 · deepseek-v4-flash" {
		t.Fatalf("gateway row = %+v", got[1])
	}
	if got[2].Target != "deepseek-v4-flash" || got[2].label() != "deepseek-v4-flash" {
		t.Fatalf("mapped row = %+v", got[2])
	}
}

// A one-day window is charted by the hour: the spend has a shape inside the
// day instead of a single daily bar, and every series lines up with the
// labels the axis shows.
func TestBuildUsageReportBucketsOneDayByHour(t *testing.T) {
	start := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	rows := []model.UsageRow{
		{Time: time.Date(2026, 11, 24, 9, 5, 0, 0, time.UTC), Machine: "mac", Model: "private-a", Calls: 2},
		{Time: time.Date(2026, 11, 24, 9, 40, 0, 0, time.UTC), Machine: "mac", Model: "private-a", Calls: 1},
		{Time: time.Date(2026, 11, 24, 15, 0, 0, 0, time.UTC), Machine: "mac", Model: "private-b", Calls: 4},
		// Yesterday is outside the window even though it is hours away.
		{Time: time.Date(2026, 11, 23, 23, 0, 0, 0, time.UTC), Machine: "mac", Model: "private-a", Calls: 9},
	}
	report := buildUsageReport(rows, start, 1)
	if report.Days != 1 || len(report.Daily) != 1 || len(report.Buckets) != 24 {
		t.Fatalf("shape = days %d, daily %d, buckets %d",
			report.Days, len(report.Daily), len(report.Buckets))
	}
	if report.Buckets[9] != "9时" || report.Buckets[23] != "23时" {
		t.Fatalf("buckets = %v", report.Buckets)
	}
	if report.Total.Calls != 7 || report.Costly {
		t.Fatalf("total = %+v, want 7 unpriced calls", report.Total)
	}
	if len(report.Series) != 2 {
		t.Fatalf("series = %+v", report.Series)
	}
	values := map[string][]float64{}
	for _, series := range report.Series {
		if len(series.Values) != 24 {
			t.Fatalf("series %q has %d values, want 24", series.Name, len(series.Values))
		}
		values[series.Name] = series.Values
	}
	if values["private-a"][9] != 3 || values["private-a"][23] != 0 || values["private-b"][15] != 4 {
		t.Fatalf("hourly values = a %v, b %v", values["private-a"], values["private-b"])
	}
}

// The chart opens on the total and switches to one line per model, keeping
// the hourly window it was drawn for.
func TestUsageTrendSwitchesBetweenTotalAndModels(t *testing.T) {
	now := time.Now()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	rows := []model.UsageRow{
		{Time: day.Add(9 * time.Hour), Machine: "mac", Engine: "claude", Model: "private-a", Calls: 3},
		{Time: day.Add(10 * time.Hour), Machine: "mac", Engine: "claude", Model: "private-b", Calls: 2},
	}
	s := &settingsState{usage: rows, usageWindow: spanToday}
	app := &App{}
	app.computeUsageView(s)
	report := s.usageView.shown
	if len(report.Series) != 2 || len(report.Buckets) != 24 {
		t.Fatalf("report = %d series over %d buckets", len(report.Series), len(report.Buckets))
	}
	tt := ui.NewTester(func(c *ui.Context) { app.usageTrend(c, s, report) }, 900, 420)
	if !tt.HasText("总量") || !tt.HasText("分模型") || !tt.HasText("每小时调用") {
		t.Fatalf("chart labels = %v", tt.Texts())
	}
	if s.usageByModel {
		t.Fatal("the chart should open on the total")
	}
	if err := tt.Click("分模型"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !s.usageByModel {
		t.Fatal("clicking 分模型 did not switch the chart")
	}
	if err := tt.Click("总量"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.usageByModel {
		t.Fatal("clicking 总量 did not switch back")
	}
}

// The usage page opens on today, the window a visit almost always wants
// first; the wider windows stay one click away.
func TestUsagePageOpensOnToday(t *testing.T) {
	app := New(newFakeSource(t))
	app.openSettings()
	if app.settings == nil || app.settings.usageWindow != spanToday {
		t.Fatalf("usage window = %v, want today", app.settings.usageWindow)
	}
}
