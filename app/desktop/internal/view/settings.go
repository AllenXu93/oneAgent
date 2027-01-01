package view

import (
	"context"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// settingsState is the settings page's own data. It belongs to the window, so
// opening settings does not change the collection the sidebar is reading.
type settingsState struct {
	schedules     schedulePage
	memory        *memoryPage
	preset        *workspacePresetEditor
	sample        markdown.Options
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
	wsSavedPaths    []string
	wsRenamed       bool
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
	remote        source.RemoteSettings
	remoteURL     string
	remoteToken   string
	remoteCA      string
	remoteOn      bool
	remoteErr     string
	remoteSaved   bool
	remoteSaving  bool
	remoteLoading bool

	machines    []model.Machine
	agents      map[string][]source.EngineInfo
	agentErrs   map[string]string
	modelSync   map[string]modelSyncState
	defaultsErr string
	skillQuery  string
	skillDetail *skillDialog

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

const (
	settingsSchedulesTab = 9
	settingsAgentsTab    = 3
	settingsUsageTab     = 5
)

// settingsSections is the settings sidebar, with stable page IDs: the page
// beside it draws the one chosen.
var settingsSections = []struct {
	icon        *ui.SVG
	title, hint string
}{
	{gearMark, "通用", "设置桌面外观和任务提醒"},
	{workspaceMark, "工作空间", "侧栏视图、目录和环境映射"},
	{globeMark, "运行环境", "本机、远程机器与网关连接"},
	{terminalMark, "Agent", "Agent、模型与订阅额度"},
	{boltOutlineMark, "Skill", "查看各台机器上可用的技能和说明"},
	{usageMark, "消耗统计", "花费、token 与分布"},
	{listMark, "对话", "调整消息排版、发送方式和阅读习惯"},
	{gearMark, "记忆设置", "选择使用范围，统一设置记忆与复盘规则"},
	{listMark, "记忆管理", "查看、修改和删除保存在本机的记忆"},
	{listMark, "定时任务", "与使用同一网关和令牌的手机同步"},
}

// openSettings shows the settings page and starts reading what it lists.
func (a *App) openSettings() {
	if a.newChat != nil {
		a.newChat.cancelWaiting()
	}
	a.closeBoard()
	a.assistant = nil
	a.recap = nil
	a.settings = &settingsState{
		usageWindow: spanToday,
		usageAlias:  map[string]string{},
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
	s.remoteLoading = true
	a.background(func() {
		st, err := src.RemoteSettings(context.Background())
		a.onMain(func() {
			if a.settings != s {
				return
			}
			s.remoteLoading = false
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

func (s *settingsState) remoteDirty() bool {
	return s.remoteURL != s.remote.URL || s.remoteCA != s.remote.CA || s.remoteToken != ""
}

func (a *App) saveRemoteSettings() { a.writeRemoteSettings(false) }

// A mode switch uses the last accepted connection, including the stored token.
// Only the explicit Save action submits the contents of the editor.
func (a *App) writeRemoteSettings(modeOnly bool) {
	s := a.settings
	src, ok := a.src.(source.RemoteConfigurer)
	if s == nil || !ok || s.remoteSaving || s.remoteLoading {
		return
	}
	// Older daemons reuse the stored token on every blank submission.
	if url := strings.TrimSpace(s.remoteURL); !modeOnly && s.remote.TokenSet && url != "" && s.remoteToken == "" && strings.TrimRight(url, "/") != strings.TrimRight(s.remote.URL, "/") {
		s.remoteOn, s.remoteSaved, s.remoteErr = s.remote.Enabled, false, "更换网关地址时请重新填写访问令牌"
		return
	}
	change := source.RemoteSettingsChange{
		Enabled: s.remoteOn, URL: s.remoteURL, Token: s.remoteToken, CA: s.remoteCA,
	}
	if modeOnly {
		change.URL, change.Token, change.CA = s.remote.URL, "", s.remote.CA
		if change.Enabled && strings.TrimSpace(change.URL) == "" {
			s.remoteOn, s.remoteSaved, s.remoteErr = s.remote.Enabled, false, "请先保存网关地址，再开启远程模式"
			return
		}
	}
	s.remoteSaving, s.remoteErr, s.remoteSaved = true, "", false
	a.background(func() {
		st, err := src.SetRemoteSettings(context.Background(), change)
		a.onMain(func() {
			if err == nil {
				a.clearTurnResults()
				a.clearRemoteDetails()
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
				// Preserve any fields edited after the request left this window.
				if s.remoteURL == change.URL {
					s.remoteURL = st.URL
				}
				if s.remoteCA == change.CA {
					s.remoteCA = st.CA
				}
				if s.remoteToken == change.Token {
					s.remoteToken = ""
				}
				s.remote, s.remoteOn = st, st.Enabled
				s.remoteSaved = !s.remoteDirty()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	})
}

func (a *App) settingsSidebar(c *ui.Context) {
	s, t := a.settings, c.Theme()
	ink := a.colors(c).action
	ui.Column(c).Fill().Background(a.colors(c).sidebar).BorderEndWidth(1).BorderColor(t.Border).Children(func() {
		dragBand(c)
		ui.Row(c).FillWidth().AlignItems(ui.Center).Padding(16, 14, 8, 14).Gap(6).Children(func() {
			if iconAction(c, backMark, "返回应用", "返回应用").Clicked() {
				a.settings = nil
				if form := s.returnHandoff; form != nil && a.reviews.create == form {
					a.scanLinkedForm(form)
				}
			}
			ui.Text(c, "设置").FontSize(17).FontWeight(650)
		})
		ui.Scroll(c).Grow(1).MinHeight(0).FillWidth().Gap(3).Padding(0, 12, 16, 12).Children(func() {
			for _, group := range []struct {
				title string
				tabs  []int
			}{
				{"偏好", []int{0, 6, 1}}, {"环境与工具", []int{2, 3, 4, settingsSchedulesTab}}, {"记忆", []int{7, 8}}, {"用量", []int{5}},
			} {
				ui.Text(c, group.title).FontSize(11.5).FontWeight(550).TextColor(t.TextMuted).Padding(17, 10, 5, 10)
				for _, i := range group.tabs {
					item := settingsSections[i]
					selected := s.tab == i
					row := ui.ButtonBase(c).FillWidth().Height(36).Padding(0, 11).Gap(10).AlignItems(ui.Center).Radius(8).Label(item.title).Selected(selected).Justify(ui.Start)
					color := t.TextMuted
					if selected {
						row.Background(tint(ink, .11))
						color = ink
					} else if row.Hovered() {
						row.Background(tint(t.Text, .05))
					}
					row.Children(func() {
						ui.Icon(c, item.icon).Size(16, 16).TextColor(color)
						label := ui.Text(c, item.title).FontSize(13.5)
						if selected {
							label.FontWeight(600).TextColor(ink)
						}
					})
					if row.Clicked() {
						s.tab = i
						if i == settingsSchedulesTab {
							a.scheduleAction("list", "", nil)
						}
						if i == 7 || i == 8 {
							a.loadMemory()
						}
						a.pickOpen = ""
					}
				}
			}
		})
	})
}

func (a *App) settingsView(c *ui.Context) {
	t := c.Theme()
	s := a.settings
	section := settingsSections[min(max(s.tab, 0), len(settingsSections)-1)]
	width, _ := c.Size()
	pad := float32(34)
	if width < 900 {
		pad = 20
	}
	maxWidth := float32(846)
	if s.tab == 5 {
		maxWidth = 1050
	}
	ui.Column(c).Fill().Background(t.Background).Children(func() {
		ui.Row(c).FillWidth().MaxWidth(maxWidth).AlignSelf(ui.Center).Padding(20, pad, 18, pad).AlignItems(ui.Center).Gap(12).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(5).Children(func() {
				ui.Text(c, section.title).FontSize(23).FontWeight(680)
				ui.Text(c, section.hint).FontSize(12.5).TextColor(t.TextMuted).SingleLine()
			})
			if s.loading {
				ui.Spinner(c).Size(14, 14).Label("正在读取设置")
			}
		})
		if s.err != "" {
			ui.Text(c, s.err).FontSize(11).TextColor(t.Danger).Padding(6, 28).SingleLine().
				Tooltip(s.err)
		}
		if a.displayError != "" {
			ui.Row(c).Gap(10).Padding(6, 28).AlignItems(ui.Center).Children(func() {
				ui.Text(c, a.displayError).TextColor(t.Warning)
				if ui.Button(c, "重试保存").Clicked() {
					a.saveDisplay()
				}
			})
		}
		c.Key(s.tab)
		ui.Scroll(c).Grow(1).MinHeight(0).FillWidth().Children(func() {
			col := ui.Column(c).FillWidth().MaxWidth(maxWidth).AlignSelf(ui.Center).Padding(6, pad, 36, pad).Gap(18)
			col.Children(func() {
				switch s.tab {
				case 0:
					a.settingsGeneral(c)
				case 1:
					a.settingsWorkspaces(c)
				case 2:
					a.settingsRemote(c)
				case settingsSchedulesTab:
					a.settingsSchedules(c)
				case settingsAgentsTab:
					a.settingsAgents(c)
				case 4:
					a.settingsSkills(c)
				case 6:
					a.settingsConversation(c)
				case 7, 8:
					a.settingsMemory(c)
				default:
					a.settingsUsage(c)
				}
			})
		})
		if s.tab == 7 && s.memory != nil && !s.memory.busy && s.memory.snap.Book.Project != "" {
			ui.Divider(c)
			ui.Column(c).FillWidth().MaxWidth(maxWidth).AlignSelf(ui.Center).Padding(12, pad).Gap(8).Children(func() { a.memoryFooter(c, s.memory) })
		}
	})
	if s.skillDetail != nil {
		a.showSkill(c, s)
	}
}

func (a *App) settingsGeneral(c *ui.Context) {
	a.appearanceSettings(c)
	preferenceGroup(c, "任务提醒", func() {
		if _, ok := a.src.(islandPrefs); ok {
			a.islandSetting(c)
			ui.Divider(c)
			if a.island.enabled {
				preferenceRow(c, "灵动岛截屏保护", "请求系统在截图和录屏时隐藏灵动岛，效果取决于系统和录屏工具。", func() {
					if ui.Switch(c, &a.display.IslandPrivacy).Label("灵动岛截屏保护").Changed() {
						if w := a.island.panel; w != nil {
							w.SetContentProtection(a.display.IslandPrivacy)
						}
						a.saveDisplay()
					}
				})
				ui.Divider(c)
			}
		}
		enabled := a.notificationsEnabled()
		preferenceRow(c, "系统通知", "任务完成或失败时发送通知，点击可打开对应轮次。关闭后仅在应用内提示。", func() {
			if ui.Switch(c, &enabled).Label("系统通知").Changed() {
				a.setNotificationsEnabled(enabled)
			}
		})
		ui.Divider(c)
		preferenceRow(c, "测试通知", "检查系统是否允许 oneAgent 显示通知。", func() {
			if ui.Button(c, "发送测试通知").Clicked() {
				// The first notification may wait on the system's permission prompt,
				// so it runs off the frame that asked for it.
				go func() {
					err := mygo.NewNotification(mygo.NotificationOptions{
						Title: "oneAgent · 测试通知",
						Body:  "系统通知已开启，任务完成和失败会在这里提醒你。",
					}).ShowContext(context.Background())
					// A denied permission is otherwise invisible: the banner simply
					// never appears. Surface it in the window's status line.
					a.onMain(func() {
						a.sidebarResult("系统通知发送", err)
						if a.win != nil {
							a.win.Invalidate()
						}
					})
				}()
			}
		})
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
