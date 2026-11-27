package view

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/daemon"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pricing"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"
)

// settingsState is the settings page's own data. It belongs to the window, so
// opening settings does not change the collection the sidebar is reading.
type settingsState struct {
	tab           int
	loading       bool
	reloadPending bool
	err           string

	workspaces  []source.Workspace
	wsName      string
	wsPaths     []string
	wsErr       string
	wsSaving    bool
	rename      string
	renameText  string
	wsEdit      string
	wsEditPaths []string

	// groups are the server's workspaces, each with its own ID and the machine
	// workspaces merged into it. groupSel holds the ones chosen for a merge.
	groups    []source.WorkspaceGroup
	groupSel  map[string]bool
	serverErr string
	mergeErr  string
	merging   bool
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

// settingsSections is the settings sidebar, in the order it shows: the page
// beside it draws the one chosen.
var settingsSections = []struct {
	icon        *ui.SVG
	title, hint string
}{
	{gearMark, "通用", "系统通知与窗口行为"},
	{workspaceMark, "工作空间", "把多台机器上的目录归到一起"},
	{globeMark, "远程", "网关地址与远程模式"},
	{terminalMark, "Agent", "每台机器的在线状态、CLI 与模型"},
	{terminalMark, "Skill", "按技能汇总机器与 Agent"},
	{usageMark, "用量", "花费、token 与分布"},
}

// openSettings shows the settings page and starts reading what it lists.
func (a *App) openSettings() {
	a.settings = &settingsState{
		usageWindow: spanToday,
		usageAlias:  map[string]string{},
		skillOpen:   map[string]bool{},
		agentErrs:   map[string]string{},
		agents:      map[string][]source.EngineInfo{},
		groupSel:    map[string]bool{},
	}
	if src, ok := a.src.(usageAliasSource); ok {
		a.settings.usageAlias = src.UsageAliases(context.Background())
	}
	a.reloadSettings()
	a.loadSettingsUsage()
	a.loadRemoteSettings()
}

// usageAliasSource keeps the model mapping the usage page applies. A source
// without it still maps within this window's lifetime, but forgets on quit.
type usageAliasSource interface {
	UsageAliases(ctx context.Context) map[string]string
	SetUsageAlias(ctx context.Context, reported, target string) error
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
	go func() {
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
	}()
}

// loadWorkspaceGroups reads the server's workspaces. A window with no gateway
// still opens: only the merge section explains that it needs one.
func (a *App) loadWorkspaceGroups() {
	s := a.settings
	if s == nil {
		return
	}
	go func() {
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
				// A merge replaces the selected groups, so drop what is gone.
				live := make(map[string]bool, len(groups))
				for _, g := range groups {
					live[g.ID] = true
				}
				for id := range s.groupSel {
					if !live[id] {
						delete(s.groupSel, id)
					}
				}
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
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
	go func() {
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
	}()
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
	go func() {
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
	}()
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
	go func() {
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
	}()
}

// settingsSidebar is the window's sidebar while settings are open: the
// sections replace the session list, so the page beside it has no tabs of its
// own and the sidebar keeps the place the eye already knows.
func (a *App) settingsSidebar(c *ui.Context) {
	t := c.Theme()
	colors := a.colors(c)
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

func (a *App) settingsWorkspaces(c *ui.Context) {
	t := c.Theme()
	s := a.settings
	ui.Text(c, "一个工作空间可以关联多个目录。首个目录用于从工作空间开始新对话。").
		FontSize(11.5).TextColor(t.TextMuted)
	for _, w := range s.workspaces {
		if s.wsEdit == w.Name {
			ui.Column(c).FillWidth().Gap(8).Padding(10, 12).Radius(8).
				Background(tint(t.Text, 0.03)).Children(func() {
				ui.Text(c, w.Name).FontSize(12.5).FontWeight(600)
				a.workspaceDirectoryInputs(c, s, &s.wsEditPaths)
				ui.Row(c).Gap(8).Children(func() {
					if ui.PrimaryButton(c, "保存目录").Disabled(s.wsSaving).Clicked() {
						a.saveWorkspaceDirectories(s, false)
					}
					if ui.Button(c, "取消").Disabled(s.wsSaving).Clicked() {
						s.wsEdit, s.wsEditPaths, s.wsErr = "", nil, ""
					}
				})
			})
			continue
		}
		w := w
		row := ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).
			Padding(10, 12).Radius(8).Background(tint(t.Text, 0.03))
		row.Children(func() {
			ui.Icon(c, workspaceMark).Size(14, 14).TextColor(t.TextMuted)
			if s.rename == w.Name {
				ui.TextInput(c, &s.renameText).Grow(1)
				if ui.PrimaryButton(c, "确定").Clicked() {
					a.renameWorkspace(w, s.renameText)
				}
				if ui.Button(c, "取消").Clicked() {
					s.rename = ""
				}
				return
			}
			ui.Column(c).Grow(1).Gap(2).Children(func() {
				name := w.Name
				if name == "" {
					name = w.ID
				}
				if w.Pinned {
					name = "★ " + name
				}
				ui.Text(c, name).FontSize(12.5).FontWeight(600).SingleLine()
				for _, path := range w.Directories() {
					ui.Text(c, shortPath(path)).FontSize(10.5).TextColor(t.TextMuted).SingleLine().
						Tooltip(path)
				}
			})
			pinLabel := "置顶"
			if w.Pinned {
				pinLabel = "取消置顶"
			}
			if ui.Button(c, pinLabel).Disabled(s.wsSaving).Clicked() {
				a.setWorkspacePinned(w.Name, !w.Pinned)
			}
			if ui.Button(c, "上移").Disabled(s.wsSaving).Clicked() {
				a.moveWorkspace(w.Name, -1)
			}
			if ui.Button(c, "下移").Disabled(s.wsSaving).Clicked() {
				a.moveWorkspace(w.Name, 1)
			}
			if ui.Button(c, "编辑目录").Disabled(s.wsSaving).Clicked() {
				s.wsEdit, s.wsEditPaths = w.Name, slices.Clone(w.Directories())
				s.rename, s.wsErr = "", ""
			}
			if ui.Button(c, "重命名").Clicked() {
				s.rename, s.renameText = w.Name, w.Name
			}
			if ui.Button(c, "取消 workspace").Clicked() {
				a.removeSettingsWorkspace(w.Name)
			}
		})
	}
	if len(s.workspaces) == 0 {
		ui.Text(c, "还没有工作空间。").
			FontSize(11.5).TextColor(t.TextMuted).Padding(6, 0)
	}

	ui.Divider(c)
	ui.Text(c, "新建工作空间").FontSize(12.5).FontWeight(600)
	ui.TextInput(c, &s.wsName).Placeholder("名称").Width(180).Disabled(s.wsSaving)
	a.workspaceDirectoryInputs(c, s, &s.wsPaths)
	if ui.PrimaryButton(c, "创建").Disabled(s.wsSaving).Clicked() {
		a.saveWorkspaceDirectories(s, true)
	}
	if s.wsErr != "" {
		ui.Text(c, s.wsErr).FontSize(10.5).TextColor(t.Danger).SingleLine().Tooltip(s.wsErr)
	}

	ui.Divider(c)
	ui.Text(c, "服务器工作空间").FontSize(12.5).FontWeight(600)
	ui.Text(c, "服务器给合并后的 workspace 一个独立 ID，机器上的 workspace 保留自己的 ID。同一个 git 地址的会自动归到一起，也可以选几个手动合并。").
		FontSize(11.5).TextColor(t.TextMuted)
	if s.serverErr != "" {
		hint := "服务器上还没有读到工作空间。"
		if strings.Contains(s.serverErr, "未配置网关") {
			hint = "未配置网关：在 config.toml 的 [remote] 填上 url 和 token 后，才能把多台机器的 workspace 合到一起。"
		}
		ui.Text(c, hint).FontSize(11).TextColor(t.TextMuted).Padding(2, 0)
		if !strings.Contains(s.serverErr, "未配置网关") {
			ui.Text(c, s.serverErr).FontSize(10.5).TextColor(t.Danger).SingleLine().Tooltip(s.serverErr)
		}
		return
	}
	if len(s.groups) == 0 {
		ui.Text(c, "服务器上还没有 workspace。在机器上注册 workspace 后会自动出现。").
			FontSize(11).TextColor(t.TextMuted).Padding(2, 0)
		return
	}
	for _, g := range s.groups {
		a.settingsGroupRow(c, g)
		if s.rules != nil && s.rules.group == g.ID {
			a.settingsWorkspaceRules(c, s.rules)
		}
	}
	selected := a.selectedGroups()
	if len(selected) == 0 {
		ui.Text(c, "选两个以上可合并的 workspace。").
			FontSize(10.5).TextColor(t.TextMuted).Padding(2, 0)
		return
	}
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, fmt.Sprintf("已选 %d 个", len(selected))).FontSize(11).TextColor(t.TextMuted)
		if len(selected) > 1 {
			if ok, reason := groupsShareRepo(selected); !ok {
				ui.Text(c, reason).FontSize(10.5).TextColor(t.Danger)
			} else if ui.PrimaryButton(c, "合并所选").Clicked() && !s.merging {
				a.mergeSelectedWorkspaces()
			}
		}
		if s.merging {
			ui.Text(c, "合并中…").FontSize(10.5).TextColor(t.TextMuted)
		}
	})
	if s.mergeErr != "" {
		ui.Text(c, s.mergeErr).FontSize(10.5).TextColor(t.Danger).SingleLine().Tooltip(s.mergeErr)
	}
}

// settingsGroupRow is one server workspace: its own ID, the git address it
// belongs to, and the machine workspaces under it. The button only marks it for
// a merge; nothing changes until 合并所选.
func (a *App) settingsGroupRow(c *ui.Context, g source.WorkspaceGroup) {
	t := c.Theme()
	s := a.settings
	selected := s.groupSel[g.ID]
	row := ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Padding(10, 12).Radius(8).
		Background(tint(t.Text, 0.03))
	if selected {
		row.Background(tint(t.Text, 0.07))
	}
	row.Children(func() {
		ui.Icon(c, workspaceMark).Size(14, 14).TextColor(t.TextMuted)
		ui.Column(c).Grow(1).Gap(2).Children(func() {
			name := g.Name
			if name == "" {
				name = g.ID
			}
			ui.Text(c, name).FontSize(12.5).FontWeight(600).SingleLine()
			detail := g.ID
			if g.Repo != "" {
				detail += "  ·  " + g.Repo
			}
			ui.Text(c, detail).FontSize(10.5).TextColor(t.TextMuted).SingleLine().Tooltip(g.ID)
			if members := groupMembers(g); members != "" {
				ui.Text(c, members).FontSize(10.5).TextColor(t.TextMuted).SingleLine().
					Tooltip(groupMemberPaths(g))
			}
		})
		label := "选择"
		if selected {
			label = "已选"
		}
		if ui.Button(c, label).Clicked() {
			if selected {
				delete(s.groupSel, g.ID)
			} else {
				s.groupSel[g.ID] = true
			}
		}
		if ui.Button(c, "规则").Clicked() {
			a.openWorkspaceRules(g.ID)
		}
	})
}

// selectedGroups returns the chosen server workspaces in the order they show,
// so the first is the merge target.
func (a *App) selectedGroups() []source.WorkspaceGroup {
	s := a.settings
	if s == nil {
		return nil
	}
	out := make([]source.WorkspaceGroup, 0, len(s.groupSel))
	for _, g := range s.groups {
		if s.groupSel[g.ID] {
			out = append(out, g)
		}
	}
	return out
}

// groupsShareRepo reports whether a merge is allowed: every chosen workspace
// must name the same git address. Directory workspaces all have "" and can be
// merged with each other.
func groupsShareRepo(groups []source.WorkspaceGroup) (bool, string) {
	if len(groups) < 2 {
		return false, "至少选择两个 workspace"
	}
	for _, g := range groups[1:] {
		if g.Repo != groups[0].Repo {
			return false, "只能合并同一个 git 地址的 workspace"
		}
	}
	return true, ""
}

func groupMembers(g source.WorkspaceGroup) string {
	labels := make([]string, 0, len(g.Members))
	for _, m := range g.Members {
		name := m.Name
		if name == "" {
			name = m.Key
		}
		labels = append(labels, m.Machine+" · "+name)
	}
	return strings.Join(labels, "   ")
}

func groupMemberPaths(g source.WorkspaceGroup) string {
	lines := make([]string, 0, len(g.Members))
	for _, m := range g.Members {
		lines = append(lines, m.Machine+" · "+m.Key+"\n"+m.Path)
	}
	return strings.Join(lines, "\n\n")
}

// mergeSelectedWorkspaces asks the server to merge what the user chose. The
// rows keep their own IDs; the server workspace becomes the heading they share.
func (a *App) mergeSelectedWorkspaces() {
	s := a.settings
	if s == nil || s.merging {
		return
	}
	selected := a.selectedGroups()
	if len(selected) < 2 {
		return
	}
	if ok, reason := groupsShareRepo(selected); !ok {
		s.mergeErr = reason
		return
	}
	ids := make([]string, 0, len(selected))
	for _, g := range selected {
		ids = append(ids, g.ID)
	}
	s.merging, s.mergeErr = true, ""
	go func() {
		_, err := a.src.MergeWorkspaces(context.Background(), ids, "")
		a.onMain(func() {
			if a.settings != s {
				return
			}
			s.merging = false
			if err != nil {
				s.mergeErr = "合并失败: " + err.Error()
			} else {
				s.groupSel = map[string]bool{}
			}
			a.loadWorkspaceGroups()
			if err == nil {
				a.reloadWorkspaces()
				a.reloadList()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) workspaceDirectoryInputs(c *ui.Context, s *settingsState, paths *[]string) {
	list := *paths
	if len(list) == 0 {
		list = []string{""}
		*paths = list
	}
	remove := -1
	for i := range list {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			label := "目录"
			if i == 0 {
				label = "默认目录"
			}
			ui.Text(c, label).FontSize(10.5).Width(56)
			ui.TextInput(c, &list[i]).Placeholder("/路径").Grow(1).Disabled(s.wsSaving)
			if ui.Button(c, "移除").Disabled(s.wsSaving || len(list) == 1).Clicked() {
				remove = i
			}
		})
	}
	if remove >= 0 {
		*paths = slices.Delete(list, remove, remove+1)
	}
	ui.Row(c).Gap(8).Children(func() {
		if ui.Button(c, "添加目录").Disabled(s.wsSaving).Clicked() {
			*paths = append(list, "")
		}
		if ui.Button(c, "选择目录…").Disabled(s.wsSaving).Clicked() {
			a.pickSettingsWorkspaceDirs(s, paths)
		}
	})
}

func (a *App) pickSettingsWorkspaceDirs(s *settingsState, target *[]string) {
	editing := s.wsEdit
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:    a.win,
			Title:     "选择工作空间目录",
			Directory: true,
			Multiple:  true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		a.onMain(func() {
			if a.settings != s || s.wsSaving || target == &s.wsEditPaths && s.wsEdit != editing {
				return
			}
			*target = slices.DeleteFunc(*target, func(path string) bool { return strings.TrimSpace(path) == "" })
			for _, path := range paths {
				if !slices.Contains(*target, path) {
					*target = append(*target, path)
				}
			}
			if target == &s.wsPaths && strings.TrimSpace(s.wsName) == "" {
				s.wsName = baseName(paths[0])
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func baseName(path string) string {
	path = strings.TrimRight(path, "/")
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i+1:]
	}
	return path
}

func (a *App) saveWorkspaceDirectories(s *settingsState, create bool) {
	name, paths := s.wsEdit, s.wsEditPaths
	if create {
		name, paths = strings.TrimSpace(s.wsName), s.wsPaths
	}
	if name == "" {
		s.wsErr = "名称不能为空"
		return
	}
	paths = slices.Clone(paths)
	for i := range paths {
		paths[i] = strings.TrimSpace(paths[i])
	}
	paths = slices.DeleteFunc(paths, func(path string) bool { return path == "" })
	if len(paths) == 0 {
		s.wsErr = "请添加至少一个目录"
		return
	}
	s.wsSaving, s.wsErr = true, ""
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		err := a.src.SaveWorkspaceDirectories(context.Background(), daemon.FleetWorkspaceDirectories{
			Name: name, Paths: paths, Create: create,
		})
		a.onMain(func() {
			s.wsSaving = false
			if err == nil {
				a.reloadWorkspaces()
				a.reloadList()
			}
			if a.settings != s {
				return
			}
			if err != nil {
				s.wsErr = "保存工作空间目录失败: " + err.Error()
			} else {
				if create {
					s.wsName, s.wsPaths = "", nil
				} else {
					s.wsEdit, s.wsEditPaths = "", nil
				}
				a.reloadSettings()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) renameWorkspace(w source.Workspace, name string) {
	s := a.settings
	if s == nil {
		return
	}
	name = strings.TrimSpace(name)
	if name == "" {
		s.wsErr = "名称不能为空"
		return
	}
	s.wsErr = ""
	go func() {
		err := a.src.RenameWorkspace(context.Background(), w.Name, name)
		a.onMain(func() {
			if a.settings != s {
				return
			}
			if err != nil {
				s.wsErr = "重命名失败: " + err.Error()
			} else {
				s.rename = ""
				a.reloadWorkspaces()
				a.reloadSettings()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) removeSettingsWorkspace(name string) {
	s := a.settings
	if s == nil {
		return
	}
	go func() {
		err := a.src.RemoveWorkspace(context.Background(), name)
		a.onMain(func() {
			if a.settings != s {
				return
			}
			if err != nil {
				s.wsErr = "取消失败: " + err.Error()
			} else {
				a.reloadWorkspaces()
				a.reloadSettings()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// settingsRemote configures the daemon's gateway client. Turning remote mode
// off keeps the server and token, so turning it back on needs no retyping.
func (a *App) settingsRemote(c *ui.Context) {
	t := c.Theme()
	s := a.settings
	if _, ok := a.src.(source.RemoteConfigurer); !ok {
		ui.Text(c, "当前版本无法设置远程模式。").FontSize(11.5).TextColor(t.TextMuted)
		return
	}
	ui.Text(c, "远程模式通过网关读取其他机器上的会话。关闭后这里只显示本机会话；网关地址和令牌会保留，重新打开即可恢复。").
		FontSize(11.5).TextColor(t.TextMuted)

	row := ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).
		Padding(10, 12).Radius(8).Background(tint(t.Text, 0.03))
	row.Children(func() {
		ui.Icon(c, globeMark).Size(15, 15).TextColor(t.TextMuted)
		ui.Column(c).Grow(1).Gap(2).Children(func() {
			ui.Text(c, "远程模式").FontSize(12.5).FontWeight(600)
			hint := "只显示本机会话"
			if s.remoteOn {
				hint = "同时显示网关上的会话"
			}
			ui.Text(c, hint).FontSize(10.5).TextColor(t.TextMuted)
		})
		if s.remote.Enabled && s.remote.Connected {
			badge(c, "已连接", t.Success, tint(t.Success, 0.14))
		}
		// Flipping the switch takes effect at once; the fields below are saved
		// with the button.
		if ui.Switch(c, &s.remoteOn).Changed() {
			a.saveRemoteSettings()
		}
	})

	ui.Text(c, "网关地址").FontSize(11).TextColor(t.TextMuted)
	ui.TextInput(c, &s.remoteURL).Placeholder("https://gateway.example.com").FillWidth()

	ui.Text(c, "访问令牌").FontSize(11).TextColor(t.TextMuted)
	token := ui.TextInput(c, &s.remoteToken).FillWidth().Password()
	if s.remote.TokenSet {
		token.Placeholder("已保存，留空保持不变")
	} else {
		token.Placeholder("网关的访问令牌")
	}

	ui.Text(c, "CA 证书（可选）").FontSize(11).TextColor(t.TextMuted)
	ui.TextInput(c, &s.remoteCA).Placeholder("自签证书的 PEM 路径").FillWidth()

	ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
		label := "保存"
		if s.remoteSaving {
			label = "保存中…"
		}
		if ui.PrimaryButton(c, label).Clicked() {
			a.saveRemoteSettings()
		}
		if s.remoteSaved {
			ui.Text(c, "已保存").FontSize(10.5).TextColor(t.Success)
		}
		if s.remoteErr != "" {
			ui.Text(c, s.remoteErr).FontSize(10.5).TextColor(t.Danger).SingleLine().Tooltip(s.remoteErr)
		}
	})
	if s.remote.Error != "" && s.remoteErr == "" {
		ui.Text(c, "网关状态: "+s.remote.Error).FontSize(10.5).TextColor(t.Danger).
			SingleLine().Tooltip(s.remote.Error)
	}
}

// settingsMachineHead opens one machine's group on the Agent page: who it is,
// whether it is online, and how much it has collected. The agents under it are
// the ones that machine reported.
func (a *App) settingsMachineHead(c *ui.Context, m model.Machine) {
	t := c.Theme()
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Padding(4, 0, 0, 0).Children(func() {
		ui.Icon(c, machineMark).Size(13, 13).TextColor(t.TextMuted)
		ui.Text(c, m.Name).FontSize(13).FontWeight(700)
		if m.Local {
			badge(c, "本机", t.Success, tint(t.Success, 0.14))
		}
		ui.Spacer(c)
		ui.Text(c, fmt.Sprintf("%d 个会话", m.Sessions)).FontSize(10.5).TextColor(t.TextMuted)
		dot := t.TextMuted
		label := "离线"
		if m.Online {
			dot, label = t.Success, "在线"
		}
		ui.Row(c).Width(6).Height(6).Radius(3).Background(dot)
		ui.Text(c, label).FontSize(10.5).TextColor(dot)
		if !m.LastSeen.IsZero() {
			ui.Text(c, "最近心跳 "+relative(m.LastSeen)).FontSize(10.5).TextColor(t.TextMuted)
		} else if !m.Updated.IsZero() {
			ui.Text(c, "更新于 "+relative(m.Updated)).FontSize(10.5).TextColor(t.TextMuted)
		}
	})
}

func (a *App) settingsAgents(c *ui.Context) {
	t := c.Theme()
	s := a.settings
	if len(s.machines) == 0 {
		ui.Text(c, "还没有机器，无法读取 agent。").
			FontSize(11.5).TextColor(t.TextMuted)
		return
	}
	if s.defaultsErr != "" {
		ui.Text(c, s.defaultsErr).FontSize(11).TextColor(t.Danger)
	}
	for _, m := range s.machines {
		a.settingsMachineHead(c, m)
		if err := s.agentErrs[m.Name]; err != "" {
			ui.Text(c, "读取失败: "+err).FontSize(10.5).TextColor(t.Danger).SingleLine().Tooltip(err)
			continue
		}
		list := s.agents[m.Name]
		if len(list) == 0 {
			ui.Text(c, "没有上报 agent。").FontSize(10.5).TextColor(t.TextMuted)
			continue
		}
		for _, e := range list {
			e := e
			ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Start).
				Padding(10, 12).Radius(8).Background(tint(t.Text, 0.03)).Children(func() {
				engineAvatar(c, e.ID, 18)
				ui.Column(c).Grow(1).Gap(3).Children(func() {
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, e.Name).FontSize(12.5).FontWeight(600)
						if e.Installed {
							badge(c, "已安装", t.Success, tint(t.Success, 0.14))
						} else {
							badge(c, "未安装", t.TextMuted, tint(t.Text, 0.06))
						}
						if e.Version != "" {
							ui.Text(c, e.Version).FontSize(10.5).TextColor(t.TextMuted)
						}
					})
					if e.Path != "" {
						ui.Text(c, shortPath(e.Path)).FontSize(10.5).TextColor(t.TextMuted).
							SingleLine().Tooltip(e.Path)
					}
					// The default model is the picker below, so this line only
					// names what the CLI reported.
					if line, tip := agentModelsLine(e.Models, e.Efforts); line != "" {
						ui.Text(c, line).FontSize(10.5).TextColor(t.TextMuted).
							SingleLine().Tooltip(tip)
					} else if e.Installed {
						ui.Text(c, "没有读到模型列表").FontSize(10.5).TextColor(t.TextMuted)
					}
					if e.Installed {
						a.settingsAgentDefaults(c, m.Name, e)
					}
				})
			})
		}
	}
}

// agentModelsLine is the row's one line about the catalog: a few model names
// and how many there are, since a CLI can report dozens. The tooltip keeps
// them one per line.
func agentModelsLine(models, efforts []string) (line, tip string) {
	const shown = 3
	var parts []string
	if len(models) > 0 {
		list, more := models, ""
		if len(models) > shown {
			list, more = models[:shown], fmt.Sprintf(" … 共 %d 个模型", len(models))
		}
		parts = append(parts, "模型: "+strings.Join(list, ", ")+more)
		tip = strings.Join(models, "\n")
	}
	if len(efforts) > 0 {
		parts = append(parts, "思考: "+strings.Join(efforts, ", "))
		if tip != "" {
			tip += "\n\n"
		}
		tip += "思考: " + strings.Join(efforts, ", ")
	}
	return strings.Join(parts, " · "), tip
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

// usageSpan is the quick window the page reads. Yesterday is its own span, not
// a shorter range ending today, so its totals do not mix in today's rows.
type usageSpan int

const (
	spanToday usageSpan = iota
	spanYesterday
	spanLast3
	spanLast7
	spanLast30
)

var usageSpanLabels = []string{"今天", "昨天", "最近 3 天", "一周", "一个月"}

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

const (
	dimModel usageDimension = iota
	dimProvider
	dimProject
	dimEngine
	dimMachine
	// dimAll keeps every dimension, for the rows the page actually draws.
	dimAll
)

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

const usageUnknownProvider = "unpriced"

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

// usageBarModels is how many models get their own bar before the rest fold
// into 其他.
const usageBarModels = 4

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

func (a *App) settingsUsage(c *ui.Context) {
	t := c.Theme()
	s := a.settings
	a.settingsQuotaOverview(c)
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
	modelText := func(share usageShare) string { return usd(share.CostUSD) }
	modelNote := "按估算花费"
	if !report.Costly {
		modelValue = func(share usageShare) float64 { return float64(share.Calls) }
		modelText = func(share usageShare) string { return fmt.Sprintf("%d 次", share.Calls) }
		modelNote = "按调用次数，模型没有价格表"
	}
	ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Start).Children(func() {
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
	ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Start).Children(func() {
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
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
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
			summary := fmt.Sprintf("筛选后 %d 次", view.shown.Total.Calls)
			if view.shown.Costly {
				summary += " · " + usd(view.shown.Total.CostUSD)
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
		pickNote := fmt.Sprintf("%d 次", share.Calls)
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

// usageKPIs is the summary row: what the window cost, how much it was used
// and where the tokens went.
func (a *App) usageKPIs(c *ui.Context, report usageReport) {
	t := c.Theme()
	total := report.Total
	days := float64(max(report.Days, 1))
	cost := usd(total.CostUSD)
	costNote := fmt.Sprintf("平均每天 %s", usd(total.CostUSD/days))
	if !report.Costly {
		cost = "未定价"
		costNote = "没有找到价格表的模型"
	}
	hit := "—"
	if readable := total.Input + total.CacheRead; readable > 0 {
		hit = percentLabel(float64(total.CacheRead) / float64(readable))
	}
	ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Stretch).Children(func() {
		card := func(label, value, note string) {
			ui.Column(c).Basis(0).Grow(1).Gap(2).Padding(11, 12).Radius(9).
				Background(tint(t.Text, 0.03)).Children(func() {
				ui.Text(c, label).FontSize(10).TextColor(t.TextMuted)
				ui.Text(c, value).FontSize(16).FontWeight(700).SingleLine()
				ui.Text(c, note).FontSize(9.5).TextColor(t.TextMuted).SingleLine().Tooltip(note)
			})
		}
		card("估算花费", cost, costNote)
		card("调用", fmt.Sprintf("%d", total.Calls), fmt.Sprintf("平均每天 %.1f 次", float64(total.Calls)/days))
		card("输入", tokenCount(total.Input), "缓存命中 "+hit)
		card("输出", tokenCount(total.Output), "输出 token")
		card("缓存", tokenCount(total.CacheRead+total.CacheWrite),
			fmt.Sprintf("读 %s · 写 %s", tokenCount(total.CacheRead), tokenCount(total.CacheWrite)))
	})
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
			return usd(v)
		}
		return fmt.Sprintf("%.0f 次", v)
	}
	title, summary := "每日花费", usd(report.Total.CostUSD)
	if len(labels) == 24 {
		title = "每小时花费"
	}
	if !report.Costly {
		title, summary = "每日调用", fmt.Sprintf("%d 次", report.Total.Calls)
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
	ui.Column(c).Grow(1).Basis(0).Gap(10).Padding(14).Radius(9).Children(func() {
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
						ui.Text(c, name).FontSize(10.5).Grow(1).SingleLine().Tooltip(share.Name)
						ui.Text(c, percentLabel(share.Share)).FontSize(10.5).
							TextColor(t.TextMuted).Width(46)
						ui.Text(c, format(share)).FontSize(10.5).FontWeight(600).Width(70)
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
		ui.Row(c).FillWidth().Gap(10).Padding(0, 12, 6, 12).Children(func() {
			ui.Text(c, "模型").FontSize(10).TextColor(t.TextMuted).Grow(1)
			ui.Text(c, "工作区").FontSize(10).TextColor(t.TextMuted).Width(100)
			ui.Text(c, "Agent").FontSize(10).TextColor(t.TextMuted).Width(56)
			ui.Text(c, "机器").FontSize(10).TextColor(t.TextMuted).Width(92)
			ui.Text(c, "调用").FontSize(10).TextColor(t.TextMuted).Width(50)
			ui.Text(c, "输入").FontSize(10).TextColor(t.TextMuted).Width(58)
			ui.Text(c, "输出").FontSize(10).TextColor(t.TextMuted).Width(58)
			ui.Text(c, "缓存").FontSize(10).TextColor(t.TextMuted).Width(58)
			ui.Text(c, "估算").FontSize(10).TextColor(t.TextMuted).Width(76)
			ui.Text(c, "占比").FontSize(10).TextColor(t.TextMuted).Width(50)
		})
		for _, g := range groups {
			g := g
			share := 0.0
			if total > 0 {
				share = value(g) / total
			}
			cost := usd(g.CostUSD)
			if g.Unpriced && g.CostUSD <= 0 {
				cost = "?"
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
				ui.Text(c, g.Engine).FontSize(11).TextColor(t.TextMuted).Width(56).SingleLine()
				ui.Text(c, g.Machine).FontSize(11).TextColor(t.TextMuted).Width(92).SingleLine()
				ui.Text(c, fmt.Sprintf("%d", g.Calls)).FontSize(11).Width(50)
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

// usageAliasRow is one reported model id the mapping card offers.
type usageAliasRow struct {
	Reported string
	// Auto is the model automatic pricing resolves the id to, empty when the
	// price sheet does not know it.
	Auto string
	// Target is the model the user chose, empty for automatic.
	Target string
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
