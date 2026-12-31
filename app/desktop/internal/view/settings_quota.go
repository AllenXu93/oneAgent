package view

import (
	"context"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const settingsQuotaRefreshInterval = 5 * time.Minute

type settingsQuotas struct {
	loading     bool
	checked     time.Time
	lastSuccess time.Time
	reports     []*settingsQuotaReport
	err         string
	stale       bool
}

type settingsQuotaReport struct {
	quotaTip
	lastSuccess time.Time
	stale       bool
}

// The footer and settings share reads. Cancel all outstanding CLI calls on close.
func (a *App) startSettingsQuotas(win *mygo.Window) {
	if _, ok := a.src.(quotaSource); !ok {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.quotaRefreshCtx = ctx
	win.OnClosed(cancel)
}

// settingsQuotaFor returns a machine's quota, reading it the first time the
// section draws and again once the cached answer is older than the refresh
// interval.
func (a *App) settingsQuotaFor(machine string) *settingsQuotas {
	quotas := a.settingsQuotas[machine]
	if quotas == nil || !quotas.loading && quotas.due(time.Now()) {
		a.loadSettingsQuotas(machine)
	}
	return a.settingsQuotas[machine]
}

// A reset invalidates the report once. An old reset returned by the next
// read must not cause the view to retry on every frame.
func (q *settingsQuotas) due(now time.Time) bool {
	if now.Sub(q.checked) >= settingsQuotaRefreshInterval {
		return true
	}
	for _, r := range q.reports {
		for _, w := range r.quota.Windows {
			if !w.Disabled && w.ResetsAt.After(q.checked) && !w.ResetsAt.After(now) {
				return true
			}
		}
	}
	return false
}

func (a *App) loadSettingsQuotas(machine string) {
	if a.settingsQuotas == nil {
		a.settingsQuotas = make(map[string]*settingsQuotas)
	}
	quotas := a.settingsQuotas[machine]
	if quotas == nil {
		quotas = &settingsQuotas{}
		a.settingsQuotas[machine] = quotas
	}
	if quotas.loading {
		return
	}
	_, ok := a.src.(quotaSource)
	if !ok {
		quotas.checked = time.Now()
		quotas.err = "当前数据源不支持读取额度"
		return
	}
	parent := a.quotaContext()
	quotas.loading = true
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(parent, sendTimeout)
		defer cancel()
		agents, err := a.src.Agents(ctx, machine)
		a.onMain(func() {
			if parent.Err() != nil {
				return
			}
			if err != nil {
				quotas.loading, quotas.checked, quotas.err = false, time.Now(), err.Error()
			} else {
				a.refreshQuotaReports(machine, quotas, agents)
			}
			a.invalidate()
		})
	}()
}

// Publish each agent as soon as it answers. A slow CLI should not delay
// other readings, and refreshing a row should not blank a good reading.
func (a *App) refreshQuotaReports(machine string, q *settingsQuotas, agents []source.EngineInfo) {
	old := q.reports
	q.reports = nil
	q.err = ""
	for _, agent := range agents {
		if !agent.Installed {
			continue
		}
		r := &settingsQuotaReport{quotaTip: quotaTip{engine: agent.ID, name: agent.Name, loading: true}}
		for _, prev := range old {
			if prev.engine == agent.ID && len(prev.quota.Windows) > 0 {
				*r = *prev
				break
			}
		}
		if r.name == "" || r.engine == "agy" {
			r.name = engineLabel(r.engine)
		}
		q.reports = append(q.reports, r)
	}
	// Keep multi-model groups together behind the compact Codex reading.
	slices.SortStableFunc(q.reports, func(a, b *settingsQuotaReport) int {
		return quotaOrder(a.engine) - quotaOrder(b.engine)
	})
	pending := len(q.reports)
	if pending == 0 {
		q.finishRefresh()
		return
	}
	for _, r := range q.reports {
		a.readQuota(machine, r.engine, func(report source.AgentQuota, err error) {
			r.loading = false
			r.stale = (err != nil || report.Error != "") && len(r.quota.Windows) > 0
			if !r.stale {
				r.quota, r.err, r.lastSuccess = report, "", time.Time{}
				if err != nil {
					r.err = err.Error()
				} else if report.Error == "" && len(report.Windows) > 0 {
					r.lastSuccess = time.Now()
				}
			}
			pending--
			if pending == 0 {
				q.finishRefresh()
			}
		})
	}
}

func quotaOrder(id string) int {
	switch id {
	case "codex":
		return 0
	case "agy":
		return 1
	case "claude":
		return 2
	default:
		return 3
	}
}

func (q *settingsQuotas) finishRefresh() {
	q.loading = false
	q.checked = time.Now()
	q.stale = false
	q.lastSuccess = time.Time{}
	for _, r := range q.reports {
		q.stale = q.stale || r.stale
		if r.lastSuccess.After(q.lastSuccess) {
			q.lastSuccess = r.lastSuccess
		}
	}
}

func (a *App) settingsQuotaOverview(c *ui.Context) {
	s := a.settings
	quotas := a.settingsQuotaFor(s.quotaMachine)
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(9).Padding(14, 16).Radius(12).Border(1, t.Border).Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "订阅额度").FontSize(13).FontWeight(600)
			ui.Spacer(c)
			machine := s.quotaMachine
			if machine == "" {
				machine = "本机"
			}
			options := []pickOption{{label: "本机", checked: s.quotaMachine == ""}}
			for _, m := range s.machines {
				if !m.Local && m.Online {
					options = append(options, pickOption{label: m.Name, value: m.Name, checked: s.quotaMachine == m.Name})
				}
			}
			if len(options) > 1 || s.quotaMachine != "" {
				a.pickChip(c, "quota-machine", machine, "选择额度归属机器 · "+machine,
					pickSpec{min: 180, max: 420, triggerMax: 260, compact: true, sections: []pickSection{{options: options}}}, func(id string) {
						s.quotaMachine = id
					})
			} else {
				ui.Text(c, machine).FontSize(11).TextColor(t.TextMuted)
			}

			if ui.Button(c, "刷新额度").Disabled(quotas.loading).Clicked() {
				a.loadSettingsQuotas(s.quotaMachine)
			}
		})
		if !quotas.lastSuccess.IsZero() {
			ui.Text(c, "上次成功刷新 "+quotaRefreshTime(quotas.lastSuccess)).FontSize(11).TextColor(t.TextMuted)
		}
		switch {
		case quotas.loading:
			ui.Text(c, "正在刷新额度…").FontSize(11).TextColor(t.TextMuted)
		case quotas.err != "":
			ui.Text(c, "读取额度失败："+quotas.err).FontSize(11).TextColor(t.Danger)
		case quotas.stale:
			ui.Text(c, "部分额度刷新失败，保留上次结果").FontSize(11).TextColor(t.TextMuted)
		case len(quotas.reports) == 0:
			ui.Text(c, "这台机器暂无已安装的 CLI").FontSize(11).TextColor(t.TextMuted)
		}
		for _, tip := range quotas.reports {
			ui.Divider(c)
			ui.Row(c).FillWidth().Gap(16).AlignItems(ui.Start).Children(func() {
				ui.Column(c).Width(138).Gap(3).Children(func() {
					ui.Text(c, tip.name).FontSize(11.5).FontWeight(600)
					if tip.stale {
						ui.Text(c, "沿用 "+quotaRefreshTime(tip.lastSuccess)).FontSize(10.5).TextColor(t.TextMuted)
					}
				})
				ui.Column(c).Grow(1).Gap(3).Children(func() { a.quotaReport(c, &tip.quotaTip) })
			})
		}
	})
}

func quotaRefreshTime(at time.Time) string {
	return at.Local().Format("01-02 15:04:05")
}
