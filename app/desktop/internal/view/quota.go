package view

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

// quotaTip is the composer's answer to /usage: what the conversation's agent
// says about the account's subscription, shown beside the input until the user
// clicks elsewhere. It is a tip rather than a page, because the question is
// "how much is left" and not "what did this month cost".
type quotaTip struct {
	engine  string
	name    string
	loading bool
	quota   source.AgentQuota
	err     string
}

// quotaSource is the source that can ask an agent CLI for its quota. It is
// separate from source.Source because reading a quota is optional: a source
// without it still runs the other commands.
type quotaSource interface {
	Quota(ctx context.Context, engine, machine string) (source.AgentQuota, error)
}

// showQuota reads an agent's quota and shows it as a tip. machine is the
// machine the agent runs on, empty for this one; name is how the tip titles
// it, since a remote catalog's display name is not in the local engine list.
func (a *App) showQuota(engineID, machine, name string) {
	if engineID == "" {
		return
	}
	a.quotaOpen = false
	_, ok := a.src.(quotaSource)
	if !ok {
		a.quota = &quotaTip{engine: engineID, name: name, err: "当前数据源不支持读取额度"}
		a.invalidate()
		return
	}
	if name == "" || engineID == "agy" {
		name = engineLabel(engineID)
	}
	if q := a.settingsQuotas[machine]; q != nil && !q.due(time.Now()) && q.err == "" {
		for _, report := range q.reports {
			if report.engine == engineID && !report.loading && !report.stale && report.err == "" && report.quota.Error == "" {
				a.quota = &quotaTip{engine: engineID, name: name, quota: report.quota}
				a.invalidate()
				return
			}
		}
	}
	tip := &quotaTip{engine: engineID, name: name, loading: true}
	a.quota = tip
	a.invalidate()
	a.readQuota(machine, engineID, func(quota source.AgentQuota, err error) {
		if a.quota != tip {
			return
		}
		tip.loading = false
		tip.quota = quota
		if err != nil {
			tip.err = err.Error()
		}
	})
}

type quotaKey struct{ machine, engine string }
type quotaCallback func(source.AgentQuota, error)

// Concurrent consumers of one account share a single subprocess. The view
// owns the callbacks and runs them on the main thread.
func (a *App) readQuota(machine, engineID string, done quotaCallback) {
	key := quotaKey{machine, engineID}
	if a.quotaReads == nil {
		a.quotaReads = make(map[quotaKey][]quotaCallback)
	}
	a.quotaReads[key] = append(a.quotaReads[key], done)
	if len(a.quotaReads[key]) > 1 {
		return
	}
	parent := a.quotaContext()
	fetcher := a.src.(quotaSource)
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(parent, sendTimeout)
		defer cancel()
		quota, err := fetcher.Quota(ctx, engineID, machine)
		a.onMain(func() {
			callbacks := a.quotaReads[key]
			delete(a.quotaReads, key)
			if parent.Err() != nil {
				return
			}
			for _, fn := range callbacks {
				fn(quota, err)
			}
			a.invalidate()
		})
	}()
}

func (a *App) quotaContext() context.Context {
	if a.quotaRefreshCtx != nil {
		return a.quotaRefreshCtx
	}
	return context.Background()
}

// slashUsage shows the current conversation's agent quota.
func (a *App) slashUsage() {
	if a.detail == nil {
		return
	}
	s := a.detail.Session
	machine := ""
	if s.Remote {
		machine = s.Machine
	}
	a.showQuota(s.Engine, machine, a.quotaEngineName(s.Engine))
}

// newChatUsage is /usage on the new-conversation page, where the agent is the
// one the window would start.
func (a *App) newChatUsage(nc *newChatState) {
	if nc == nil {
		return
	}
	name := ""
	if info, ok := a.newChatEngineInfo(nc, nc.Engine); ok {
		name = info.Name
	}
	a.showQuota(nc.Engine, nc.Machine, name)
}

func (a *App) quotaEngineName(engineID string) string {
	if info, ok := a.engineInfo(engineID); ok && info.Name != "" {
		return info.Name
	}
	return engineLabel(engineID)
}

// quotaMenu draws the quota tip over the composer it belongs to. engineID ties
// the tip to the agent the composer would run, so switching conversations or
// agents does not leave another agent's quota on screen.
func (a *App) quotaMenu(c *ui.Context, anchor ui.Element, engineID string) {
	tip := a.quota
	if tip == nil || tip.engine != engineID {
		return
	}
	t := c.Theme()
	open := true
	ui.PopoverBase(c, anchor, &open, func(panel ui.Element) {
		panel.Width(300).Padding(10).Gap(7).Radius(10).
			Background(t.Surface).Border(1, t.Border).
			Shadow(0, 6, 18, 0, ui.RGBA(0, 0, 0, 0.12))
		panel.Children(func() {
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "额度").FontSize(10).FontWeight(600).TextColor(t.TextMuted)
				ui.Text(c, tip.name).FontSize(10).TextColor(t.TextMuted).SingleLine().Grow(1)
				dismiss := ui.Text(c, "×").FontSize(11).TextColor(t.TextMuted).Padding(0, 4).Radius(4)
				if dismiss.Hovered() {
					dismiss.Background(tint(t.Text, 0.05))
				}
				if dismiss.Clicked() {
					a.quota = nil
				}
			})
			a.quotaReport(c, tip)
		})
	})
	if !open {
		// A press outside the tip closed it, the same way the command menu
		// closes.
		a.quota = nil
	}
}

func (a *App) quotaReport(c *ui.Context, tip *quotaTip) {
	t := c.Theme()
	switch {
	case tip.loading:
		ui.Text(c, "正在读取额度…").FontSize(10.5).TextColor(t.TextMuted)
	case tip.err != "":
		ui.Text(c, tip.err).FontSize(10.5).TextColor(t.TextMuted)
	case !tip.quota.Supported && tip.engine == "grok":
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "前往 Grok 的设置 → Usage 查看额度").FontSize(10.5).TextColor(t.TextMuted)
			if ui.Button(c, "打开 Grok").Clicked() {
				c.OpenURL("https://grok.com/")
			}
		})
	case !tip.quota.Supported:
		ui.Text(c, "这个 agent 不报告额度").FontSize(10.5).TextColor(t.TextMuted)
	case tip.quota.Error != "":
		ui.Text(c, tip.quota.Error).FontSize(10.5).TextColor(t.TextMuted)
	default:
		a.quotaBody(c, tip.quota)
	}
}

func (a *App) quotaBody(c *ui.Context, quota source.AgentQuota) {
	t := c.Theme()
	if plan := strings.TrimSpace(quota.Plan); plan != "" {
		ui.Text(c, plan).FontSize(10.5).TextColor(t.TextMuted).SingleLine()
	}
	if len(quota.Windows) == 0 {
		ui.Text(c, "这个 agent 暂时没有可读的额度").FontSize(10.5).TextColor(t.TextMuted)
		return
	}
	for _, window := range quota.Windows {
		ui.Column(c).FillWidth().Gap(2).Padding(2, 0).Children(func() {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, window.Name).FontSize(11).FontWeight(600).SingleLine().Grow(1)
				if window.Disabled {
					ui.Text(c, "未启用").FontSize(11).TextColor(t.TextMuted)
				} else {
					ui.Text(c, fmt.Sprintf("%.0f%% 已用", window.UsedPercent)).FontSize(11)
					ui.Text(c, fmt.Sprintf("%.0f%% 剩余", max(0, 100-window.UsedPercent))).FontSize(11)
				}
			})
			if reset := quotaReset(window); reset != "" {
				ui.Text(c, "重置 "+reset).FontSize(9.5).TextColor(t.TextMuted)
			}
		})
	}
}

// quotaReset is when a window starts over: the local clock when the CLI gave a
// time, otherwise the CLI's own wording.
func quotaReset(window engine.UsageWindow) string {
	if !window.ResetsAt.IsZero() {
		return clock(window.ResetsAt)
	}
	return strings.TrimSpace(window.Resets)
}
