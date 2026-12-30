package view

import (
	"fmt"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

// Local subscriptions stay separate from the active conversation, which can
// belong to another machine. Remote reads remain explicit in Agent settings.
func (a *App) quotaBar(c *ui.Context) {
	t := c.Theme()
	now := time.Now()
	q := a.settingsQuotas[""]
	if a.quotaRefreshCtx != nil && c.WindowActive() {
		q = a.settingsQuotaFor("")
		c.After(time.Minute - now.Sub(now.Truncate(time.Minute)))
	}
	if q == nil {
		q = &settingsQuotas{}
	}
	ui.Divider(c)
	ui.Row(c).FillWidth().Height(27).Shrink(0).Padding(0, 9).Gap(4).Background(t.Background).AlignItems(ui.Center).Children(func() {
		anchor := ui.Row(c).Role(ui.RoleButton).Label("本机订阅用量").Height(23).Radius(5).Padding(0, 6).Gap(14).AlignItems(ui.Center)
		if anchor.Hovered() || a.quotaOpen {
			anchor.Background(t.SurfaceHover)
		}
		anchor.Children(func() {
			ui.Text(c, "已用").FontSize(11).TextColor(t.TextMuted)
			width, _ := c.Size()
			room := width - 114
			shown, hidden := 0, 0
			for _, r := range q.reports {
				if !r.loading && !r.quota.Supported && r.err == "" && r.quota.Error == "" {
					continue
				}
				label, peak := quotaSummary(r, now)
				if q.err != "" || r.stale {
					label += " · 旧"
				}
				w, _ := c.MeasureText(0, ui.Span{Text: label, Size: 11})
				if w+92 > room && peak != nil {
					label = fmt.Sprintf("%s %.0f%%", quotaWindowLabel(peak.Name), peak.UsedPercent)
					if q.err != "" || r.stale {
						label += " · 旧"
					}
					w, _ = c.MeasureText(0, ui.Span{Text: label, Size: 11})
				}
				if w+92 > room {
					hidden++
					continue
				}
				room -= w + 92
				shown++
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					engineAvatar(c, r.engine, 14)
					if peak != nil {
						quotaMeter(c, peak.UsedPercent, 46)
					}
					text := ui.Text(c, label).SingleLine().FontSize(11)
					if peak == nil || r.stale || q.err != "" {
						text.TextColor(t.TextMuted)
					}
				})
			}
			if hidden > 0 {
				ui.Text(c, fmt.Sprintf("+%d", hidden)).FontSize(11).TextColor(t.TextMuted)
			}
			if shown+hidden == 0 {
				label := "暂无订阅额度"
				switch {
				case q.loading:
					label = "正在读取额度…"
				case q.err != "":
					label = "额度读取失败"
				case q.checked.IsZero():
					label = "订阅额度"
				}
				ui.Text(c, label).FontSize(11).TextColor(t.TextMuted)
			}
		})
		if anchor.Clicked() {
			a.quotaOpen = !a.quotaOpen
			if a.quotaOpen {
				a.quota = nil
				q = a.settingsQuotaFor("")
			}
		}
		a.quotaRefreshButton(c, q)
		ui.PopoverBase(c, anchor, &a.quotaOpen, func(panel ui.Element) {
			_, height := c.Size()
			panel.Width(422).Margin(6, 0).Radius(13).Background(t.Surface).Border(1, t.Border).
				Shadow(0, 6, 22, 0, ui.RGBA(0, 0, 0, 0.14))
			panel.Children(func() {
				ui.Row(c).FillWidth().Padding(10, 14).Gap(7).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "使用量").FontSize(13).FontWeight(650)
					ui.Text(c, "本机 · 所有智能体").FontSize(11).TextColor(t.TextMuted)
					ui.Spacer(c)
					if !q.checked.IsZero() {
						ui.Text(c, q.checked.Format("15:04")+" 更新").FontSize(10.5).TextColor(t.TextMuted)
					}
					a.quotaRefreshButton(c, q)
				})
				ui.Divider(c)
				ui.Scroll(c).FillWidth().MaxHeight(min(416, height-175)).Children(func() {
					ui.Column(c).FillWidth().Padding(4, 14).Children(func() {
						switch {
						case q.err != "":
							ui.Text(c, "读取失败 · "+q.err).FontSize(11).TextColor(t.Danger).MaxLines(2).Tooltip(q.err)
						case len(q.reports) == 0 && q.loading:
							ui.Text(c, "正在读取额度…").FontSize(11).TextColor(t.TextMuted).Padding(12, 0)
						case len(q.reports) == 0:
							ui.Text(c, "未检测到已安装的智能体").FontSize(11).TextColor(t.TextMuted).Padding(12, 0)
						}
						for _, r := range q.reports {
							quotaAgentRow(c, r, now)
						}
					})
				})
				ui.Divider(c)
				a.quotaLink(c, "使用详情与历史", settingsUsageTab)
				a.quotaLink(c, "管理智能体与远程额度", settingsAgentsTab)
			})
		})
	})
}

func (a *App) quotaRefreshButton(c *ui.Context, q *settingsQuotas) {
	if q.loading {
		ui.Spinner(c).Size(14, 14).Label("正在刷新额度")
		return
	}
	btn := ui.ButtonBase(c).Label("刷新本机额度").Tooltip("刷新本机额度").Size(22, 22).Radius(5).Center()
	if btn.Hovered() {
		btn.Background(c.Theme().SurfaceHover)
	}
	btn.Children(func() { ui.Icon(c, refreshMark).Size(13, 13).TextColor(c.Theme().TextMuted) })
	if btn.Clicked() {
		a.loadSettingsQuotas("")
	}
}

func (a *App) quotaLink(c *ui.Context, label string, tab int) {
	t := c.Theme()
	row := ui.Row(c).Role(ui.RoleButton).FillWidth().Padding(9, 14).AlignItems(ui.Center).Radius(8)
	if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Text(c, label).FontSize(12)
		ui.Spacer(c)
		ui.Text(c, "›").FontSize(15).TextColor(t.TextMuted)
	})
	if row.Clicked() {
		a.quotaOpen = false
		if a.settings == nil {
			a.openSettings()
		}
		a.settings.tab = tab
	}
}

func quotaAgentRow(c *ui.Context, r *settingsQuotaReport, now time.Time) {
	t := c.Theme()
	ui.Row(c).FillWidth().Gap(10).Padding(10, 0).AlignItems(ui.Start).Children(func() {
		engineAvatar(c, r.engine, 19)
		ui.Column(c).Grow(1).MinWidth(0).Gap(6).Children(func() {
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, engineLabel(r.engine)).FontSize(12.5).FontWeight(600)
				if plan := strings.TrimSpace(r.quota.Plan); plan != "" {
					ui.Text(c, "· "+plan).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
				}
				ui.Spacer(c)
				if r.stale {
					ui.Text(c, "刷新失败 · 沿用 "+r.lastSuccess.Format("15:04")).FontSize(10.5).TextColor(t.TextMuted)
				} else if status := quotaStatus(r); status != "" {
					ui.Text(c, status).FontSize(11).TextColor(t.TextMuted).SingleLine().Tooltip(r.err + r.quota.Error)
				}
			})
			for _, w := range r.quota.Windows {
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, quotaWindowLabel(w.Name)).Width(93).SingleLine().FontSize(11).TextColor(t.TextMuted).Tooltip(w.Name)
					if w.Disabled {
						ui.Text(c, "未启用").FontSize(11).TextColor(t.TextMuted)
						return
					}
					quotaMeter(c, w.UsedPercent, 73)
					ui.Text(c, fmt.Sprintf("%.0f%%", w.UsedPercent)).FontSize(11).FontWeight(500)
					ui.Spacer(c)
					if when := quotaCountdown(w, now); when != "" {
						ui.Text(c, when).FontSize(10.5).SingleLine().TextColor(t.TextMuted).Tooltip(quotaReset(w))
					}
				})
			}
		})
	})
}

func quotaMeter(c *ui.Context, used float64, width float32) {
	t := c.Theme()
	color := tint(t.Text, 0.56)
	if used >= 90 {
		color = t.Danger
	}
	ui.Row(c).Size(width, 5).Shrink(0).Radius(3).Background(tint(t.Text, 0.13)).Children(func() {
		if used > 0 {
			ui.Row(c).Size(max(1, width*float32(min(used, 100))/100), 5).Radius(3).Background(color)
		}
	})
}

func quotaStatus(r *settingsQuotaReport) string {
	switch {
	case r.loading:
		return "读取中…"
	case r.err != "" || r.quota.Error != "":
		return "读取失败"
	case !r.quota.Supported:
		return "暂不支持"
	case len(r.quota.Windows) == 0:
		return "无订阅额度"
	}
	return ""
}

func quotaSummary(r *settingsQuotaReport, now time.Time) (string, *engine.UsageWindow) {
	if status := quotaStatus(r); status != "" {
		return status, nil
	}
	var parts []string
	var peak *engine.UsageWindow
	for i := range r.quota.Windows {
		w := &r.quota.Windows[i]
		if w.Disabled {
			continue
		}
		if peak == nil || w.UsedPercent > peak.UsedPercent {
			peak = w
		}
		parts = append(parts, fmt.Sprintf("%s %.0f%%", quotaWindowLabel(w.Name), w.UsedPercent))
	}
	if peak == nil {
		return "未启用", nil
	}
	if len(parts) == 1 && !peak.ResetsAt.IsZero() {
		parts = append(parts, strings.TrimSuffix(quotaCountdown(*peak, now), "后重置"))
	}
	return strings.Join(parts, " · "), peak
}

func quotaWindowLabel(name string) string {
	group, window, ok := strings.Cut(name, " · ")
	if !ok {
		group, window = "", name
	}
	switch group {
	case "Gemini Models":
		group = "Gemini"
	case "Claude and GPT models":
		group = "Claude/GPT"
	}
	switch window {
	case "Five Hour Limit", "Current session":
		window = "5h"
	case "Weekly Limit", "Current week (all models)":
		window = "周"
	}
	return strings.TrimSpace(group + " " + window)
}

func quotaCountdown(w engine.UsageWindow, now time.Time) string {
	if w.ResetsAt.IsZero() {
		return strings.TrimSpace(w.Resets)
	}
	d := w.ResetsAt.Sub(now)
	if d <= 0 {
		return "待刷新"
	}
	if d >= 24*time.Hour {
		return fmt.Sprintf("%d天 %d小时后重置", int(d.Hours())/24, int(d.Hours())%24)
	}
	minutes := int((d + time.Minute - 1) / time.Minute)
	if minutes >= 60 {
		return fmt.Sprintf("%d小时 %d分钟后重置", minutes/60, minutes%60)
	}
	return fmt.Sprintf("%d分钟后重置", minutes)
}
