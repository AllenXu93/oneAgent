package view

import (
	"context"
	"sync"
	"time"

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

func (a *App) startSettingsQuotaRefresh(win *mygo.Window) {
	if _, ok := a.src.(quotaSource); !ok {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.quotaRefreshCtx = ctx
	win.OnClosed(cancel)
	a.refreshSettingsQuotas()
	go func() {
		ticker := time.NewTicker(settingsQuotaRefreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				win.Update(func() {
					if ctx.Err() == nil {
						a.refreshSettingsQuotas()
					}
				})
			}
		}
	}()
}

func (a *App) refreshSettingsQuotas() {
	a.loadSettingsQuotas("")
	if s := a.settings; s != nil && s.quotaMachine != "" {
		for _, machine := range s.machines {
			if machine.Name == s.quotaMachine && machine.Online {
				a.loadSettingsQuotas(machine.Name)
				break
			}
		}
	}
}

func (a *App) settingsQuotaFor(machine string) *settingsQuotas {
	quotas := a.settingsQuotas[machine]
	if quotas == nil || !quotas.loading && time.Since(quotas.checked) >= settingsQuotaRefreshInterval {
		a.loadSettingsQuotas(machine)
	}
	return a.settingsQuotas[machine]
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
	fetcher, ok := a.src.(quotaSource)
	if !ok {
		quotas.checked = time.Now()
		quotas.err = "当前数据源不支持读取额度"
		return
	}
	parent := a.quotaRefreshCtx
	if parent == nil {
		parent = context.Background()
	}
	quotas.loading = true
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(parent, sendTimeout)
		defer cancel()
		agents, err := a.src.Agents(ctx, machine)
		var reports []*settingsQuotaReport
		var pending sync.WaitGroup
		for _, agent := range agents {
			if !agent.Installed {
				continue
			}
			tip := &settingsQuotaReport{quotaTip: quotaTip{engine: agent.ID, name: agent.Name}}
			if tip.name == "" {
				tip.name = engineLabel(tip.engine)
			}
			reports = append(reports, tip)
			pending.Go(func() {
				report, err := fetcher.Quota(ctx, tip.engine, machine)
				tip.quota = report
				if err != nil {
					tip.err = err.Error()
				} else if report.Error == "" && len(report.Windows) > 0 {
					tip.lastSuccess = time.Now()
				}
			})
		}
		pending.Wait()
		a.onMain(func() {
			if parent.Err() != nil {
				return
			}
			quotas.loading = false
			quotas.checked = time.Now()
			quotas.err = ""
			if err != nil {
				quotas.err = err.Error()
			} else {
				quotas.replaceReports(reports)
			}
			if s := a.settings; s != nil && s.quotaMachine == machine {
				a.invalidate()
			}
		})
	}()
}

func (q *settingsQuotas) replaceReports(reports []*settingsQuotaReport) {
	q.stale = false
	q.lastSuccess = time.Time{}
	for _, tip := range reports {
		if tip.err != "" || tip.quota.Error != "" {
			for _, old := range q.reports {
				if old.engine == tip.engine && len(old.quota.Windows) > 0 {
					tip.quota, tip.err = old.quota, ""
					tip.lastSuccess = old.lastSuccess
					tip.stale, q.stale = true, true
					break
				}
			}
		}
		if tip.lastSuccess.After(q.lastSuccess) {
			q.lastSuccess = tip.lastSuccess
		}
	}
	q.reports = reports
}

func (a *App) settingsQuotaOverview(c *ui.Context) {
	s := a.settings
	quotas := a.settingsQuotaFor(s.quotaMachine)
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(9).Padding(12).Radius(8).
		Background(t.Surface).Border(1, t.Border).Children(func() {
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
			if len(options) > 1 {
				a.pickChip(c, "quota-machine", machine, "选择额度归属机器",
					pickSpec{sections: []pickSection{{options: options}}}, func(id string) {
						s.quotaMachine = id
					})
			} else {
				ui.Text(c, machine).FontSize(11).TextColor(t.TextMuted)
			}
			if !quotas.lastSuccess.IsZero() {
				ui.Text(c, "上次成功刷新 "+quotaRefreshTime(quotas.lastSuccess)).FontSize(10.5).
					TextColor(t.TextMuted).SingleLine()
			}
			if ui.Button(c, "刷新额度").Disabled(quotas.loading).Clicked() {
				a.loadSettingsQuotas(s.quotaMachine)
			}
		})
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
