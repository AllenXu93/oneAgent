package view

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/pricing"
	"github.com/egoist/mygo/ui/chart"
)

// usageAliasSource keeps the model mapping the usage page applies. A source
// without it still maps within this window's lifetime, but forgets on quit.
type usageAliasSource interface {
	UsageAliases(ctx context.Context) map[string]string
	SetUsageAlias(ctx context.Context, reported, target string) error
}

// usageSpan is the quick window the page reads. Yesterday is its own span, not
// a shorter range ending today, so its totals do not mix in today's rows.
type usageSpan int

// bounds returns the window's first day and its length in days. The window
// always ends after today, so a range that includes today keeps growing.
func (u usageSpan) bounds(now time.Time) (start time.Time, days int) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch u {
	case spanToday:
		return today, 1
	case spanYesterday:
		return today.AddDate(0, 0, -1), 1
	case spanLast3:
		return today.AddDate(0, 0, -2), 3
	case spanLast7:
		return today.AddDate(0, 0, -6), 7
	default:
		return today.AddDate(0, 0, -29), 30
	}
}

// usageFilter narrows the usage page. An empty set means every value passes,
// so the zero filter is the whole window.
type usageFilter struct {
	models    map[string]bool
	providers map[string]bool
	projects  map[string]bool
	engines   map[string]bool
	machines  map[string]bool
}

func (f usageFilter) empty() bool {
	return len(f.models) == 0 && len(f.providers) == 0 && len(f.projects) == 0 &&
		len(f.engines) == 0 && len(f.machines) == 0
}

// usageDimension names one axis a filter narrows, so the choices of a chip can
// be computed with every filter but its own.
type usageDimension int

// matches reports whether a row survives the filter, ignoring the dimension
// whose choices are being built. Model and provider are compared by the
// reported identity, the same one the charts and the table name.
func (f usageFilter) matches(row model.UsageRow, id usageIdentity, except usageDimension) bool {
	if except != dimModel && len(f.models) > 0 && !f.models[id.Model] {
		return false
	}
	if except != dimProvider && len(f.providers) > 0 && !f.providers[id.Provider] {
		return false
	}
	if except != dimProject && len(f.projects) > 0 && !f.projects[usageProjectName(row.Project)] {
		return false
	}
	if except != dimEngine && len(f.engines) > 0 && !f.engines[usageEngineName(row.Engine)] {
		return false
	}
	if except != dimMachine && len(f.machines) > 0 && !f.machines[usageMachineName(row.Machine)] {
		return false
	}
	return true
}

// toggleSet adds or removes one value, and returns the set to its nil "all"
// state when the last value is removed.
func toggleSet(set *map[string]bool, key string) {
	values := *set
	if values == nil {
		values = map[string]bool{}
	}
	if values[key] {
		delete(values, key)
	} else {
		values[key] = true
	}
	if len(values) == 0 {
		values = nil
	}
	*set = values
}

// usageIdentity is the model and provider a reported id names. The model stays
// the id the CLI reported, prefix and all: the page aggregates by what was
// actually used, as `oneagent cost` does, so a model resold through a gateway
// is not merged into its vendor's own SKU. Pricing still resolves the id to
// its rate row, whatever the spelling.
type usageIdentity struct {
	Model    string
	Provider string
}

func resolveUsageIdentity(reported string, cache map[string]usageIdentity) usageIdentity {
	if id, ok := cache[reported]; ok {
		return id
	}
	id := usageIdentity{Model: reported, Provider: usageUnknownProvider}
	if vendor := usageVendor(reported); vendor != "" {
		// A gateway prefixing what it resells reports "bailian/glm-5.2" for
		// glm-5.2 sold through bailian: the route, not the model's vendor, is
		// what the usage page attributes the spend to.
		id.Provider = vendor
	} else if rates, ok := pricing.PriceForModel(reported); ok {
		id.Provider = rates.Provider
	}
	if id.Model == "" {
		id.Model = "未知模型"
	}
	cache[reported] = id
	return id
}

// usageVendor is the route a reported model id names before its first slash:
// a gateway prefixing what it resells reports "bailian/glm-5.2" for glm-5.2
// sold through bailian, and a stacked id names the route first.
func usageVendor(reported string) string {
	if i := strings.Index(reported, "/"); i > 0 {
		// Lowercased so a gateway written "DeepSeek/x" joins the price sheet's
		// "deepseek" instead of becoming a second vendor.
		return strings.ToLower(strings.TrimSpace(reported[:i]))
	}
	return ""
}

// providerLabel names a provider the way its own price sheet does; the one
// bucket without a rate row says so.
func providerLabel(provider string) string {
	switch provider {
	case "anthropic":
		return "Anthropic"
	case "openai":
		return "OpenAI"
	case "google":
		return "Google"
	case "deepseek":
		return "DeepSeek"
	case "xai":
		return "xAI"
	case "moonshot":
		return "Moonshot"
	case usageUnknownProvider:
		return "未定价"
	}
	return provider
}

func usageMachineName(machine string) string {
	if machine == "" {
		return "本机"
	}
	return machine
}

// usageProjectName keeps usage outside every workspace in one row instead of a
// blank cell.
func usageProjectName(project string) string {
	if project == "" {
		return "未归属工作区"
	}
	return project
}

func usageEngineName(engine string) string {
	if engine == "" {
		return "未知"
	}
	return engineLabel(engine)
}

// usageFacets are each chip's choices under the other active filters, so
// picking a provider narrows the model list without hiding the provider that
// would replace it.
type usageFacets struct {
	models    []usageShare
	providers []usageShare
	projects  []usageShare
	engines   []usageShare
	machines  []usageShare
}

// usageView is the usage page computed once: all tells whether the window has
// any usage, shown is what the charts and the table draw, groups is the
// table's rows, and facets are the filter choices in the current context.
type usageView struct {
	all    usageReport
	shown  usageReport
	groups []usageGroup
	facets usageFacets
}

// computeUsageView rebuilds the summary after the rows, the window or a filter
// change. A repaint alone never comes here.
func (a *App) computeUsageView(s *settingsState) {
	now := time.Now()
	start, days := s.usageWindow.bounds(now)
	all := buildUsageReport(s.aliasedUsage(), start, days)
	filtered := usageRowsInSpan(s.filteredUsage(), start, days)
	shown := all
	if !s.usageFilter.empty() {
		shown = buildUsageReport(filtered, start, days)
	}
	facetRows := func(except usageDimension) []model.UsageRow {
		return usageRowsInSpan(s.filteredUsageExcept(except), start, days)
	}
	s.usageView = &usageView{
		all: all, shown: shown, groups: groupUsage(filtered),
		facets: usageFacets{
			models:    usageFacetShares(facetRows(dimModel), dimModel),
			providers: usageFacetShares(facetRows(dimProvider), dimProvider),
			projects:  usageFacetShares(facetRows(dimProject), dimProject),
			engines:   usageFacetShares(facetRows(dimEngine), dimEngine),
			machines:  usageFacetShares(facetRows(dimMachine), dimMachine),
		},
	}
}

// usageRowsInSpan keeps the rows whose local calendar day is inside the
// window. The store query is bounded too, but a range switch redraws from the
// rows already loaded, and those can cover a wider window than the new one.
func usageRowsInSpan(rows []model.UsageRow, start time.Time, days int) []model.UsageRow {
	if days <= 0 {
		days = 30
	}
	loc := start.Location()
	out := make([]model.UsageRow, 0, len(rows))
	for _, row := range rows {
		day := calendarDays(start, row.Time.In(loc))
		if day < 0 || day >= days {
			continue
		}
		out = append(out, row)
	}
	return out
}

// filteredUsage keeps the rows the filter accepts. A nil cache is created per
// call, so the price lookup runs once per distinct reported model.
func (s *settingsState) filteredUsage() []model.UsageRow {
	return s.filteredUsageExcept(dimAll)
}

// aliasedUsage is the usage rows with the user's model mapping applied. The
// copy keeps the cache as the CLIs reported it, so a mapping can be changed
// without reading the store again.
func (s *settingsState) aliasedUsage() []model.UsageRow {
	if len(s.usageAlias) == 0 {
		return s.usage
	}
	out := make([]model.UsageRow, len(s.usage))
	copy(out, s.usage)
	changed := false
	for i := range out {
		target := s.usageAlias[out[i].Model]
		if target == "" || target == out[i].Model {
			continue
		}
		out[i].Model = target
		changed = true
	}
	if !changed {
		return s.usage
	}
	return out
}

// filteredUsageExcept keeps the rows every filter accepts except the one whose
// choices are being built.
func (s *settingsState) filteredUsageExcept(except usageDimension) []model.UsageRow {
	rows := s.aliasedUsage()
	if s.usageFilter.empty() {
		return rows
	}
	cache := map[string]usageIdentity{}
	out := make([]model.UsageRow, 0, len(rows))
	for _, row := range rows {
		if s.usageFilter.matches(row, resolveUsageIdentity(row.Model, cache), except) {
			out = append(out, row)
		}
	}
	return out
}

// usageFacetShares totals rows on one dimension. The result feeds a chip's
// options and its call counts, so it uses the same reported identity and
// price rows as the charts.
func usageFacetShares(rows []model.UsageRow, dim usageDimension) []usageShare {
	index := map[string]*usageShare{}
	identities := map[string]usageIdentity{}
	for _, row := range rows {
		id := resolveUsageIdentity(row.Model, identities)
		var name, provider string
		switch dim {
		case dimModel:
			name, provider = id.Model, id.Provider
		case dimProvider:
			name = id.Provider
		case dimProject:
			name = usageProjectName(row.Project)
		case dimEngine:
			name = usageEngineName(row.Engine)
		case dimMachine:
			name = usageMachineName(row.Machine)
		}
		share := index[name]
		if share == nil {
			share = &usageShare{Name: name, Provider: provider}
			index[name] = share
		}
		share.Calls += row.Calls
		share.Input += row.Input
		share.Output += row.Output
		share.CacheRead += row.CacheRead
		share.CacheWrite += row.CacheWrite
		if cost, ok := usageRowCost(row); ok {
			share.CostUSD += cost
		} else {
			share.Unpriced = true
		}
	}
	return usageList(index)
}

// toggleUsageFilter flips one value and redraws. The window repaint is asked
// for here because a donut legend click changes state outside the select's
// own pick handling.
func (a *App) toggleUsageFilter(s *settingsState, set *map[string]bool, value string) {
	toggleSet(set, value)
	a.computeUsageView(s)
	if a.win != nil {
		a.win.Invalidate()
	}
}

// usageGroup is one model's totals on one machine by one CLI over the chosen
// window.
type usageGroup struct {
	Model      string
	Provider   string
	Project    string
	Engine     string
	Machine    string
	Calls      int64
	Input      int64
	Output     int64
	CacheRead  int64
	CacheWrite int64
	CostUSD    float64
	Unpriced   bool
}

// usageRowCost prices one store row. The row is an hour's sum, so the prompt
// size must not be tested again: the store already split calls that crossed
// the model's long-context threshold.
func usageRowCost(row model.UsageRow) (float64, bool) {
	rates, ok := pricing.RatesAt(row.Model, row.Time)
	if !ok {
		return 0, false
	}
	if row.LongContext {
		if tiered, has := pricing.LongContextRates(row.Model, row.Time); has {
			rates = tiered
		}
	}
	return rates.Cost(engine.TokenUsage{
		Input: row.Input, Output: row.Output, CacheRead: row.CacheRead, CacheWrite: row.CacheWrite,
	}), true
}

func groupUsage(rows []model.UsageRow) []usageGroup {
	index := map[string]*usageGroup{}
	identities := map[string]usageIdentity{}
	for _, row := range rows {
		id := resolveUsageIdentity(row.Model, identities)
		engine := usageEngineName(row.Engine)
		machine := usageMachineName(row.Machine)
		project := usageProjectName(row.Project)
		key := machine + "\x00" + engine + "\x00" + project + "\x00" + id.Model
		g := index[key]
		if g == nil {
			g = &usageGroup{Model: id.Model, Provider: id.Provider, Project: project,
				Engine: engine, Machine: machine}
			index[key] = g
		}
		g.Calls += row.Calls
		g.Input += row.Input
		g.Output += row.Output
		g.CacheRead += row.CacheRead
		g.CacheWrite += row.CacheWrite
		usd, ok := usageRowCost(row)
		if !ok {
			g.Unpriced = true
			continue
		}
		g.CostUSD += usd
	}
	out := make([]usageGroup, 0, len(index))
	for _, g := range index {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CostUSD != out[j].CostUSD {
			return out[i].CostUSD > out[j].CostUSD
		}
		if out[i].Model != out[j].Model {
			return out[i].Model < out[j].Model
		}
		if out[i].Machine != out[j].Machine {
			return out[i].Machine < out[j].Machine
		}
		if out[i].Engine != out[j].Engine {
			return out[i].Engine < out[j].Engine
		}
		return out[i].Project < out[j].Project
	})
	return out
}

// usageShare is one model's or machine's part of the window. One type serves
// both, so every chart chooses the measure it reads instead of keeping two
// shapes of the same numbers.
type usageShare struct {
	Name string
	// Provider is set on a model share, so its filter row can name the vendor
	// that served the model. Other dimensions leave it empty.
	Provider   string
	Calls      int64
	Input      int64
	Output     int64
	CacheRead  int64
	CacheWrite int64
	CostUSD    float64
	Unpriced   bool
	Share      float64
}

func (u usageShare) tokens() int64 {
	return u.Input + u.Output + u.CacheRead + u.CacheWrite
}

// usageDay is one calendar day of the window.
type usageDay struct {
	Date    time.Time
	Calls   int64
	Tokens  int64
	CostUSD float64
}

// usageModelDay is one model's part of a day or hour, kept in both measures
// so the chart can choose cost or calls once the whole window is known.
type usageModelDay struct {
	Calls int64
	Cost  float64
}

// usageSeries is one model across the time chart's columns.
type usageSeries struct {
	Name   string
	Values []float64
}

// usageReport is the window aggregated once for every view that shows it:
// the totals, the days, and the same rows per model and per machine. One
// pass keeps the charts, the legend and the table telling the same story.
type usageReport struct {
	Days   int
	Costly bool
	Priced bool // At least one row has a known rate, including zero-cost usage.
	Total  usageShare
	Daily  []usageDay
	// Buckets labels the time chart's columns: one per hour in a one-day
	// window, one per day otherwise. Series are aligned with it.
	Buckets   []string
	Models    []usageShare
	Providers []usageShare
	Projects  []usageShare
	Engines   []usageShare
	Machines  []usageShare
	Series    []usageSeries
}

// buildUsageReport totals the rows from start over days calendar days. The
// caller derives both from the chosen span, so a window ending yesterday does
// not borrow today's rows.
func buildUsageReport(rows []model.UsageRow, start time.Time, days int) usageReport {
	if days <= 0 {
		days = 30
	}
	loc := start.Location()
	report := usageReport{Days: days, Daily: make([]usageDay, days)}
	for i := range report.Daily {
		report.Daily[i].Date = start.AddDate(0, 0, i)
	}
	// One day is the window a reader opens most, and a single daily bar says
	// almost nothing; it is drawn by the hour instead. Longer windows stay
	// daily, so the chart keeps a width a line can read.
	hourly := days == 1
	columns := days
	if hourly {
		columns = 24
	}
	report.Buckets = make([]string, columns)
	for i := range report.Buckets {
		if hourly {
			report.Buckets[i] = fmt.Sprintf("%d时", i)
		} else {
			report.Buckets[i] = report.Daily[i].Date.Format("1/2")
		}
	}
	models := map[string]*usageShare{}
	providers := map[string]*usageShare{}
	projects := map[string]*usageShare{}
	engines := map[string]*usageShare{}
	machines := map[string]*usageShare{}
	identities := map[string]usageIdentity{}
	modelBuckets := map[string][]usageModelDay{}
	for _, row := range rows {
		t := row.Time.In(loc)
		day := calendarDays(start, t)
		// A query can return a row just outside the window, and a machine's
		// clock can be a little ahead of this one.
		if day < 0 || day >= days {
			continue
		}
		cost, priced := usageRowCost(row)
		id := resolveUsageIdentity(row.Model, identities)
		name := id.Model
		engine := usageEngineName(row.Engine)
		machine := usageMachineName(row.Machine)
		project := usageProjectName(row.Project)

		add := func(index map[string]*usageShare, key, provider string) {
			share := index[key]
			if share == nil {
				share = &usageShare{Name: key, Provider: provider}
				index[key] = share
			}
			share.Calls += row.Calls
			share.Input += row.Input
			share.Output += row.Output
			share.CacheRead += row.CacheRead
			share.CacheWrite += row.CacheWrite
			if priced {
				share.CostUSD += cost
			} else {
				share.Unpriced = true
			}
		}
		add(models, name, id.Provider)
		add(providers, id.Provider, "")
		add(projects, project, "")
		add(engines, engine, "")
		add(machines, machine, "")

		report.Total.Calls += row.Calls
		report.Total.Input += row.Input
		report.Total.Output += row.Output
		report.Total.CacheRead += row.CacheRead
		report.Total.CacheWrite += row.CacheWrite
		if priced {
			report.Priced = true
			report.Total.CostUSD += cost
		} else {
			report.Total.Unpriced = true
		}

		d := &report.Daily[day]
		d.Calls += row.Calls
		d.Tokens += row.Input + row.Output + row.CacheRead + row.CacheWrite

		// The chart's column: the hour inside a one-day window, the day
		// otherwise. Daily stays whole days for the KPI average either way.
		bucket := day
		if hourly {
			bucket = t.Hour()
		}
		byModel := modelBuckets[name]
		if byModel == nil {
			byModel = make([]usageModelDay, columns)
			modelBuckets[name] = byModel
		}
		byModel[bucket].Calls += row.Calls
		if priced {
			byModel[bucket].Cost += cost
			d.CostUSD += cost
		}
	}
	report.Costly = report.Total.CostUSD > 0
	report.Models = usageList(models)
	report.Providers = usageList(providers)
	report.Projects = usageList(projects)
	report.Engines = usageList(engines)
	report.Machines = usageList(machines)
	report.Series = usageSeriesFor(report.Models, modelBuckets, report.Costly)
	return report
}

// usageList orders shares by cost, then calls, then name, the order that
// still reads when nothing is priced.
func usageList(index map[string]*usageShare) []usageShare {
	list := make([]usageShare, 0, len(index))
	for _, share := range index {
		list = append(list, *share)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CostUSD != list[j].CostUSD {
			return list[i].CostUSD > list[j].CostUSD
		}
		if list[i].Calls != list[j].Calls {
			return list[i].Calls > list[j].Calls
		}
		return list[i].Name < list[j].Name
	})
	return list
}

// calendarDays counts whole calendar days from start to t, so a daylight
// saving change inside the window cannot move a row to its neighbor.
func calendarDays(start, t time.Time) int {
	y1, m1, d1 := start.Date()
	y2, m2, d2 := t.Date()
	a := time.Date(y1, m1, d1, 0, 0, 0, 0, time.UTC)
	b := time.Date(y2, m2, d2, 0, 0, 0, 0, time.UTC)
	return int(b.Sub(a) / (24 * time.Hour))
}

// usageSeriesFor keeps the largest models apart and folds the rest into one
// series. A window without a price is drawn by calls, so the chart still
// divides the work.
func usageSeriesFor(models []usageShare, buckets map[string][]usageModelDay, costly bool) []usageSeries {
	count := min(usageBarModels, len(models))
	out := make([]usageSeries, 0, count+1)
	value := func(d usageModelDay) float64 {
		if costly {
			return d.Cost
		}
		return float64(d.Calls)
	}
	for _, model := range models[:count] {
		rows := buckets[model.Name]
		values := make([]float64, len(rows))
		for i, d := range rows {
			values[i] = value(d)
		}
		out = append(out, usageSeries{Name: model.Name, Values: values})
	}
	if len(models) > count {
		var rest []float64
		for _, model := range models[count:] {
			rows := buckets[model.Name]
			if rest == nil {
				rest = make([]float64, len(rows))
			}
			for i, d := range rows {
				rest[i] += value(d)
			}
		}
		out = append(out, usageSeries{Name: "其他", Values: rest})
	}
	return out
}

// rankedShares sets each share's part of the total the chosen measure adds
// up to, and orders the list by that measure, so a ring, its legend and the
// table below agree.
func rankedShares(list []usageShare, value func(usageShare) float64) []usageShare {
	out := append([]usageShare(nil), list...)
	total := 0.0
	for _, share := range out {
		total += value(share)
	}
	for i := range out {
		out[i].Share = 0
		if total > 0 {
			out[i].Share = value(out[i]) / total
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		vi, vj := value(out[i]), value(out[j])
		if vi != vj {
			return vi > vj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// topShares keeps the largest n and folds the rest into one row, so a ring
// stays readable and its legend fits the card.
func topShares(list []usageShare, n int) []usageShare {
	if len(list) <= n {
		return list
	}
	rest := usageShare{Name: "其他"}
	for _, share := range list[n:] {
		rest.Calls += share.Calls
		rest.Input += share.Input
		rest.Output += share.Output
		rest.CacheRead += share.CacheRead
		rest.CacheWrite += share.CacheWrite
		rest.CostUSD += share.CostUSD
		rest.Unpriced = rest.Unpriced || share.Unpriced
		rest.Share += share.Share
	}
	return append(append([]usageShare{}, list[:n]...), rest)
}

func percentLabel(f float64) string {
	switch {
	case f > 0 && f < 0.001:
		return "<0.1%"
	case f >= 0.9995:
		return "100%"
	default:
		return fmt.Sprintf("%.1f%%", f*100)
	}
}

func axisCost(v float64) string {
	if v >= 1000 {
		return "$" + tokenCount(int64(v))
	}
	// %g prints the tick as the scale chose it: $5, not $5.00 beside $10.
	return fmt.Sprintf("$%g", v)
}

func axisCount(v float64) string {
	switch {
	case v >= 1_000_000:
		return fmt.Sprintf("%.1fM", v/1_000_000)
	case v >= 1_000:
		return fmt.Sprintf("%.1fk", v/1_000)
	default:
		return fmt.Sprintf("%.0f", v)
	}
}

// sparseTicks labels a few days of a longer window, ending at today: the
// newest day is the one a reader looks for, so the axis grows back from it
// rather than leaving it unlabeled between two older ones.
func sparseTicks(band chart.Band, labels []string, days int) []chart.Tick {
	if days <= 0 {
		return nil
	}
	step := max(1, days/7)
	out := make([]chart.Tick, 0, 8)
	for i := days - 1; i >= 0; i -= step {
		out = append(out, chart.Tick{At: band.At(i), Value: float64(i), Label: labels[i]})
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	if out[0].Value > 0 && band.At(int(out[0].Value))-band.At(0) > 0.05 {
		out = append([]chart.Tick{{At: band.At(0), Value: 0, Label: labels[0]}}, out...)
	}
	return out
}

// usageAliasRow is one reported model id the mapping card offers.
type usageAliasRow struct {
	Reported string
	// Auto is the model automatic pricing resolves the id to, empty when the
	// price sheet does not know it.
	Auto string
	// Target is the model the user chose, empty for automatic.
	Target string
}
