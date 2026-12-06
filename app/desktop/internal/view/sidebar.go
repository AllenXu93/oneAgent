package view

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

func (a *App) sidebar(c *ui.Context) {
	if a.settings != nil {
		a.settingsSidebar(c)
		return
	}
	t := c.Theme()
	colors := a.colors(c)
	all := a.sessions
	home := a.mode == modeHome
	var visible []model.Session
	var roots []*tree.Node
	if home {
		visible = a.homeSessions()
	} else {
		visible, roots = a.sidebarTree()
	}

	ui.Column(c).Fill().Background(colors.sidebar).BorderEndWidth(1).BorderColor(t.Border).
		Children(func() {
			sidebarTitleBar(c, true, func() {
				a.sidebarCollapsed = true
				a.paperSidebarOpen = false
			})
			// The sidebar leads with the two things a conversation list is
			// for, as quiet rows rather than filled controls: start one, or
			// find one. The search field appears in place of its row, so the
			// list keeps the sidebar's width for rows.
			ui.Column(c).Padding(8, 10, 6, 10).Gap(1).Children(func() {
				// The machine picker scopes every tab, so it sits above them
				// and stays put when the tab changes: the picker says whose
				// conversations these are, the filter stays beside it.
				ui.Row(c).FillWidth().AlignItems(ui.Center).Padding(0, 0, 3, 0).
					Children(func() {
						a.machinePicker(c)
						ui.Spacer(c)
						a.filterButton(c)
					})
				a.sidebarRow(c, plusMark, "新建对话", func() { a.openNewChat("") })
				if a.searching || strings.TrimSpace(a.query) != "" {
					ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(0, 2).Children(func() {
						field := ui.SearchField(c, &a.query).Placeholder("搜索会话").Grow(1)
						if a.searching {
							field.AutoFocus()
						}
						close := ui.Text(c, "取消").FontSize(11).TextColor(t.TextMuted).
							Padding(4, 6).Radius(6)
						if close.Hovered() {
							close.Background(t.SurfaceHover).TextColor(t.Text)
						}
						if close.Clicked() {
							a.searching, a.query = false, ""
						}
					})
				} else {
					a.sidebarRow(c, searchMark, "搜索", func() { a.searching = true })
				}
				a.sidebarRow(c, recapMark, "会话回顾", func() { a.openRecap() })

				ui.Row(c).FillWidth().Gap(4).AlignItems(ui.Center).Padding(5, 2, 1, 2).Children(func() {
					a.lightTabsOf(c, &a.mode, []sideTab{
						{"会话", modeHome},
						{"活跃", int(tree.ByActivity)},
						{"目录", int(tree.ByLocal)},
						{"工作空间", int(tree.ByWorkspace)},
					})
					ui.Spacer(c)
					if a.mode == int(tree.ByWorkspace) {
						add := footerIcon(c, plusMark, "新建工作空间")
						if add.Clicked() {
							a.pickWorkspaceDir()
						}
					}
				})
				if home {
					a.workspaceChips(c)
				}
			})

			if a.edit != nil {
				a.editForm(c)
			}

			if a.listErr != "" {
				// Errors are the one text the user has to read whole: a size
				// up from the meta text, and two lines before the ellipsis.
				ui.Text(c, a.listErr).FontSize(11.5).TextColor(t.Danger).Padding(2, 12).MaxLines(2).
					Tooltip(a.listErrTip())
			}
			if a.uiErr != "" {
				ui.Text(c, a.uiErr).FontSize(11.5).TextColor(t.Danger).Padding(2, 12).MaxLines(2).
					Tooltip(a.uiErr)
			}

			// The rows sit on the sidebar itself, as they do in the client
			// this window answers to: the list is not a second sheet, and a
			// selected row is the only thing raised above the chrome.
			ui.Column(c).Grow(1).FillWidth().Padding(6, 9, 4, 9).Children(func() {
				ui.Scroll(c).TrackScroll(&a.tree).Grow(1).FillWidth().Padding(8, 6).
					Children(func() {
						if home {
							a.homeView(c, visible)
							return
						}
						// The workspace view only shows rows a workspace
						// claims. Say where the rest are instead of letting
						// them seem lost.
						if a.mode == int(tree.ByWorkspace) {
							if n := tree.Unassigned(visible, a.treeWorkspaces()); n > 0 {
								a.unassignedHint(c, n)
							}
						}
						if len(roots) == 0 {
							message := "没有匹配的 session"
							switch {
							case a.mode == int(tree.ByWorkspace) && len(a.workspaces) == 0:
								message = "还没有工作空间。点右上角 + 从目录新建，或在目录的「…」菜单里设为 workspace。"
							case a.mode == int(tree.ByWorkspace):
								message = "还没有会话落在工作空间目录里"
							case len(all) == 0 && a.listErr == "":
								message = "还没有收集到 session"
							case len(visible) == 0 && a.mode == int(tree.ByLocal):
								message = "本机没有匹配的 session"
							}
							ui.Text(c, message).FontSize(12).TextColor(t.TextMuted).Padding(10)
							return
						}
						a.treeView(c, roots)
					})
			})
			if home && a.statusFilter != sidebarArchived {
				a.unreadPanel(c)
			}

			ui.Divider(c)
			ui.Row(c).Padding(12, 16, 6, 16).Gap(8).AlignItems(ui.Center).Children(func() {
				// The footer's controls are icons: the bar is narrow enough
				// that words break across lines, and the counts beside them
				// carry the only text worth reading.
				ui.Text(c, fmt.Sprintf("%d / %d", len(visible), len(all))).
					FontSize(10.5).TextColor(t.TextMuted).SingleLine().
					Tooltip(fmt.Sprintf("共 %d 个会话，显示 %d 个", len(all), len(visible)))
				if archived := a.archivedCount(); archived > 0 || a.statusFilter == sidebarArchived {
					tip := fmt.Sprintf("已归档 %d · 仅看已归档", archived)
					fg := t.TextMuted
					if a.statusFilter == sidebarArchived {
						tip, fg = "返回未归档会话", t.Text
					}
					btn := ui.Row(c).Gap(3).AlignItems(ui.Center).
						Padding(3, 6).Radius(6).Tooltip(tip)
					if btn.Hovered() {
						btn.Background(t.SurfaceHover)
					}
					btn.Children(func() {
						ui.Icon(c, archiveMark).Size(12, 12).TextColor(fg)
						ui.Text(c, strconv.Itoa(archived)).FontSize(10.5).
							TextColor(fg).SingleLine()
					})
					if btn.Clicked() {
						if a.statusFilter == sidebarArchived {
							a.statusFilter = ""
						} else {
							a.statusFilter = sidebarArchived
						}
					}
				}
				ui.Spacer(c)
				settings := footerIcon(c, gearMark, "设置")
				if settings.Clicked() {
					a.openSettings()
				}
				icon, next := moonMark, "enconvo-dark"
				switch a.theme {
				case "enconvo-dark":
					icon, next = sunMark, defaultPalette
				case paperPalette:
					icon, next = sunMark, defaultPalette
				}
				appearance := footerIcon(c, icon, appearanceLabel(a.theme)+" · 切换到"+appearanceLabel(next))
				if appearance.Clicked() {
					a.setTheme(next)
				}
				tip := "刷新"
				if a.refreshing {
					tip = "正在刷新…"
				}
				refresh := footerIcon(c, refreshMark, tip)
				if refresh.Clicked() && !a.refreshing {
					a.refreshAsync(false)
				}
			})
			ui.Text(c, a.status).FontSize(10.5).TextColor(t.TextMuted).SingleLine().
				Padding(0, 12, 7, 12).Tooltip(a.status)
		})
}

// footerIcon is a compact icon action in the sidebar's footer, where a word
// would break across lines.
func footerIcon(c *ui.Context, icon *ui.SVG, tip string) ui.Element {
	t := c.Theme()
	btn := ui.Row(c).Size(24, 24).Justify(ui.Center).AlignItems(ui.Center).
		Radius(7).Background(tint(t.TextMuted, 0.08)).Tooltip(tip)
	if btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		ui.Icon(c, icon).Size(12, 12).TextColor(t.TextMuted)
	})
	return btn
}

// unassignedHint explains the one rule that makes the workspace view look
// incomplete: rows no workspace claims are not listed here. It doubles as a
// shortcut to the view that does list them.
func (a *App) unassignedHint(c *ui.Context, n int) {
	t := c.Theme()
	row := ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).
		Padding(6, 8).Radius(7).Background(tint(t.Text, 0.03))
	if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Text(c, fmt.Sprintf("%d 个会话不属于任何工作空间", n)).FontSize(11).
			TextColor(t.TextMuted).Grow(1).SingleLine()
		ui.Text(c, "在本地查看 →").FontSize(11).TextColor(t.Text).SingleLine()
	})
	if row.Clicked() {
		a.mode = int(tree.ByLocal)
	}
}

// sidebarRow is a navigation row: an icon, a label and nothing raised until
// the pointer is on it. The reference client uses this row for every place in
// its sidebar, and its calm is what makes a long list readable.
func (a *App) sidebarRow(c *ui.Context, icon *ui.SVG, label string, run func()) {
	t := c.Theme()
	row := ui.Row(c).FillWidth().Gap(9).AlignItems(ui.Center).Padding(6, 8).Radius(8)
	if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Icon(c, icon).Size(15, 15).TextColor(t.TextMuted)
		ui.Text(c, label).FontSize(13).TextColor(t.Text)
	})
	if row.Clicked() {
		run()
	}
}

// sideTab is one choice of the sidebar's small in-place switch: the label
// shown and the mode value it selects, which need not be its position.
type sideTab struct {
	label string
	value int
}

// lightTabs is the index-valued switch, for callers whose choices are 0..n-1.
func (a *App) lightTabs(c *ui.Context, selected *int, labels ...string) {
	tabs := make([]sideTab, len(labels))
	for i, label := range labels {
		tabs[i] = sideTab{label, i}
	}
	a.lightTabsOf(c, selected, tabs)
}

// lightTabsOf is the small in-place switch the reference client uses for two
// or three views: a quiet track, and a white pill on the choice. It replaces
// the filled segmented control so the sidebar and header stay light.
func (a *App) lightTabsOf(c *ui.Context, selected *int, tabs []sideTab) {
	t := c.Theme()
	ui.Row(c).Gap(1).Padding(2).Radius(8).Background(tint(t.Text, 0.045)).
		Children(func() {
			for _, tab := range tabs {
				el := ui.Text(c, tab.label).FontSize(11.5).Padding(4, 8).Radius(6)
				if tab.value == *selected {
					el.FontWeight(600).TextColor(t.Text).Background(t.Surface).
						Border(1, tint(t.Text, 0.08))
				} else {
					el.TextColor(t.TextMuted)
					if el.Hovered() {
						el.TextColor(t.Text)
					}
				}
				if el.Clicked() {
					*selected = tab.value
				}
			}
		})
}

// filterButton keeps the list's filters in one panel sized to their labels,
// instead of a chain of submenus that takes the menu system's wide minimum.
func (a *App) filterButton(c *ui.Context) {
	t := c.Theme()
	btn := ui.Row(c).Gap(3).AlignItems(ui.Center).Padding(4, 6).Radius(6).
		Tooltip("筛选会话")
	if btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		label := "筛选"
		if a.statusFilter != "" {
			label += " · " + string(a.statusFilter)
		} else if len(a.engineChoices) > 0 {
			label += fmt.Sprintf(" · %d 个引擎", len(a.engineChoices))
		}
		ui.Text(c, label).FontSize(11).TextColor(t.TextMuted).SingleLine()
		ui.Icon(c, chevronDownMark).Size(7, 7).TextColor(t.TextMuted)
	})

	spec := pickSpec{min: 130, max: 240, multi: true}
	spec.actions = []pickAction{{label: "完成", run: func() { a.pickOpen = "" }}}
	if a.mode == int(tree.ByActivity) {
		opts := make([]pickOption, 0, len(a.windowOptions()))
		for _, w := range a.windowOptions() {
			opts = append(opts, pickOption{label: w, value: w, checked: w == a.windowChoice})
		}
		spec.sections = append(spec.sections, pickSection{title: "时间范围", options: opts})
	}
	engines := []pickOption{{label: "全部引擎", value: "engine:", checked: len(a.engineChoices) == 0}}
	for _, e := range a.engineOptions() {
		engines = append(engines, pickOption{label: e, value: "engine:" + e, checked: slices.Contains(a.engineChoices, e)})
	}
	spec.sections = append(spec.sections, pickSection{title: "引擎（可多选）", options: engines})

	statuses := []pickOption{{label: "全部", value: "status:", checked: a.statusFilter == ""}}
	for _, status := range []sidebarStatus{sidebarActive, sidebarRunning, sidebarWaiting, sidebarCompleted, sidebarFailed, sidebarArchived} {
		statuses = append(statuses, pickOption{
			label: string(status), value: "status:" + string(status), checked: a.statusFilter == status,
		})
	}
	spec.sections = append(spec.sections, pickSection{title: "状态", options: statuses})

	a.pickOpenOn(c, btn, "filter", spec, func(v string) {
		if engine, ok := strings.CutPrefix(v, "engine:"); ok {
			a.toggleSidebarEngine(engine)
		} else if status, ok := strings.CutPrefix(v, "status:"); ok {
			a.statusFilter = sidebarStatus(status)
		} else {
			a.windowChoice = v
		}
		a.invalidate()
	})
}

type sidebarStatus string

const (
	sidebarActive    sidebarStatus = "仅活跃"
	sidebarRunning   sidebarStatus = "运行中"
	sidebarWaiting   sidebarStatus = "待回答"
	sidebarCompleted sidebarStatus = "已完成"
	sidebarFailed    sidebarStatus = "失败"
	sidebarArchived  sidebarStatus = "已归档"
)

func (a *App) toggleSidebarEngine(engine string) {
	if engine == "" {
		a.engineChoices = nil
	} else if i := slices.Index(a.engineChoices, engine); i >= 0 {
		a.engineChoices = slices.Delete(a.engineChoices, i, i+1)
	} else {
		a.engineChoices = append(a.engineChoices, engine)
	}
}

// sidebarScopeMatch scopes the rows eligible to appear in the grouped list.
func (a *App) sidebarScopeMatch(s model.Session) bool {
	if len(a.engineChoices) > 0 && !slices.Contains(a.engineChoices, strings.ToLower(s.Engine)) {
		return false
	}
	return s.Archived == (a.statusFilter == sidebarArchived)
}

func (status sidebarStatus) matches(s model.Session) bool {
	switch status {
	case sidebarActive:
		return s.Active
	case sidebarRunning:
		return runningStatus(s.Status) || s.Status == "held"
	case sidebarWaiting:
		return s.Status == "waiting" || s.Status == "incomplete" && s.IncompleteReason == "input_required"
	case sidebarCompleted, sidebarFailed:
		return statusLabel(s.Status, s.IncompleteReason) == string(status)
	default:
		return true
	}
}

// colors is the palette in use, including the planes that ui.Theme has no
// fields for.
func (a *App) colors(c *ui.Context) themeColors {
	cols := colorsFor(a.theme, c.Theme().Dark)
	// The gray bubble is a choice over the palette's tint; the paper palette
	// keeps its own paper-colored bubble either way.
	if a.bubbleStyle == "gray" && a.theme != paperPalette {
		if c.Theme().Dark {
			cols.bubble = ui.Hex("#2E2F34")
		} else {
			cols.bubble = ui.Hex("#F0F0F2")
		}
	}
	return cols
}

// setBubbleStyle switches the user bubble's look at once and saves it for
// the next launch, the way setTheme does.
func (a *App) setBubbleStyle(name string) {
	if a.bubbleStyle == name {
		return
	}
	a.bubbleStyle = name
	a.uiErr = ""
	go func() {
		prefs, ok := a.src.(bubblePrefs)
		if !ok {
			return
		}
		err := prefs.SetBubbleStyle(name)
		a.onMain(func() {
			if err != nil {
				a.uiErr = "保存气泡样式失败: " + err.Error()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// setHeaderAutoHide switches whether the header's toolbar waits for the
// pointer, and saves the choice for the next launch.
func (a *App) setHeaderAutoHide(hide bool) {
	if a.headerAutoHide == hide {
		return
	}
	a.headerAutoHide = hide
	a.uiErr = ""
	go func() {
		prefs, ok := a.src.(headerPrefs)
		if !ok {
			return
		}
		err := prefs.SetHeaderAutoHide(hide)
		a.onMain(func() {
			if err != nil {
				a.uiErr = "保存工具栏设置失败: " + err.Error()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// setTheme switches the skin at once and saves it for the next launch. The
// frame is repainted before the write finishes, so the choice never waits on
// the disk.
func (a *App) setTheme(name string) {
	name = normalizePalette(name)
	if name == a.theme {
		return
	}
	a.theme = name
	a.readingSession = ""
	a.paperSidebarOpen = false
	a.uiErr = ""
	go func() {
		err := a.src.SetTheme(context.Background(), name)
		a.onMain(func() {
			if err != nil {
				a.uiErr = "保存外观失败: " + err.Error()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// treeView builds the sidebar's rows with TreeBase, so the keyboard can move
// among them and open branches. A branch the user has not touched follows
// DefaultOpen, which keeps only the newest few conversations' folders open.
// Writing that default back would freeze it, so a folder stays closed even
// after a newer conversation lands in it.
func (a *App) treeView(c *ui.Context, roots []*tree.Node) {
	var groups map[store.Ref]*reviewGroup
	if a.mode == int(tree.ByActivity) || a.mode == int(tree.ByWorkspace) {
		var membership map[string]store.Ref
		groups, membership = a.reviewGroups()
		roots = groupReviewRows(roots, groups, membership)
	}
	defaults := tree.DefaultOpen(roots)
	tr := ui.TreeBase(c)
	tr.Root.Gap(4).Children(func() {
		var build func(n *tree.Node, handoffMember bool)
		build = func(n *tree.Node, handoffMember bool) {
			c.Key(n.Key)
			initial, touched := a.expanded[n.Key]
			if !touched {
				initial = n.DefaultOpen() && defaults[n.Key]
			}
			open := initial
			var branch *bool
			if n.Branch() {
				branch = &open
			}
			item := tr.Item(branch)
			if n.Session != nil {
				a.sessionRow(c, item, n, &open, handoffMember)
			} else if n.Task != nil {
				a.reviewTaskRow(c, item, n, &open, groups)
			} else {
				a.directoryRow(c, item, n, open)
				if item.Row.Clicked() {
					open = !open
				}
			}
			// Right and Left change open through the pointer. A click toggles
			// it here. Either one is the user's choice and has to stick;
			// the default itself is not stored.
			if open != initial {
				if a.expanded == nil {
					a.expanded = map[string]bool{}
				}
				a.expanded[n.Key] = open
			}
			children := item.Group(func() {
				sessions, dirs, hidden := tree.ShownChildren(n, n.Session != nil || a.showAll[n.Key])
				for _, child := range sessions {
					build(child, n.Task != nil)
				}
				if hidden > 0 {
					a.expandRest(c, tr, n, hidden)
				}
				for _, child := range dirs {
					build(child, false)
				}
			})
			if n.Task != nil && open {
				border := c.Theme().Border
				children.Draw(func(p *ui.Painter, r ui.Rect) {
					x := r.X + 15 + 12*float32(n.Depth)
					p.Line(x, r.Y, x, r.Y+r.H-3, 1, border)
				})
			}
		}
		for _, root := range roots {
			build(root, false)
		}
	})
}

// expandRest is the explicit control under the first few sessions of a
// branch. The folders below it stay visible; the remaining sessions appear
// only after this row is chosen.
func (a *App) expandRest(c *ui.Context, tr ui.TreeParts, n *tree.Node, hidden int) {
	t := c.Theme()
	c.Key(n.Key + "#more")
	item := tr.Item(nil)
	row := item.Row.FillWidth().Clip().AlignItems(ui.Center).
		Padding(4, 8).PaddingStart(18 + 12*float32(n.Depth+1)).Radius(7)
	if row.Hovered() {
		row.Background(tint(t.Text, 0.035))
	}
	label := fmt.Sprintf("展开其余 %d 个", hidden)
	row.Children(func() {
		ui.Text(c, label).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
	})
	if row.Clicked() {
		if a.showAll == nil {
			a.showAll = map[string]bool{}
		}
		a.showAll[n.Key] = true
	}
}

func (a *App) directoryRow(c *ui.Context, item ui.TreeItemParts, n *tree.Node, open bool) {
	t := c.Theme()
	label, ws := a.groupLabel(n)
	row := item.Row.FillWidth().Clip().Gap(7).AlignItems(ui.Center).
		Padding(6, 8).PaddingStart(4 + 12*float32(n.Depth)).Radius(7)
	if row.Hovered() {
		row.Background(tint(t.Text, 0.035))
	}
	row.Children(func() {
		if len(n.Children) > 0 {
			arrow := chevronRightMark
			if open {
				arrow = chevronDownMark
			}
			ui.Icon(c, arrow).Size(9, 9).TextColor(t.TextMuted)
		} else {
			// An empty workspace still gets a row, but there is nothing to
			// open; leave the arrow's space so names line up.
			ui.Row(c).Width(9)
		}
		icon, color := folderMark, t.TextMuted
		switch {
		case n.MachineRoot:
			icon = machineMark
		case n.Project || ws != "":
			icon = workspaceMark
		}
		ui.Icon(c, icon).Size(13, 13).TextColor(color)
		tip := n.ActionPath()
		if tip == "" {
			tip = "机器 · " + n.Name
		}
		if n.Project {
			tip = "项目 · " + n.Name + "\n" + n.ProjectPath
		}
		ui.Text(c, label).FontSize(12.5).FontWeight(550).SingleLine().Grow(1).
			Tooltip(tip)
		if n.Workspace && n.Pinned {
			ui.Icon(c, pinMark).Size(10, 10).TextColor(t.TextMuted)
		}
		ui.Text(c, strconv.Itoa(n.Count)).FontSize(10).TextColor(t.TextMuted)
		if n.MachineRoot {
			return
		}
		// The two actions a directory gets most often, next to the row itself:
		// the menu, and a conversation started in this directory.
		keys := archivableKeys(n)
		more := ui.Row(c).Width(20).Height(20).Radius(5).
			Justify(ui.Center).AlignItems(ui.Center).Tooltip("更多").
			Menu(func(m *ui.Menu) { a.directoryMenu(m, n, ws, keys) })
		if more.Hovered() {
			more.Background(t.SurfaceHover)
		}
		more.Children(func() {
			ui.Icon(c, moreMark).Size(13, 13).TextColor(t.TextMuted)
		})
		if n.ActionPath() != "" && (nodeMachine(n) != "" || !nodeRemote(n)) {
			open := func() { a.openGroupChat(n) }
			tip := "新对话"
			if n.Project {
				tip = "在项目目录新对话"
			}
			if machine := nodeMachine(n); machine != "" {
				tip = "在 " + machine + " 新对话"
			}
			add := ui.Row(c).Width(20).Height(20).Radius(5).
				Justify(ui.Center).AlignItems(ui.Center).Tooltip(tip).
				OnClick(open)
			if add.Hovered() {
				add.Background(t.SurfaceHover)
			}
			add.Children(func() {
				ui.Icon(c, plusMark).Size(13, 13).TextColor(t.TextMuted)
			})
		}
	})
	if n.MachineRoot {
		return
	}
	keys := archivableKeys(n)
	row.ContextMenu(func(m *ui.Menu) { a.directoryMenu(m, n, ws, keys) })
}

// directoryMenu fills the actions a directory row offers, from both its
// right-click menu and its "…" button.
func (a *App) directoryMenu(m *ui.Menu, n *tree.Node, ws string, keys []string) {
	if n.Project {
		a.projectMenu(m, n, keys)
		return
	}
	if n.Path != "" {
		if machine := nodeMachine(n); machine != "" && !n.Workspace {
			// A remote directory can start a conversation there, through the
			// same command queue that carries messages.
			if m.Item("在 " + machine + " 新对话").Chosen() {
				a.openNewChatMachine(n.Path, machine)
			}
			if m.Item("复制路径").Chosen() {
				copyText(n.Path)
			}
			if len(keys) > 0 {
				m.Separator()
			}
		} else if nodeRemote(n) && !n.Workspace {
			// Remote rows from more than one machine share this path; there is
			// no single machine a new conversation could run on.
			if m.Item("复制路径").Chosen() {
				copyText(n.Path)
			}
			if len(keys) > 0 {
				m.Separator()
			}
		} else {
			// A workspace belongs to one machine's registry, so only a local
			// directory is registered or found in the Finder.
			if m.Item("新对话").Chosen() {
				a.openNewChat(n.Path)
			}
			m.Separator()
			if ws == "" {
				if m.Item("设为 workspace…").Chosen() {
					a.beginWorkspaceCreate(n.Path)
				}
			} else {
				if a.workspacePinned(ws) {
					if m.Item("取消置顶工作空间").Chosen() {
						a.setWorkspacePinned(ws, false)
					}
				} else if m.Item("置顶工作空间").Chosen() {
					a.setWorkspacePinned(ws, true)
				}
				if m.Item("重命名 workspace…").Chosen() {
					a.beginWorkspaceRename(ws)
				}
				m.Separator()
				if m.Item("取消 workspace").Chosen() {
					a.removeWorkspace(ws)
				}
			}
			m.Separator()
			if m.Item("复制路径").Chosen() {
				copyText(n.Path)
			}
			if nodeMachine(n) == "" && m.Item("浏览文件").Chosen() {
				a.browseFolder(n.Path)
			}
			if m.Item("在 Finder 中显示").Chosen() {
				revealPath(n.Path)
			}
			if len(keys) > 0 {
				m.Separator()
			}
		}
	}
	// A finished project's whole folder is often ready to put away at once.
	if len(keys) > 0 && m.Item(fmt.Sprintf("归档此目录的 %d 个会话", len(keys))).Chosen() {
		a.archiveSessions(keys)
	}
}

// archivableKeys lists the sessions a directory row covers: its own session
// rows and everything under its child directories, skipping what is already
// archived. The folder's count and the menu's number come from the same rows.
func archivableKeys(n *tree.Node) []string {
	var keys []string
	var walk func(*tree.Node)
	walk = func(node *tree.Node) {
		if node.Session != nil {
			if !node.Session.Archived {
				keys = append(keys, node.Session.Key)
			}
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	walk(n)
	return keys
}

func (a *App) sessionRow(c *ui.Context, item ui.TreeItemParts, n *tree.Node, open *bool, handoffMember bool) {
	t := c.Theme()
	s := n.Session
	row := item.Row.FillWidth().Clip().Gap(7).AlignItems(ui.Center).
		Padding(7, 8).PaddingStart(4 + 12*float32(n.Depth)).Radius(8)
	selected := a.sessionRowSelected(s)
	a.styleSessionRow(row, t, selected)
	row.Children(func() {
		if n.Branch() {
			arrow := chevronRightMark
			if *open {
				arrow = chevronDownMark
			}
			toggle := ui.Row(c).Width(12).Height(18).AlignItems(ui.Center).
				Tooltip(fmt.Sprintf("子 Agent %d · 点击展开或折叠", n.Count-1))
			toggle.Children(func() { ui.Icon(c, arrow).Size(9, 9).TextColor(t.TextMuted) })
			if toggle.Clicked() {
				*open = !*open
			}
		} else {
			// Sessions sit one level below their directory. The directory name
			// starts after 9+7+13+7; eight points here plus 7+14+7 puts the
			// session title at the same x, instead of a few points right of it.
			ui.Row(c).Width(8)
		}
		a.sessionRowBody(c, s, selected, n.Count-1, handoffMember)
	})
	if row.Clicked() {
		a.openSession(s.Key)
	}
	row.ContextMenu(func(m *ui.Menu) { a.sessionMenu(m, s) })
}

// sessionRowSelected says whether the row is the conversation on screen.
// Starting a new conversation means the list has no current row: the window
// is no longer showing the session it was on.
func (a *App) sessionRowSelected(s *model.Session) bool {
	return a.selected == s.Key && a.newChat == nil && a.reviews.overview.NativeID == ""
}

// styleSessionRow gives a session row its states. The selected row is a
// raised card on the sidebar's plane — the one object lifted above the
// chrome, as the reference client's list does — rather than a darker smudge
// of the same gray.
func (a *App) styleSessionRow(row ui.Element, t *ui.Theme, selected bool) {
	switch {
	case selected:
		row.Background(t.Surface).Border(1, t.Border)
	case row.Hovered():
		row.Background(tint(t.Text, 0.035))
	}
}

// sessionRowBody is what every session row shows, in the tree and in the
// home list alike: mark, title, state, time. Cost and the long status stay
// in the tooltip, where they are available without competing with the title.
// subs is the count of folded sub-agent rows, zero in the flat list.
func (a *App) sessionRowBody(c *ui.Context, s *model.Session, selected bool, subs int, handoffMember bool) {
	t := c.Theme()
	if selected && a.theme == paperPalette {
		ui.Box(c).Absolute().Left(1).Top(6).Bottom(6).Width(3).Radius(2).Background(paperLight.fileInk).IgnoreInput(true)
	}
	engineAvatar(c, s.Engine, 14)
	title := ui.Text(c, tree.AgentLabel(*s)).FontSize(12.5).SingleLine().Grow(1).Tooltip(a.sessionTip(s))
	if subs > 0 {
		ui.Text(c, fmt.Sprintf("子 Agent %d", subs)).FontSize(10).TextColor(t.TextMuted).SingleLine()
	}
	if selected {
		title.FontWeight(600)
	}
	running := runningStatus(s.Status)
	// Work in flight steps back: the row is alive but wants nothing, so its
	// title dims and the spinner on the right carries the state.
	if running && !s.Unread {
		title.TextColor(t.TextMuted)
	}
	if s.Followed {
		ui.Icon(c, starMark).Size(10, 10).TextColor(t.Accent)
	}
	if s.Pinned {
		ui.Icon(c, pinMark).Size(10, 10).TextColor(t.TextMuted)
	}
	completed := s.Status == "completed" || s.Status == "done"
	now := time.Now()
	switch {
	case running:
		// Work in flight is yellow and moving; a dot reads as an outcome.
		ui.Spinner(c).Size(8, 8).TextColor(t.Warning).
			Tooltip(statusLabel(s.Status, s.IncompleteReason))
	case s.Unread && (completed || s.Status == ""):
		// A finished answer stays green even as an unread mark; the accent
		// is nearly black in this palette and reads as a hole, not a state.
		dot := t.Accent
		if completed {
			dot = t.Success
		}
		ui.Row(c).Width(6).Height(6).Radius(3).Background(dot).Tooltip("未读")
	case s.Status != "" && !quietStatus(s.Status, s.IncompleteReason, s.Updated, now):
		// A turn that stopped short says so in words, not only in a colored
		// dot: 「等回答」「失败」read at a glance, where amber and red dots had
		// to be told apart by hue alone.
		color := statusColor(t, s.Status)
		ui.Row(c).Gap(4).AlignItems(ui.Center).
			Tooltip(statusLabel(s.Status, s.IncompleteReason)).Children(func() {
			ui.Row(c).Width(6).Height(6).Radius(3).Background(color)
			ui.Text(c, statusLabel(s.Status, s.IncompleteReason)).
				FontSize(10).FontWeight(600).TextColor(color).SingleLine()
		})
	}
	when := t.TextMuted
	if s.Unread {
		when = t.Text
		title.FontWeight(600)
	}
	at := s.Updated
	if handoffMember {
		at = reviewSessionTime(*s)
	}
	ui.Text(c, relative(at)).FontSize(10.5).TextColor(when).SingleLine()
}

// sessionTip is the hover text of a session row: the full title, then the
// facts the one line has no room for.
func (a *App) sessionTip(s *model.Session) string {
	tip := s.Title
	if s.ParentThreadID != "" {
		tip = tree.AgentLabel(*s) + "\n" + tip
	}
	if s.Status != "" {
		tip += "\n" + statusLabel(s.Status, s.IncompleteReason)
	}
	if s.Remote && s.Machine != "" {
		tip += "\n远端 · " + s.Machine
	}
	if cs, ok := a.costs[s.Key]; ok && costShort(cs) != "" {
		tip += "\n" + costShort(cs)
	}
	return tip
}

// sessionMenu is the row's context menu, the same in every list.
func (a *App) sessionMenu(m *ui.Menu, s *model.Session) {
	{
		if m.Item("重命名…").Chosen() {
			a.beginSessionRename(s)
		}
		if sessionID := sessionCopyID(*s); sessionID != "" && m.Item("复制会话 ID").Chosen() {
			copyText(sessionID)
		}
		if s.Followed {
			if m.Item("取消关注").Chosen() {
				a.setFollowed(s.Key, false)
			}
		} else if m.Item("关注").Chosen() {
			a.setFollowed(s.Key, true)
		}
		if s.Pinned {
			if m.Item("取消置顶").Chosen() {
				a.setPinned(s.Key, false)
			}
		} else if m.Item("置顶").Chosen() {
			a.setPinned(s.Key, true)
		}
		if !s.Remote && len(a.workspaces) > 0 {
			m.Separator()
			for _, w := range a.workspaces {
				if w.ID != "" && w.ID == s.WorkspaceID {
					continue
				}
				if m.Item("移入工作空间 · " + w.Name).Chosen() {
					a.setSessionWorkspaceOverride(s.Key, w.ID)
				}
			}
			if s.Workspace != "" || s.WorkspaceID != "" {
				if m.Item("移出工作空间").Chosen() {
					a.setSessionWorkspaceOverride(s.Key, "none")
				}
			}
			if s.WorkspaceOverride != "" {
				if m.Item("恢复自动归属").Chosen() {
					a.setSessionWorkspaceOverride(s.Key, "")
				}
			}
		}
		if !completionOnly(*s) {
			if s.Archived {
				if m.Item("取消归档").Chosen() {
					a.setArchived(s.Key, false)
				}
			} else if m.Item("归档").Chosen() {
				a.setArchived(s.Key, true)
			}
		}
	}
}

func (a *App) filteredSessions() []model.Session {
	q := strings.ToLower(strings.TrimSpace(a.query))
	byActivity := a.mode == int(tree.ByActivity) && a.statusFilter != sidebarArchived
	cutoff := a.windowCutoff()
	out := make([]model.Session, 0, len(a.sessions))
	eligible := make([]model.Session, 0, len(a.sessions))
	for _, s := range a.sessions {
		// The machine picker scopes every tab, the trees included.
		if !a.sidebarScopeMatch(s) || !a.homeMachineMatch(s) {
			continue
		}
		switch tree.Mode(a.mode) {
		case tree.ByLocal:
			if s.Remote {
				continue
			}
		case tree.ByRemote:
			if !s.Remote {
				continue
			}
		}
		// Keep an eligible parent as context for a matching child agent.
		eligible = append(eligible, s)
		if !a.statusFilter.matches(s) {
			continue
		}
		// Keep followed sessions past the activity window. Archived sessions
		// are browsable regardless of when they were last active.
		if byActivity && s.Updated.Before(cutoff) && !s.Followed {
			continue
		}
		if q != "" && !matches(s, q) {
			continue
		}
		out = append(out, s)
	}
	out = tree.WithAncestors(out, eligible)
	present.SortSessions(out)
	return out
}

// sidebarTree returns the rows the sidebar shows and their tree, rebuilding
// them only when one of their inputs changed.
func (a *App) sidebarTree() ([]model.Session, []*tree.Node) {
	c := &a.treeCache
	if c.valid && time.Since(c.at) < sidebarCacheFor &&
		c.query == a.query && c.window == a.windowChoice && slices.Equal(c.engines, a.engineChoices) &&
		c.machine == a.homeMachine && c.mode == a.mode && c.status == a.statusFilter &&
		c.sessions == a.sessionsRev && c.workspaces == a.workspacesRev {
		return c.visible, c.roots
	}
	c.valid, c.at = true, time.Now()
	c.query, c.window = a.query, a.windowChoice
	c.engines = append(c.engines[:0], a.engineChoices...)
	c.machine, c.mode, c.status = a.homeMachine, a.mode, a.statusFilter
	c.sessions, c.workspaces = a.sessionsRev, a.workspacesRev
	c.visible = a.filteredSessions()
	c.roots = tree.BuildWithWorkspaces(c.visible, tree.Mode(a.mode), a.treeWorkspaces())
	return c.visible, c.roots
}

func matches(s model.Session, q string) bool {
	fields := []string{s.Title, s.CWD, s.Workspace, s.Engine, s.Machine, s.Model, s.Status, s.Key, s.AgentPath, s.ProjectID, s.ProjectName, s.ProjectPath}
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
}
