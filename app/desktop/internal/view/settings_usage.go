package view

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/pkg/pricing"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"
)

// Group only the integer part so the price formatter keeps its precision.
func groupDigits(value string) string {
	whole, _, _ := strings.Cut(value, ".")
	start := 0
	if strings.HasPrefix(whole, "-") {
		start = 1
	}
	for i := len(whole) - 3; i > start; i -= 3 {
		value = value[:i] + "," + value[i:]
	}
	return value
}

func usageCount(n int64) string      { return groupDigits(strconv.FormatInt(n, 10)) }
func usageUSD(amount float64) string { return "$" + groupDigits(strings.TrimPrefix(usd(amount), "$")) }

func (a *App) settingsUsage(c *ui.Context) {
	t := c.Theme()
	s := a.settings
	spans := []usageSpan{spanToday, spanYesterday, spanLast3, spanLast7, spanLast30}
	selected := 0
	for i, span := range spans {
		if span == s.usageWindow {
			selected = i
		}
	}
	ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
		ui.Text(c, "统计窗口").FontSize(11).TextColor(t.TextMuted)
		choice := selected
		a.lightTabs(c, &choice, usageSpanLabels...)
		if choice != selected {
			s.usageWindow = spans[choice]
			// Redraw from the rows already loaded and let the fresh read replace
			// them when it lands; the cached rows may cover less of a wider
			// window, so this is a first paint rather than a full answer.
			a.computeUsageView(s)
			a.loadSettingsUsage()
		}
		ui.Spacer(c)
		if s.usageLoad {
			ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
				ui.Spinner(c).Label("正在读取用量")
				ui.Text(c, "正在读取…").FontSize(10.5).TextColor(t.TextMuted)
			})
		}
	})
	if s.usageErr != "" {
		ui.Text(c, "读取用量失败: "+s.usageErr).FontSize(10.5).TextColor(t.Danger).
			SingleLine().Tooltip(s.usageErr)
		return
	}
	if s.usageLoad && len(s.usage) == 0 {
		ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
			ui.Spinner(c).Label("正在读取用量")
			ui.Text(c, "正在读取用量…").FontSize(11.5).TextColor(t.TextMuted)
		})
		return
	}
	if s.usageView == nil {
		a.computeUsageView(s)
	}
	view := s.usageView
	if len(view.all.Models) == 0 {
		ui.Text(c, "这个时间窗口里还没有用量。").
			FontSize(11.5).TextColor(t.TextMuted)
		a.usageProviderMap(c, s)
		return
	}
	a.usageFilterBar(c, s, view)
	report := view.shown
	if len(report.Models) == 0 {
		ui.Text(c, "当前筛选没有用量。").FontSize(11.5).TextColor(t.TextMuted)
		a.usageProviderMap(c, s)
		return
	}
	a.usageKPIs(c, report)
	a.usageTrend(c, s, report)
	modelValue := func(share usageShare) float64 { return share.CostUSD }
	modelText := func(share usageShare) string { return usageUSD(share.CostUSD) }
	modelNote := "按估算花费"
	if !report.Costly {
		modelValue = func(share usageShare) float64 { return float64(share.Calls) }
		modelText = func(share usageShare) string { return fmt.Sprintf("%s 次", usageCount(share.Calls)) }
		modelNote = "按调用次数"
		if !report.Priced {
			modelNote = "按调用次数，模型没有价格表"
		}
	}
	usageCharts(c).Children(func() {
		models := topShares(rankedShares(report.Models, modelValue), 5)
		modelValues := make([]float64, len(models))
		for i, share := range models {
			modelValues[i] = modelValue(share)
		}
		usageDonut(c, "模型占比", modelNote, models, modelValues, modelText, nil,
			s.usageFilter.models, func(name string) {
				a.toggleUsageFilter(s, &s.usageFilter.models, name)
			})

		providers := topShares(rankedShares(report.Providers, modelValue), 5)
		providerValues := make([]float64, len(providers))
		for i, share := range providers {
			providerValues[i] = modelValue(share)
		}
		usageDonut(c, "供应商占比", modelNote, providers, providerValues, modelText,
			func(share usageShare) string { return providerLabel(share.Name) },
			s.usageFilter.providers, func(name string) {
				a.toggleUsageFilter(s, &s.usageFilter.providers, name)
			})
	})
	tokenShare := func(share usageShare) float64 { return float64(share.tokens()) }
	tokenText := func(share usageShare) string { return tokenCount(share.tokens()) }
	usageCharts(c).Children(func() {
		projects := topShares(rankedShares(report.Projects, modelValue), 5)
		projectValues := make([]float64, len(projects))
		for i, share := range projects {
			projectValues[i] = modelValue(share)
		}
		usageDonut(c, "工作区占比", modelNote, projects, projectValues, modelText, nil,
			s.usageFilter.projects, func(name string) {
				a.toggleUsageFilter(s, &s.usageFilter.projects, name)
			})

		machines := topShares(rankedShares(report.Machines, tokenShare), 5)
		machineValues := make([]float64, len(machines))
		for i, share := range machines {
			machineValues[i] = tokenShare(share)
		}
		usageDonut(c, "机器分布", "按 token 总量", machines, machineValues, tokenText,
			nil, s.usageFilter.machines, func(name string) {
				a.toggleUsageFilter(s, &s.usageFilter.machines, name)
			})
	})
	a.usageTable(c, report, view.groups)
	a.usageProviderMap(c, s)
}

// usageFilterBar narrows the page by provider, model, project, machine and
// CLI. Each chip's choices come from the rows the other filters accept, so
// choosing a provider immediately narrows the models offered beside it.
func (a *App) usageFilterBar(c *ui.Context, s *settingsState, view *usageView) {
	t := c.Theme()
	facets := view.facets
	ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
		a.usageFilterChip(c, s, "usage-provider", "供应商", facets.providers,
			&s.usageFilter.providers, providerLabel, nil)
		a.usageFilterChip(c, s, "usage-model", "模型", facets.models, &s.usageFilter.models,
			func(name string) string { return name },
			func(share usageShare) string { return providerLabel(share.Provider) })
		a.usageFilterChip(c, s, "usage-project", "工作区", facets.projects, &s.usageFilter.projects,
			func(name string) string { return name }, nil)
		a.usageFilterChip(c, s, "usage-machine", "机器", facets.machines, &s.usageFilter.machines,
			func(name string) string { return name }, nil)
		a.usageFilterChip(c, s, "usage-engine", "Agent", facets.engines, &s.usageFilter.engines,
			func(name string) string { return name }, nil)
		ui.Spacer(c)
		if !s.usageFilter.empty() {
			summary := fmt.Sprintf("筛选后 %s 次", usageCount(view.shown.Total.Calls))
			if view.shown.Costly {
				summary += " · " + usageUSD(view.shown.Total.CostUSD)
			}
			ui.Text(c, summary).FontSize(10.5).TextColor(t.TextMuted)
			clear := ui.Text(c, "清空").FontSize(10.5).TextColor(t.TextMuted).
				Padding(3, 6).Radius(5)
			if clear.Hovered() {
				clear.TextColor(t.Text).Background(tint(t.Text, 0.05))
			}
			if clear.Clicked() {
				s.usageFilter = usageFilter{}
				a.computeUsageView(s)
				if a.win != nil {
					a.win.Invalidate()
				}
			}
		}
	})
}

// usageFilterChip is one filter's trigger. Its panel stays open while values
// toggle, so choosing several models is one gesture.
func (a *App) usageFilterChip(c *ui.Context, s *settingsState, id, title string, options []usageShare,
	set *map[string]bool, label func(string) string, note func(usageShare) string) {
	text := title + " · 全部"
	if len(*set) == 1 {
		for name := range *set {
			text = title + " · " + label(name)
		}
	} else if len(*set) > 1 {
		text = fmt.Sprintf("%s · %d 项", title, len(*set))
	}
	spec := pickSpec{multi: true, search: len(options) > 8, min: 170, max: 300}
	choices := make([]pickOption, 0, len(options)+len(*set))
	listed := make(map[string]bool, len(options))
	for _, share := range options {
		listed[share.Name] = true
		pickNote := fmt.Sprintf("%s 次", usageCount(share.Calls))
		if note != nil {
			if prefix := note(share); prefix != "" {
				pickNote = prefix + " · " + pickNote
			}
		}
		choices = append(choices, pickOption{
			label: label(share.Name), value: share.Name, note: pickNote,
			tip: share.Name, checked: (*set)[share.Name],
		})
	}
	// Another filter can leave a chosen value out of this list. Keep it in the
	// panel so it can still be found and turned off here.
	hidden := make([]string, 0, len(*set))
	for name := range *set {
		if !listed[name] {
			hidden = append(hidden, name)
		}
	}
	sort.Strings(hidden)
	for _, name := range hidden {
		choices = append(choices, pickOption{
			label: label(name), value: name, note: "已选", tip: name, checked: true,
		})
	}
	spec.sections = []pickSection{{title: title, options: choices}}
	if len(*set) > 0 {
		spec.actions = []pickAction{{label: "清空" + title, run: func() {
			*set = nil
			a.computeUsageView(s)
			if a.win != nil {
				a.win.Invalidate()
			}
		}}}
	}
	a.pickChip(c, id, text, "筛选"+title, spec, func(value string) {
		a.toggleUsageFilter(s, set, value)
	})
}

// Available content after the settings navigation and page insets.
func usageWidth(c *ui.Context) float32 {
	width, _ := c.Size()
	pad := float32(34)
	if width < 900 {
		pad = 20
	}
	return min(1050, width-clampFloat32(width*.19, 156, 224)) - 2*pad
}

func usageCharts(c *ui.Context) ui.Element {
	if usageWidth(c) < 870 {
		return ui.Column(c).FillWidth().Gap(12)
	}
	return ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Start)
}

// usageKPIs is the summary row: what the window cost, how much it was used
// and where the tokens went.
func (a *App) usageKPIs(c *ui.Context, report usageReport) {
	t := c.Theme()
	total := report.Total
	days := float64(max(report.Days, 1))
	cost := usageUSD(total.CostUSD)
	costNote := fmt.Sprintf("平均每天 %s", usageUSD(total.CostUSD/days))
	if !report.Costly && !report.Priced {
		cost = "未定价"
		costNote = "没有找到价格表的模型"
	}
	hit := "—"
	if readable := total.Input + total.CacheRead; readable > 0 {
		hit = percentLabel(float64(total.CacheRead) / float64(readable))
	}
	cards := []struct{ label, value, note, exact string }{
		{"估算花费", cost, costNote, cost},
		{"调用", usageCount(total.Calls), fmt.Sprintf("平均每天 %s 次", groupDigits(fmt.Sprintf("%.1f", float64(total.Calls)/days))), usageCount(total.Calls)},
		{"输入", tokenCount(total.Input), "缓存命中 " + hit, usageCount(total.Input)},
		{"输出", tokenCount(total.Output), "输出 token", usageCount(total.Output)},
		{"缓存", tokenCount(total.CacheRead + total.CacheWrite), "读 " + tokenCount(total.CacheRead) + " · 写 " + tokenCount(total.CacheWrite), usageCount(total.CacheRead + total.CacheWrite)},
	}
	width := usageWidth(c)
	minCard := float32(132)
	for _, card := range cards {
		w, _ := c.MeasureText(0, ui.Span{Text: card.value, Size: 16, Weight: 700})
		minCard = max(minCard, w+28)
	}
	draw := func(start, end int) {
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Stretch).Children(func() {
			for _, card := range cards[start:end] {
				ui.Column(c).Basis(0).Grow(1).MinWidth(0).Gap(2).Padding(11, 12).Radius(9).Background(tint(t.Text, .03)).Children(func() {
					ui.Text(c, card.label).FontSize(11).TextColor(t.TextMuted)
					number := ui.Text(c, card.value).FontSize(16).FontWeight(700)
					if card.exact != "未定价" {
						if number.Tooltip(card.exact + " · 点击复制").Clicked() {
							c.WriteClipboard(strings.ReplaceAll(card.exact, ",", ""))
							c.Toast("已复制" + card.label)
						}
					}
					ui.Text(c, card.note).FontSize(10.5).TextColor(t.TextMuted).Tooltip(card.note)
				})
			}
		})
	}
	if width >= 5*minCard+40 {
		draw(0, 5)
	} else {
		ui.Column(c).FillWidth().Gap(10).Children(func() {
			if width < minCard*2+10 {
				draw(0, 1)
				draw(1, 2)
			} else {
				draw(0, 2)
			}
			draw(2, 5)
		})
	}
	if report.Total.Unpriced {
		var names []string
		for _, model := range report.Models {
			if model.Unpriced {
				names = append(names, model.Name)
			}
			if len(names) == 3 {
				break
			}
		}
		if len(names) > 0 {
			ui.Text(c, "部分模型没有价格表，花费只统计已定价的部分: "+strings.Join(names, ", ")).
				FontSize(10).TextColor(t.TextMuted).SingleLine()
		}
	}
}

// usageTrend draws the window over time: the total as one filled line, or
// one line per model. A one-day window is bucketed by hour, so 今天 shows the
// shape of the day instead of a single bar. Everything is money when the
// models have prices, and calls when none of them do.
func (a *App) usageTrend(c *ui.Context, s *settingsState, report usageReport) {
	t := c.Theme()
	labels := report.Buckets
	if len(labels) == 0 || len(report.Series) == 0 {
		return
	}
	band := chart.NewBand(labels...).Padding(0.28, 0.06)
	xs := make([]float32, len(labels))
	for i := range xs {
		xs[i] = band.At(i)
	}
	label := func(_ chart.Side, tick chart.Tick) {
		ui.Text(c, tick.Label).FontSize(9.5).TextColor(t.TextMuted).NoWrap()
	}
	unit := func(v float64) string {
		if report.Costly {
			return usageUSD(v)
		}
		return groupDigits(fmt.Sprintf("%.0f", v)) + " 次"
	}
	title, summary := "每日花费", usageUSD(report.Total.CostUSD)
	if len(labels) == 24 {
		title = "每小时花费"
	}
	if !report.Costly {
		title, summary = "每日调用", fmt.Sprintf("%s 次", usageCount(report.Total.Calls))
		if len(labels) == 24 {
			title = "每小时调用"
		}
	}
	ui.Column(c).FillWidth().Gap(10).Padding(14, 14, 10, 14).Radius(9).
		Background(tint(t.Text, 0.03)).Children(func() {
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Text(c, title).FontSize(12.5).FontWeight(600)
			ui.Spacer(c)
			choice := 0
			if s.usageByModel {
				choice = 1
			}
			a.lightTabs(c, &choice, "总量", "分模型")
			s.usageByModel = choice == 1
			ui.Text(c, "合计 "+summary).FontSize(10).TextColor(t.TextMuted)
		})
		// Read the mode after the switch: the frame that handles the click
		// then paints the chart in the mode it chose, not one frame later.
		byModel := s.usageByModel
		// The y scale follows the mode: the total's peak, or the tallest
		// single model when the lines are apart and each is read on its own.
		hi := 0.0
		if byModel {
			for _, series := range report.Series {
				for _, v := range series.Values {
					hi = max(hi, v)
				}
			}
		} else {
			for i := range labels {
				total := 0.0
				for _, series := range report.Series {
					total += series.Values[i]
				}
				hi = max(hi, total)
			}
		}
		if hi <= 0 {
			hi = 1
		}
		y := chart.NewLinear(0, hi).Nice(4)
		if report.Costly {
			y.Format = axisCost
		} else {
			y.Format = axisCount
		}
		yticks := y.Ticks(4)
		xticks := sparseTicks(band, labels, len(labels))
		totals := make([]float64, len(labels))
		totalYs := make([]float32, len(labels))
		for i := range labels {
			for _, series := range report.Series {
				totals[i] += series.Values[i]
			}
			totalYs[i] = y.At(totals[i])
		}
		chart.Plot(c, chart.Axes{Left: yticks, Bottom: xticks, Label: label}, func(area ui.Element) {
			area.Draw(func(p *ui.Painter, r ui.Rect) {
				for _, tick := range yticks {
					line := chart.Y(r, y.At(tick.Value))
					p.Line(r.X, line, r.X+r.W, line, 1, t.Border)
				}
				if byModel {
					for i, series := range report.Series {
						ys := make([]float32, len(series.Values))
						for j, v := range series.Values {
							ys[j] = y.At(v)
						}
						p.StrokePath(chart.Line(r, xs, ys, chart.CurveMonotone), 2,
							usagePalette[i%len(usagePalette)])
					}
					return
				}
				p.FillPath(chart.Area(r, xs, nil, totalYs, chart.CurveMonotone),
					tint(usagePalette[0], 0.14))
				p.StrokePath(chart.Line(r, xs, totalYs, chart.CurveMonotone), 2, usagePalette[0])
			})
			if byModel {
				for i, series := range report.Series {
					for j, v := range series.Values {
						if v <= 0 {
							continue
						}
						chart.Point(c, xs[j], y.At(v), 7, 7).Radius(3.5).
							Background(usagePalette[i%len(usagePalette)]).
							Tooltip(fmt.Sprintf("%s · %s\n%s", labels[j], series.Name, unit(v)))
					}
				}
				return
			}
			for j := range labels {
				if totals[j] <= 0 {
					continue
				}
				chart.Point(c, xs[j], totalYs[j], 8, 8).Radius(4).
					Background(usagePalette[0]).
					Tooltip(fmt.Sprintf("%s\n合计 %s", labels[j], unit(totals[j])))
			}
		}).Height(196).Gap(5)
		ui.Row(c).FillWidth().Gap(14).AlignItems(ui.Center).Children(func() {
			for i, series := range report.Series {
				ui.Row(c).Basis(0).Grow(1).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Box(c).Size(8, 8).Shrink(0).Radius(2).
						Background(usagePalette[i%len(usagePalette)])
					ui.Text(c, series.Name).FontSize(10).TextColor(t.TextMuted).Grow(1).
						SingleLine().Tooltip(series.Name)
				})
			}
		})
	})
}

// usageDonut is a ring with its legend beside it: the name, its part of the
// whole, and its own number. A track behind the slices keeps the ring
// readable when a slice is tiny.
func usageDonut(c *ui.Context, title, note string, shares []usageShare, values []float64,
	format func(usageShare) string, label func(usageShare) string,
	active map[string]bool, toggle func(string)) {
	t := c.Theme()
	card := ui.Column(c).Gap(10).Padding(14).Radius(9)
	if usageWidth(c) < 870 {
		card.FillWidth()
	} else {
		card.Grow(1).Basis(0)
	}
	card.Children(func() {
		ui.Column(c).Gap(1).Children(func() {
			ui.Text(c, title).FontSize(12.5).FontWeight(600)
			ui.Text(c, note).FontSize(10).TextColor(t.TextMuted).SingleLine().Tooltip(note)
		})
		ui.Row(c).FillWidth().Gap(14).AlignItems(ui.Center).Children(func() {
			slices := chart.Pie(values, 0.015)
			ui.Box(c).Size(112, 112).Shrink(0).Draw(func(p *ui.Painter, r ui.Rect) {
				cx, cy := r.X+r.W/2, r.Y+r.H/2
				outer := min(r.W, r.H) / 2
				p.FillPath(chart.Sector(cx, cy, outer*0.62, outer,
					chart.Slice{Start: 0, End: 2 * math.Pi}), tint(t.Text, 0.05))
				for i, slice := range slices {
					p.FillPath(chart.Sector(cx, cy, outer*0.62, outer, slice),
						usagePalette[i%len(usagePalette)])
				}
			})
			ui.Column(c).Grow(1).Gap(7).Children(func() {
				for i, share := range shares {
					name := share.Name
					if label != nil {
						name = label(share)
					}
					row := ui.Row(c).FillWidth().Gap(7).AlignItems(ui.Center).
						Padding(1, 3).Radius(5)
					if active[share.Name] {
						row.Background(tint(t.Text, 0.06))
					}
					// 其他 is a fold of several values, not one that can be
					// toggled; the legend still shows it without a pointer.
					if toggle != nil && share.Name != "其他" {
						if row.Hovered() {
							row.Background(tint(t.Text, 0.04))
						}
						if row.Clicked() {
							toggle(share.Name)
						}
					}
					row.Children(func() {
						ui.Box(c).Size(8, 8).Shrink(0).Radius(2).
							Background(usagePalette[i%len(usagePalette)])
						ui.Text(c, name).FontSize(11).Grow(1).MinWidth(0).SingleLine().TruncateMiddle().Tooltip(share.Name)
						ui.Text(c, percentLabel(share.Share)).FontSize(10.5).
							TextColor(t.TextMuted).Width(46)
						ui.Text(c, format(share)).FontSize(11).FontWeight(600).Shrink(0).SingleLine()
					})
				}
			})
		})
	})
}

// usageTable is the detail behind the charts: each model in each project on
// each machine by each CLI, with its share of the window. The groups are
// already filtered and named as reported by the page's one computation.
func (a *App) usageTable(c *ui.Context, report usageReport, groups []usageGroup) {
	t := c.Theme()
	value := func(g usageGroup) float64 { return g.CostUSD }
	total := report.Total.CostUSD
	if !report.Costly {
		value = func(g usageGroup) float64 { return float64(g.Calls) }
		total = float64(report.Total.Calls)
		sort.SliceStable(groups, func(i, j int) bool { return groups[i].Calls > groups[j].Calls })
	}
	ui.Column(c).FillWidth().Gap(0).Children(func() {
		ui.Text(c, "模型明细").FontSize(12.5).FontWeight(600).Padding(0, 0, 4, 0)
		compact := usageWidth(c) < 890
		if !compact {
			for _, g := range groups {
				if len(usageCount(g.Calls)) > 7 || len(usageUSD(g.CostUSD)) > 10 {
					compact = true
					break
				}
			}
		}
		if !compact {
			ui.Row(c).FillWidth().Gap(10).Padding(0, 12, 6, 12).Children(func() {
				ui.Text(c, "模型").FontSize(10).TextColor(t.TextMuted).Grow(1)
				ui.Text(c, "工作区").FontSize(10).TextColor(t.TextMuted).Width(100)
				ui.Text(c, "Agent").FontSize(10).TextColor(t.TextMuted).Width(76)
				ui.Text(c, "机器").FontSize(10).TextColor(t.TextMuted).Width(92)
				ui.Text(c, "调用").FontSize(10).TextColor(t.TextMuted).Width(50)
				ui.Text(c, "输入").FontSize(10).TextColor(t.TextMuted).Width(58)
				ui.Text(c, "输出").FontSize(10).TextColor(t.TextMuted).Width(58)
				ui.Text(c, "缓存").FontSize(10).TextColor(t.TextMuted).Width(58)
				ui.Text(c, "估算").FontSize(10).TextColor(t.TextMuted).Width(76)
				ui.Text(c, "占比").FontSize(10).TextColor(t.TextMuted).Width(50)
			})
		}
		for _, g := range groups {
			g := g
			share := 0.0
			if total > 0 {
				share = value(g) / total
			}
			cost := usageUSD(g.CostUSD)
			if g.Unpriced && g.CostUSD <= 0 {
				cost = "未定价"
			}
			if compact {
				ui.Column(c).FillWidth().Gap(4).Padding(9, 8).Children(func() {
					ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, g.Model).Grow(1).MinWidth(0).SingleLine().TruncateMiddle().Tooltip(g.Model).FontSize(12).FontWeight(600)
						ui.Text(c, cost).FontWeight(600).FontSize(12).Shrink(0)
						ui.Text(c, percentLabel(share)).FontSize(11).TextColor(t.TextMuted).Shrink(0)
					})
					meta := g.Project + " · " + g.Engine + " · " + g.Machine
					ui.Text(c, meta).SingleLine().TruncateMiddle().FillWidth().Tooltip(meta).FontSize(11).TextColor(t.TextMuted)
					ui.Row(c).Wrap().FillWidth().Gap(12).Children(func() {
						for _, value := range []string{fmt.Sprintf("%s 次调用", usageCount(g.Calls)), "输入 " + tokenCount(g.Input), "输出 " + tokenCount(g.Output), "缓存 " + tokenCount(g.CacheRead+g.CacheWrite)} {
							ui.Text(c, value).SingleLine().FontSize(11)
						}
					})
				})
				ui.Divider(c)
				continue
			}
			row := ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Padding(7, 12).Radius(7)
			if row.Hovered() {
				row.Background(tint(t.Text, 0.03))
			}
			row.Children(func() {
				tip := g.Model
				// A gateway-prefixed id already names its route; the vendor
				// label adds something only for the ids that do not.
				if g.Provider != "" && usageVendor(g.Model) == "" {
					tip += " · " + providerLabel(g.Provider)
				}
				ui.Text(c, g.Model).FontSize(12).Grow(1).SingleLine().Tooltip(tip)
				ui.Text(c, g.Project).FontSize(11).TextColor(t.TextMuted).Width(100).
					SingleLine().Tooltip(g.Project)
				ui.Text(c, g.Engine).FontSize(11).TextColor(t.TextMuted).Width(76).SingleLine().Tooltip(g.Engine)
				ui.Text(c, g.Machine).FontSize(11).TextColor(t.TextMuted).Width(92).SingleLine().TruncateMiddle().Tooltip(g.Machine)
				ui.Text(c, usageCount(g.Calls)).FontSize(11).Width(50)
				ui.Text(c, tokenCount(g.Input)).FontSize(11).TextColor(t.TextMuted).Width(58)
				ui.Text(c, tokenCount(g.Output)).FontSize(11).TextColor(t.TextMuted).Width(58)
				ui.Text(c, tokenCount(g.CacheRead+g.CacheWrite)).FontSize(11).
					TextColor(t.TextMuted).Width(58)
				ui.Text(c, cost).FontSize(11.5).FontWeight(600).Width(76)
				ui.Text(c, percentLabel(share)).FontSize(11).TextColor(t.TextMuted).Width(50)
			})
		}
	})
}

func (r usageAliasRow) label() string {
	switch {
	case r.Target != "":
		return r.Target
	case r.Auto != "":
		return "自动 · " + r.Auto
	}
	return "未定价"
}

func (r usageAliasRow) note() string {
	if vendor := usageVendor(r.Reported); vendor != "" {
		return "经由 " + providerLabel(vendor)
	}
	return "价格表未收录"
}

// usageMappableIDs lists the reported ids a mapping can help: a gateway's
// own spelling, or an id without a price row. A bare id the price sheet
// already knows needs no mapping and stays out. Ids the user has mapped are
// kept even when this window has no rows for them, so a mapping can be
// reviewed or removed later.
func usageMappableIDs(rows []model.UsageRow, alias map[string]string) []usageAliasRow {
	seen := map[string]bool{}
	ids := make([]string, 0, len(alias))
	for _, row := range rows {
		id := row.Model
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if usageVendor(id) == "" {
			if _, priced := pricing.PriceForModel(id); priced {
				continue
			}
		}
		ids = append(ids, id)
	}
	for id := range alias {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		vi, vj := usageVendor(ids[i]), usageVendor(ids[j])
		if vi != vj {
			return vi < vj
		}
		return ids[i] < ids[j]
	})
	out := make([]usageAliasRow, 0, len(ids))
	for _, id := range ids {
		entry := usageAliasRow{Reported: id, Target: alias[id]}
		if rates, ok := pricing.PriceForModel(id); ok {
			entry.Auto = rates.Model
		}
		out = append(out, entry)
	}
	return out
}

// usageAliasSpec offers automatic pricing and every model on the price sheet,
// grouped by the provider selling it, so a gateway's model is found the same
// way the charts name it.
func usageAliasSpec(current string) pickSpec {
	sections := []pickSection{{title: "自动", options: []pickOption{{
		label: "按上报名称定价", value: "", checked: current == "",
	}}}}
	byProvider := map[string][]pickOption{}
	var providers []string
	for _, rates := range pricing.List() {
		if _, ok := byProvider[rates.Provider]; !ok {
			providers = append(providers, rates.Provider)
		}
		byProvider[rates.Provider] = append(byProvider[rates.Provider], pickOption{
			label: rates.Model, value: rates.Model, checked: rates.Model == current,
		})
	}
	for _, provider := range providers {
		sections = append(sections, pickSection{
			title: providerLabel(provider), options: byProvider[provider],
		})
	}
	return pickSpec{search: true, placeholder: "搜索模型", min: 240, max: 340, sections: sections}
}

// setUsageAlias applies a mapping at once and saves it for the next launch.
// The page redraws from the rows it already holds; only the preference write
// is asynchronous.
func (a *App) setUsageAlias(s *settingsState, reported, target string) {
	if s.usageAlias == nil {
		s.usageAlias = map[string]string{}
	}
	if target == "" {
		delete(s.usageAlias, reported)
	} else {
		s.usageAlias[reported] = target
	}
	s.usageMapErr = ""
	a.computeUsageView(s)
	src, ok := a.src.(usageAliasSource)
	if !ok {
		if a.win != nil {
			a.win.Invalidate()
		}
		return
	}
	go func() {
		err := src.SetUsageAlias(context.Background(), reported, target)
		a.onMain(func() {
			if a.settings != s {
				return
			}
			if err != nil {
				s.usageMapErr = "保存映射失败: " + err.Error()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// usageProviderMap lets the user say which model a gateway's id really is.
// Gateways resell models under names the price sheet cannot know, and only
// the user can match one to the row it should be billed at.
func (a *App) usageProviderMap(c *ui.Context, s *settingsState) {
	t := c.Theme()
	entries := usageMappableIDs(s.usage, s.usageAlias)
	if len(entries) == 0 && s.usageMapErr == "" {
		return
	}
	ui.Column(c).FillWidth().Gap(6).Padding(12, 14).Radius(9).
		Background(tint(t.Text, 0.03)).Children(func() {
		header := ui.Row(c).FillWidth().Gap(7).AlignItems(ui.Center)
		header.Children(func() {
			arrow := chevronRightMark
			if s.usageMapOpen {
				arrow = chevronDownMark
			}
			ui.Icon(c, arrow).Size(9, 9).TextColor(t.TextMuted)
			ui.Text(c, "供应商模型映射").FontSize(12.5).FontWeight(600)
			ui.Text(c, fmt.Sprintf("%d 个模型", len(entries))).FontSize(10.5).
				TextColor(t.TextMuted)
			ui.Spacer(c)
			ui.Text(c, "网关上报的模型按价格表里的模型计价").FontSize(10).
				TextColor(t.TextMuted).SingleLine()
		})
		if header.Clicked() {
			s.usageMapOpen = !s.usageMapOpen
		}
		if !s.usageMapOpen {
			return
		}
		if s.usageMapErr != "" {
			ui.Text(c, s.usageMapErr).FontSize(10.5).TextColor(t.Danger).
				SingleLine().Tooltip(s.usageMapErr)
		}
		for _, entry := range entries {
			entry := entry
			tip := entry.Reported
			if entry.Target != "" {
				tip += " → " + entry.Target
			}
			ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Column(c).Grow(1).Gap(1).Children(func() {
					ui.Text(c, entry.Reported).FontSize(11.5).SingleLine().
						Tooltip(entry.Reported)
					ui.Text(c, entry.note()).FontSize(9.5).TextColor(t.TextMuted).
						SingleLine()
				})
				a.pickChip(c, "usage-alias:"+entry.Reported, entry.label(), tip,
					usageAliasSpec(entry.Target), func(target string) {
						a.setUsageAlias(s, entry.Reported, target)
					})
			})
		}
		ui.Text(c, "映射只改变这个窗口的统计，不会改写会话记录。").
			FontSize(9.5).TextColor(t.TextMuted)
	})
}
