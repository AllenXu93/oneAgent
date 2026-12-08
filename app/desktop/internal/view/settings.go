package view

import (
	"context"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// settingsState is the settings page's own data. It belongs to the window, so
// opening settings does not change the collection the sidebar is reading.
type settingsState struct {
	tab           int
	loading       bool
	reloadPending bool
	err           string

	workspaces      []source.Workspace
	wsCreateOpen    bool
	wsCreateMachine string
	wsCreateMissing bool
	wsName          string
	wsPaths         []string
	wsEditOpen      bool
	wsEdit          string
	wsEditName      string
	wsEditPaths     []string
	wsEditGroup     string
	wsEditMulti     bool
	wsMappingOpen   bool
	wsMappingGroup  string
	returnHandoff   *linkedCreateForm
	wsErr           string
	wsSaving        bool
	// wsRemote holds the directory edits of the other machines in the edit
	// dialog, keyed by machine and workspace key.
	wsRemote map[string]*wsRemoteDirs

	// groups are the server's workspaces, each with its own ID and the machine
	// workspaces merged into it. The edit dialog uses wsEditGroup to find the
	// one its multi-machine switch works on.
	groups    []source.WorkspaceGroup
	serverErr string
	// rulesOpen shows the shared-rules dialog; rules is the workspace it edits
	// and what the server last returned for it.
	rulesOpen bool
	rules     *workspaceRulesEditor

	// remote is the daemon's gateway configuration. The token is never read
	// back; remoteToken holds only what the user typed for this save.
	remote       source.RemoteSettings
	remoteURL    string
	remoteToken  string
	remoteCA     string
	remoteOn     bool
	remoteErr    string
	remoteSaved  bool
	remoteSaving bool

	machines    []model.Machine
	agents      map[string][]source.EngineInfo
	agentErrs   map[string]string
	modelSync   map[string]modelSyncState
	defaultsErr string
	skillQuery  string
	skillOpen   map[string]bool

	usage        []model.UsageRow
	usageWindow  usageSpan
	usageErr     string
	usageLoad    bool
	quotaMachine string
	// usageAlias maps a model id a gateway reported onto the model it should
	// be priced as. The rows stay as reported: the mapping is applied to a
	// copy whenever the page aggregates them.
	usageAlias map[string]string
	// usageMapOpen unfolds the mapping card, and usageMapErr reports a
	// mapping that could not be saved.
	usageMapOpen bool
	usageMapErr  string
	// usageByModel draws the time chart as one line per model instead of the
	// total. The choice stays while the page is open.
	usageByModel bool
	// usageFilter narrows the rows the charts and the table draw. It is empty
	// on open, so the page starts on the whole window.
	usageFilter usageFilter
	// usageView is the window aggregated once: the unfiltered summary that
	// supplies the filter choices, and the filtered one the page draws. It is
	// rebuilt only when the rows, the window or a filter changes, never on the
	// repaint a hover causes.
	usageView *usageView
}

type modelSyncState struct {
	busy    bool
	success bool
	err     string
}

// settingsSections is the settings sidebar, in the order it shows: the page
// beside it draws the one chosen.
var settingsSections = []struct {
	icon        *ui.SVG
	title, hint string
}{
	{gearMark, "通用", "系统通知与窗口行为"},
	{workspaceMark, "工作空间", "把一组目录当成同一个工作区"},
	{globeMark, "运行环境", "本机、远程机器与网关连接"},
	{terminalMark, "Agent", "Agent、模型与订阅额度"},
	{terminalMark, "Skill", "按技能汇总机器与 Agent"},
	{usageMark, "消耗统计", "花费、token 与分布"},
}

// openSettings shows the settings page and starts reading what it lists.
func (a *App) openSettings() {
	a.recap = nil
	a.settings = &settingsState{
		usageWindow: spanToday,
		usageAlias:  map[string]string{},
		skillOpen:   map[string]bool{},
		agentErrs:   map[string]string{},
		agents:      map[string][]source.EngineInfo{},
		modelSync:   map[string]modelSyncState{},
	}
	if src, ok := a.src.(usageAliasSource); ok {
		a.settings.usageAlias = src.UsageAliases(context.Background())
	}
	a.reloadSettings()
	a.loadSettingsUsage()
	a.loadRemoteSettings()
}

// reloadSettings publishes machines before loading their individual catalogs.
func (a *App) reloadSettings() {
	s := a.settings
	if s == nil {
		return
	}
	if s.loading {
		s.reloadPending = true
		return
	}
	s.loading = true
	s.err = ""
	a.loadWorkspaceGroups()
	a.background(func() {
		ctx := context.Background()
		ws, wsErr := a.src.Workspaces(ctx)
		machines, mErr := a.src.Machines(ctx)
		a.onMain(func() {
			if a.settings != s {
				return
			}
			switch {
			case wsErr != nil:
				s.err = "读取工作空间失败: " + wsErr.Error()
			case mErr != nil:
				s.err = "读取机器失败: " + mErr.Error()
			}
			if wsErr == nil {
				s.workspaces = ws
			}
			if mErr == nil {
				s.machines = machines
				live := make(map[string]bool, len(machines))
				for _, machine := range machines {
					live[machine.Name] = true
				}
				for name := range s.agents {
					if !live[name] {
						delete(s.agents, name)
						delete(s.agentErrs, name)
					}
				}
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
		type catalogResult struct {
			name string
			list []source.EngineInfo
			err  error
		}
		results := make(chan catalogResult, len(machines))
		for _, machine := range machines {
			go func() {
				list, err := a.src.Agents(ctx, machine.Name)
				results <- catalogResult{machine.Name, list, err}
			}()
		}
		for range machines {
			result := <-results
			a.onMain(func() {
				if a.settings != s {
					return
				}
				if result.err != nil {
					s.agentErrs[result.name] = result.err.Error()
				} else {
					delete(s.agentErrs, result.name)
					s.agents[result.name] = result.list
				}
				if a.win != nil {
					a.win.Invalidate()
				}
			})
		}
		a.onMain(func() {
			if a.settings != s {
				return
			}
			s.loading = false
			if s.reloadPending {
				s.reloadPending = false
				a.reloadSettings()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	})
}

// loadWorkspaceGroups reads the server's workspaces. A window with no gateway
// still opens: the rows stay local and the multi-machine panel explains it.
func (a *App) loadWorkspaceGroups() {
	s := a.settings
	if s == nil {
		return
	}
	a.background(func() {
		groups, err := a.src.WorkspaceGroups(context.Background())
		a.onMain(func() {
			if a.settings != s {
				return
			}
			if err != nil {
				s.serverErr = err.Error()
			} else {
				s.serverErr = ""
				s.groups = groups
				if form := s.returnHandoff; form != nil && s.wsMappingGroup == "" {
					a.showHandoffMapping(form)
				}
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	})
}

// loadSettingsUsage reads the token totals for the chosen window from every
// machine the daemon can reach.
func (a *App) loadSettingsUsage() {
	s := a.settings
	if s == nil {
		return
	}
	span := s.usageWindow
	start, days := span.bounds(time.Now())
	s.usageLoad = true
	a.background(func() {
		rows, err := a.src.Usage(context.Background(), source.UsageOptions{
			From: start, To: start.AddDate(0, 0, days),
		})
		a.onMain(func() {
			// A newer range may have replaced this request while it was out.
			if a.settings != s || s.usageWindow != span {
				return
			}
			s.usageLoad = false
			s.usage = rows
			s.usageErr = ""
			if err != nil {
				s.usageErr = err.Error()
			}
			a.computeUsageView(s)
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	})
}

// loadRemoteSettings reads the daemon's gateway configuration. The token is
// only reported as set or not, so the field starts empty and an empty save
// keeps the stored one.
func (a *App) loadRemoteSettings() {
	s := a.settings
	src, ok := a.src.(source.RemoteConfigurer)
	if s == nil || !ok {
		return
	}
	a.background(func() {
		st, err := src.RemoteSettings(context.Background())
		a.onMain(func() {
			if a.settings != s {
				return
			}
			if err != nil {
				s.remoteErr = err.Error()
			} else {
				s.remoteErr = ""
				a.applyRemoteSettings(s, st)
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	})
}

// applyRemoteSettings puts the daemon's answer into the form. The token stays
// as the user left it, empty after a read and empty after a save.
func (a *App) applyRemoteSettings(s *settingsState, st source.RemoteSettings) {
	s.remote = st
	s.remoteURL, s.remoteCA, s.remoteOn = st.URL, st.CA, st.Enabled
	s.remoteToken = ""
}

// saveRemoteSettings writes the form to the daemon, which applies it at once
// and keeps it in the config file for the next start.
func (a *App) saveRemoteSettings() {
	s := a.settings
	src, ok := a.src.(source.RemoteConfigurer)
	if s == nil || !ok || s.remoteSaving {
		return
	}
	change := source.RemoteSettingsChange{
		Enabled: s.remoteOn, URL: s.remoteURL, Token: s.remoteToken, CA: s.remoteCA,
	}
	s.remoteSaving, s.remoteErr, s.remoteSaved = true, "", false
	a.background(func() {
		st, err := src.SetRemoteSettings(context.Background(), change)
		a.onMain(func() {
			if err == nil {
				a.clearTurnResults()
			}
			if a.settings != s {
				return
			}
			s.remoteSaving = false
			if err != nil {
				s.remoteErr = err.Error()
				// The switch shows what the daemon accepted, not what was asked.
				s.remoteOn = s.remote.Enabled
			} else {
				s.remoteErr = ""
				s.remoteSaved = true
				a.applyRemoteSettings(s, st)
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	})
}

// settingsSidebar is the window's sidebar while settings are open: the
// sections replace the session list, so the page beside it has no tabs of its
// own and the sidebar keeps the place the eye already knows.
func (a *App) settingsSidebar(c *ui.Context) {
	t := c.Theme()
	colors := a.colors(c)
	s := a.settings
	ui.Column(c).Fill().Background(colors.sidebar).BorderEndWidth(1).BorderColor(t.Border).
		Children(func() {
			dragBand(c)
			ui.Column(c).Padding(16, 14, 10, 14).Gap(3).Children(func() {
				ui.Text(c, "设置").FontSize(19).FontWeight(700)
				ui.Text(c, "oneAgent 在这台机器上的偏好").FontSize(10.5).TextColor(t.TextMuted)
			})
			ui.Column(c).Padding(8, 10).Gap(2).FillWidth().Children(func() {
				for i, section := range settingsSections {
					a.settingsNavRow(c, i, section.icon, section.title, section.hint)
				}
			})
			ui.Spacer(c)
			ui.Divider(c)
			ui.Column(c).Padding(8, 10, 10, 10).Children(func() {
				row := ui.Row(c).FillWidth().Gap(9).AlignItems(ui.Center).Padding(7, 8).Radius(8)
				if row.Hovered() {
					row.Background(t.SurfaceHover)
				}
				row.Children(func() {
					ui.Icon(c, backMark).Size(15, 15).TextColor(t.TextMuted)
					ui.Text(c, "返回应用").FontSize(12.5).TextColor(t.Text)
				})
				if row.Clicked() {
					a.settings = nil
					if form := s.returnHandoff; form != nil && a.reviews.create == form {
						a.scanLinkedForm(form)
					}
				}
			})
		})
}

// settingsNavRow is one place in the settings sidebar, marked the way the
// session tree marks its selected row.
func (a *App) settingsNavRow(c *ui.Context, i int, icon *ui.SVG, title, hint string) {
	t := c.Theme()
	s := a.settings
	row := ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Padding(8, 9).Radius(8)
	if i == s.tab {
		row.Background(tint(t.Text, 0.06))
	} else if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Icon(c, icon).Size(15, 15).TextColor(t.TextMuted)
		ui.Column(c).Gap(1).Children(func() {
			label := ui.Text(c, title).FontSize(12.5)
			if i == s.tab {
				label.FontWeight(600)
			}
			ui.Text(c, hint).FontSize(10).TextColor(t.TextMuted).SingleLine()
		})
	})
	if row.Clicked() {
		s.tab = i
	}
}

func (a *App) settingsView(c *ui.Context) {
	t := c.Theme()
	s := a.settings
	section := settingsSections[min(max(s.tab, 0), len(settingsSections)-1)]
	ui.Column(c).Fill().Background(t.Background).Children(func() {
		ui.Row(c).Padding(18, 28, 14, 28).Gap(12).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Gap(2).Children(func() {
				ui.Text(c, section.title).FontSize(20).FontWeight(700)
				ui.Text(c, section.hint).FontSize(11).TextColor(t.TextMuted)
			})
			ui.Spacer(c)
			if s.loading {
				ui.Text(c, "正在读取…").FontSize(10.5).TextColor(t.TextMuted)
			}
		})
		ui.Divider(c)
		if s.err != "" {
			ui.Text(c, s.err).FontSize(11).TextColor(t.Danger).Padding(6, 28).SingleLine().
				Tooltip(s.err)
		}
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).FillWidth().Padding(18, 32, 32, 32).Gap(14).Children(func() {
				switch s.tab {
				case 0:
					a.settingsGeneral(c)
				case 1:
					a.settingsWorkspaces(c)
				case 2:
					a.settingsRemote(c)
				case 3:
					a.settingsAgents(c)
				case 4:
					a.settingsSkills(c)
				default:
					a.settingsUsage(c)
				}
			})
		})
	})
}

func (a *App) settingsGeneral(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Padding(10, 12).Radius(8).
		Background(tint(t.Text, 0.03)).Children(func() {
		ui.Text(c, "外观").FontSize(12.5).FontWeight(600).Grow(1)
		for _, name := range []string{autoPalette, defaultPalette, "enconvo-dark", paperPalette} {
			button := ui.Button(c, appearanceLabel(name)).FontSize(12)
			if a.theme == name {
				button.Background(t.Selection)
			}
			if button.Clicked() {
				a.setTheme(name)
			}
		}
	})
	ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Padding(10, 12).Radius(8).
		Background(tint(t.Text, 0.03)).Children(func() {
		ui.Text(c, "用户气泡").FontSize(12.5).FontWeight(600).Grow(1)
		for _, style := range []struct{ value, label string }{{"", "蓝色"}, {"gray", "灰色"}} {
			button := ui.Button(c, style.label).FontSize(12)
			if a.bubbleStyle == style.value {
				button.Background(t.Selection)
			}
			if button.Clicked() {
				a.setBubbleStyle(style.value)
			}
		}
	})
	enabled := a.notificationsEnabled()
	ui.Text(c, "任务完成或失败时，在系统通知中心显示提醒；点击提醒会打开对应轮次。关闭后只在应用内提示。").
		FontSize(11.5).TextColor(t.TextMuted)
	ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).
		Padding(10, 12).Radius(8).Background(tint(t.Text, 0.03)).Children(func() {
		ui.Icon(c, gearMark).Size(15, 15).TextColor(t.TextMuted)
		ui.Column(c).Grow(1).Gap(2).Children(func() {
			ui.Text(c, "系统通知").FontSize(12.5).FontWeight(600)
			hint := "应用在前台时也弹出系统横幅"
			if !enabled {
				hint = "只在应用内提示"
			}
			ui.Text(c, hint).FontSize(10.5).TextColor(t.TextMuted)
		})
		if ui.Switch(c, &enabled).Changed() {
			a.setNotificationsEnabled(enabled)
		}
	})
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		if ui.Button(c, "发送测试通知").Clicked() {
			// The first notification may wait on the system's permission prompt,
			// so it runs off the frame that asked for it.
			go func() {
				err := mygo.NewNotification(mygo.NotificationOptions{
					Title: "oneAgent · 测试通知",
					Body:  "系统通知已开启，任务完成和失败会在这里提醒你。",
				}).ShowContext(context.Background())
				if err == nil {
					return
				}
				// A denied permission is otherwise invisible: the banner simply
				// never appears. Surface it in the window's status line.
				a.onMain(func() {
					a.uiErr = "系统通知发送失败: " + err.Error()
					if a.win != nil {
						a.win.Invalidate()
					}
				})
			}()
		}
		ui.Text(c, "会立即弹出一条通知；在系统设置里确认 oneAgent 的通知权限。").
			FontSize(10.5).TextColor(t.TextMuted)
	})
}

// usagePalette colors the charts. The window itself is ink and neutral
// planes, so the series need a set of their own that stays apart on both
// appearances and keeps a model the same color in every chart.
var usagePalette = []ui.Color{
	ui.Hex("#4C8DFF"),
	ui.Hex("#8C6CF0"),
	ui.Hex("#2FAF9A"),
	ui.Hex("#E8A33D"),
	ui.Hex("#E0648A"),
	ui.Hex("#7C8AA0"),
}

const (
	spanToday usageSpan = iota
	spanYesterday
	spanLast3
	spanLast7
	spanLast30
)

var usageSpanLabels = []string{"今天", "昨天", "最近 3 天", "一周", "一个月"}

const (
	dimModel usageDimension = iota
	dimProvider
	dimProject
	dimEngine
	dimMachine
	// dimAll keeps every dimension, for the rows the page actually draws.
	dimAll
)

const usageUnknownProvider = "unpriced"

// usageBarModels is how many models get their own bar before the rest fold
// into 其他.
const usageBarModels = 4
