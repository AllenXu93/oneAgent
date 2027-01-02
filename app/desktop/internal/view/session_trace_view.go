package view

import (
	"cmp"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func (a *App) traceSwitch(c *ui.Context, width float32) {
	if !a.tabsAvailable() || completionOnly(a.detail.Session) {
		return
	}
	s, ok := a.listedSession(a.selected)
	if !ok {
		return
	}
	index := 0
	if a.tracePane != nil {
		index = 1
	}
	if width >= 720 {
		if !ui.Segmented(c, &index, "对话", "轨迹").Height(26).FontSize(11).Shrink(0).Changed() {
			return
		}
	} else {
		if !ui.Button(c, []string{"轨迹", "对话"}[index]).Padding(4, 7).FontSize(11).Shrink(0).Clicked() {
			return
		}
	}
	if a.tracePane != nil {
		a.closeTrace()
	} else {
		a.tracePane = &sessionTrace{session: s, expanded: -1}
		a.loadTrace(a.tracePane, 0)
	}
	a.invalidate()
}

func (a *App) traceView(c *ui.Context, tr *sessionTrace) {
	t := c.Theme()
	width := a.mainPaneWidth(c)
	ui.Column(c).FillWidth().Grow(1).MinHeight(0).Children(func() {
		ui.Row(c).FillWidth().Padding(9, 14).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
			stats := fmt.Sprintf("%d 轮  ·  %d 次工具调用", tr.turns, tr.calls)
			if tr.last.After(tr.first) && width > 590 {
				stats += "  ·  跨度 " + durationLabel(tr.last.Sub(tr.first))
			}
			if tr.before > 0 {
				stats = "已加载 " + stats
			}
			ui.Text(c, stats).SingleLine().FontSize(12).TextColor(t.TextMuted).Tooltip("按已加载事件统计，跨度包含轮次间隔")
			ui.Spacer(c)
			if tr.before > 0 && ui.Button(c, "加载更早").FontSize(11).Padding(4, 8).Disabled(tr.cancel != nil).Clicked() {
				a.loadTrace(tr, tr.before)
			}
			old := tr.query
			ui.SearchField(c, &tr.query).Label("搜索轨迹").Placeholder("搜索轨迹").Width(min(210, width*.4)).Height(28).FontSize(12)
			if tr.query != old {
				tr.filter()
			}
			if tr.cancel != nil {
				ui.Spinner(c)
			} else if tr.changed {
				if ui.Button(c, "刷新轨迹").Padding(4, 8).FontSize(11).Tooltip("有新的会话记录，重新加载最近事件").Clicked() {
					a.loadTrace(tr, 0)
				}
			} else if a.headerGlyph(c, refreshMark, "刷新轨迹", t.TextMuted, false).Clicked() {
				a.loadTrace(tr, 0)
			}
		})
		ui.Divider(c)
		if tr.err != "" {
			ui.Text(c, tr.err).FontSize(12).TextColor(t.Danger).Padding(6, 14)
		}
		if len(tr.matches) == 0 {
			label := "暂无轨迹记录"
			if tr.cancel != nil {
				label = "正在读取轨迹…"
			} else if tr.err != "" {
				label = ""
			} else if len(tr.rows) > 0 {
				label = "已加载的记录中没有匹配项"
			}
			ui.Column(c).Grow(1).FillWidth().Center().Children(func() { ui.Text(c, label).FontSize(13).TextColor(t.TextMuted) })
			return
		}
		tr.overview(c, width)
		ui.Divider(c)
		ui.List(c, &tr.list, len(tr.matches), func(pos int) {
			a.traceEventRow(c, tr, pos, width)
		}).Grow(1).MinHeight(0).FillWidth()
		ui.Divider(c)
		ui.Row(c).FillWidth().Padding(6, 14).AlignItems(ui.Center).Gap(10).Children(func() {
			label := fmt.Sprintf("%d 条事件", len(tr.rows))
			if tr.query != "" {
				label = fmt.Sprintf("匹配 %d / %d", len(tr.matches), len(tr.rows))
			}
			ui.Text(c, label).FontSize(11).TextColor(t.TextMuted)
			ui.Spacer(c)
			if tr.cost.Input+tr.cost.Output+tr.cost.CacheRead+tr.cost.CacheWrite > 0 {
				ui.Text(c, tokenLine(tr.cost)).SingleLine().MinWidth(0).Shrink(1).FontSize(11).TextColor(t.TextMuted).Tooltip("已加载事件中的 Token 用量")
			}
		})
	})
}

func (r traceRow) ink(t *ui.Theme) ui.Color {
	if r.failed {
		return t.Danger
	}
	switch r.lane {
	case traceTools:
		return t.Success
	case traceModel:
		return ui.Hex("#9870D2")
	}
	if r.role == "系统" {
		return t.TextMuted
	}
	return ui.Hex("#5287E3")
}

// Equal intervals represent event order, not inferred model latencies. Bound
// the number of interactive elements even after paging through a long log.
func (tr *sessionTrace) overview(c *ui.Context, width float32) {
	n := len(tr.matches)
	slots := min(n, max(1, int(width-76)/7))
	ui.Column(c).FillWidth().Padding(7, 14).Gap(2).Children(func() {
		for lane, name := range []string{"输入", "模型", "工具"} {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Height(16).Gap(2).Children(func() {
				ui.Text(c, name).Width(36).FontSize(11).TextColor(c.Theme().TextMuted)
				for j := 0; j < slots; j++ {
					lo, hi := j*n/slots, (j+1)*n/slots
					pos := -1
					for k := lo; k < hi; k++ {
						r := tr.rows[tr.matches[k]]
						if r.lane == lane && (pos < 0 || r.failed || tr.matches[k] == tr.expanded) {
							pos = k
							if tr.matches[k] == tr.expanded {
								break
							}
						}
					}
					if pos < 0 {
						ui.Row(c).Grow(1).Basis(0).Height(2).Background(tint(c.Theme().TextMuted, .08))
						continue
					}
					i := tr.matches[pos]
					r := tr.rows[i]
					label := fmt.Sprintf("事件 %d · 第 %d 轮 · %s", i+1, r.turn, r.role)
					b := ui.ButtonBase(c).Role(ui.RoleButton).Label(label).Tooltip(label + "  " + r.tool + " " + r.preview).Grow(1).Basis(0).MinWidth(0).Height(8).Radius(2)
					ink := r.ink(c.Theme())
					if b.Hovered() || tr.expanded == i {
						b.Height(13)
					} else {
						ink = tint(ink, .73)
					}
					if b.Background(ink).Clicked() {
						tr.expanded, tr.limit = i, 3000
						tr.list.ScrollTo(pos, ui.Start)
					}
				}
			})
		}
	})
}

func tracePrefix(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

func tracePreview(text string) string {
	s := tracePrefix(text, 250)
	if len(s) < len(text) {
		s += "…"
	}
	return strings.Join(strings.Fields(s), " ")
}

func (a *App) traceEventRow(c *ui.Context, tr *sessionTrace, pos int, width float32) {
	i := tr.matches[pos]
	e, r := tr.events[i], tr.rows[i]
	t := c.Theme()
	active := tr.expanded == i
	ink := r.ink(t)
	label := fmt.Sprintf("事件 %d · %s", i+1, r.role)
	b := ui.ButtonBase(c).Role(ui.RoleButton).Label(label).FillWidth().Padding(0, 14).Height(34).Gap(10).AlignItems(ui.Center)
	if active {
		b.Background(tint(ink, .09))
	} else if b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	b.Children(func() {
		turn := ""
		if pos == 0 || tr.rows[tr.matches[pos-1]].turn != r.turn {
			turn = fmt.Sprintf("#%d", r.turn)
		}
		ui.Text(c, turn).Width(42).FontSize(11).TextColor(t.TextMuted).SingleLine()
		ui.Text(c, r.role).Width(52).FontSize(11).FontWeight(600).TextColor(ink).TextAlign(ui.Center).Background(tint(ink, .11)).Padding(3, 0).Radius(5)
		summary := cmp.Or(tr.excerpts[i], r.preview)
		if r.tool != "" && summary != r.tool && !strings.HasPrefix(summary, r.tool+" ") {
			summary = r.tool + "   " + summary
		}
		ui.Text(c, summary).Grow(1).Basis(0).MinWidth(0).SingleLine().FontSize(12.5)
		if r.duration != "" && width > 550 {
			ui.Text(c, r.duration).FontSize(11).TextColor(t.TextMuted)
		}
		if !e.Time.IsZero() && width > 430 {
			ui.Text(c, e.Time.Local().Format("15:04:05")).Tooltip(e.Time.Local().Format("2006-01-02 15:04:05.000")).FontSize(11).TextColor(t.TextMuted)
		}
	})
	if b.Clicked() {
		if active {
			tr.expanded = -1
		} else {
			tr.expanded, tr.limit = i, 3000
		}
	}
	if tr.expanded == i {
		ui.Column(c).FillWidth().Padding(8, 16, 12, 20).Gap(6).Background(tint(ink, .045)).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
				meta := strings.TrimSpace(r.tool + "  " + e.CallID + "  " + r.duration)
				ui.Text(c, meta).SingleLine().MinWidth(0).Grow(1).Basis(0).FontSize(11).TextColor(t.TextMuted).Tooltip(meta)
				a.copyIcon(c, r.body, "复制事件内容")
				if e.TurnID != "" && ui.Button(c, "定位到对话").Padding(4, 8).FontSize(11).Clicked() {
					a.openMessageHit(messageHit{key: tr.session.Key, turn: e.TurnID, user: e.Type == engine.TypeUser})
				}
			})
			body := tracePrefix(r.body, tr.limit)
			ui.Text(c, body).Selectable().FillWidth().FontSize(12.5)
			if len(body) < len(r.body) && ui.Button(c, "显示更多").FontSize(11).Clicked() {
				tr.limit += 3000
			}
		})
	}
	ui.Divider(c)
}
