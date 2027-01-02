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
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

// A successful operation clears only its own previous error.
func (a *App) sidebarResult(action string, err error) {
	if err != nil {
		a.uiErrAction, a.uiErr = action, action+"失败："+err.Error()
	} else if a.uiErrAction == action {
		a.uiErrAction, a.uiErr = "", ""
	}
}

func (a *App) sidebar(c *ui.Context) {
	t := c.Theme()
	colors := a.colors(c)
	home := a.mode == modeHome
	visible, roots := a.sidebarTree()
	total, archived := a.treeCache.total, a.treeCache.archived
	sourceTip, notice := sidebarSource(a.status)

	ui.Column(c).Fill().Background(colors.sidebar).BorderEndWidth(1).BorderColor(t.Border).
		Children(func() {
			a.sidebarTitleBar(c, true, func() {
				a.sidebarCollapsed = true
				a.paperSidebarOpen = false
			})
			// The sidebar leads with the two things a conversation list is
			// for, as quiet rows rather than filled controls: start one, or
			// find one. The search field appears in place of its row, so the
			// list keeps the sidebar's width for rows.
			ui.Column(c).Padding(8, 10, 6, 10).Gap(1).Children(func() {
				a.sidebarNewConversation(c)
				if a.searching || strings.TrimSpace(a.query) != "" {
					a.sidebarSearch(c)
				} else {
					a.sidebarRow(c, searchMark, "搜索", a.startSessionSwitch).Tooltip("搜索会话和消息")
				}
				a.sidebarModeRow(c, recapMark, "时间轴", a.recap != nil, a.openRecap, nil)
				a.sidebarModeRow(c, assistantMark, "助理", a.assistant != nil, func() { a.openAssistant("list") }, nil)
				ui.Column(c).FillWidth().Gap(1).Padding(2, 0).Children(func() {
					a.sidebarModeRow(c, activityMark, "会话", a.assistant == nil && a.recap == nil && a.board == nil && a.mode == modeHome, func() {
						if home && a.board == nil {
							a.homeList.ScrollTo(0, ui.Start)
							a.invalidate()
						}
						a.switchSidebarMode(modeHome)
					}, nil)
					a.sidebarModeRow(c, workspaceMark, "工作空间", a.assistant == nil && a.recap == nil && a.board == nil && a.mode == int(tree.ByWorkspace), func() {
						a.switchSidebarMode(int(tree.ByWorkspace))
					}, func() { a.pickWorkspaceDir() })
					a.sidebarModeRow(c, boardMark, "看板", a.board != nil, a.showAgentBoard, nil)
				})

				ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Padding(5, 2, 1, 2).Children(func() {
					a.machinePicker(c)
					a.filterButton(c)
				})
				if !a.onlyArchived() {
					a.statusShortcuts(c, a.treeCache.counts)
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
			if a.sidebarHint != "" {
				ui.Text(c, a.sidebarHint).FontSize(11).TextColor(t.TextMuted).Padding(2, 12).MaxLines(2).
					Tooltip(a.sidebarHint)
			}

			// The rows sit on the sidebar itself, as they do in the client
			// this window answers to: the list is not a second sheet, and a
			// selected row is the only thing raised above the chrome.
			ui.Divider(c)
			gutter := float32(9)
			if home {
				// Put the gutter inside the list so its scrollbar cannot
				// intercept clicks at the right edge of a session row.
				gutter = 0
			}
			ui.Column(c).Grow(1).FillWidth().Padding(4, gutter).Children(func() {
				if total == 0 && len(roots) == 0 && (a.loadingList || a.listErr != "") {
					return
				}
				if home {
					a.homeView(c, a.treeCache.timeline)
					return
				}
				ui.Scroll(c).TrackScroll(a.sidebarScroll()).Grow(1).FillWidth().Padding(0, 2).
					Children(func() {
						if len(roots) == 0 {
							message := "没有匹配的 session"
							switch {
							case total == 0 && a.listErr == "":
								message = "还没有会话"
							case len(visible) == 0 && a.mode == int(tree.ByLocal):
								message = "本机没有匹配的 session"
							}
							a.emptySessionList(c, message)
							return
						}
						a.treeView(c, roots)
					})
			})
			if home && !a.onlyArchived() {
				a.unreadPanel(c)
			}

			ui.Divider(c)
			ui.Row(c).Padding(10, 16, 10, 16).Gap(8).AlignItems(ui.Center).Children(func() {
				// The footer's controls are icons: the bar is narrow enough
				// that words break across lines, and the counts beside them
				// carry the only text worth reading.
				ui.Text(c, fmt.Sprintf("%d / %d", len(visible), total)).
					FontSize(10.5).TextColor(t.TextMuted).SingleLine().
					Tooltip(strings.TrimSpace(fmt.Sprintf("共 %d 个会话，显示 %d 个\n%s", total, len(visible), sourceTip)))
				if archived > 0 || a.onlyArchived() {
					tip := fmt.Sprintf("已归档 %d · 仅看已归档", archived)
					fg := t.TextMuted
					if a.onlyArchived() {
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
						if a.onlyArchived() {
							a.statusChoices = nil
						} else {
							a.statusChoices = []string{sidebarArchived}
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
			if notice != "" {
				color := t.Warning
				if strings.HasSuffix(a.status, " · 网关同步中") {
					color = t.TextMuted
				}
				ui.Text(c, notice).FontSize(11).TextColor(color).SingleLine().Padding(0, 12, 7, 12).Tooltip(a.status)
			}
		})
}

// Keep the daemon wire format compatible. Sources belong with the count,
// while an incomplete remote list needs a visible explanation.
func sidebarSource(status string) (tip, notice string) {
	rest, ok := strings.CutPrefix(status, "本机 · ")
	if !ok {
		return "", status
	}
	machine, state, _ := strings.Cut(rest, " · ")
	local := "本机 " + machine
	switch state {
	case "":
		return local, ""
	case "网关":
		return local + " 和通过网关同步的远程会话", ""
	case "网关同步中":
		return local, "正在同步远程会话…"
	case "未连接网关":
		return local, "未连接网关，仅显示本机会话"
	case "网关读取失败":
		return local, "远程会话同步失败"
	default:
		return local, state
	}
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

// sidebarRowHeight is the shared height of the sidebar's leading rows and of
// the search field that stands in for one, so swapping between them moves
// nothing below.
const sidebarRowHeight float32 = 28

// sidebarRow is a navigation row: an icon, a label and nothing raised until
// the pointer is on it. The reference client uses this row for every place in
// its sidebar, and its calm is what makes a long list readable.
func (a *App) sidebarRow(c *ui.Context, icon *ui.SVG, label string, run func()) ui.Element {
	t := c.Theme()
	row := ui.ButtonBase(c).Role(ui.RoleButton).Label(label).Justify(ui.Start).FillWidth().Height(sidebarRowHeight).Gap(9).AlignItems(ui.Center).
		Padding(6, 8).Radius(8)
	if icon == plusMark {
		row.KeyShortcuts(ui.Cmd, ui.KeyN).Tooltip("新建对话")
	}
	if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Icon(c, icon).Size(15, 15).TextColor(t.TextMuted)
		ui.Text(c, label).FontSize(13).TextColor(t.Text)
		if icon == searchMark {
			shortcut := "⌘K"
			if ui.Cmd != ui.Super {
				shortcut = "Ctrl K"
			}
			ui.Spacer(c)
			ui.Text(c, shortcut).FontSize(11).TextColor(t.TextMuted).IgnoreInput(true)
		}
	})
	if row.Clicked() {
		run()
	}
	return row
}

// sidebarSearch is the sidebar's conversation search, shown in place of its
// navigation row. Every state — collapsed, focused, holding text with its
// clear button, or with 取消 beside it — keeps the same 28 DIP row height so
// the list below never shifts. The field itself is 26 DIPs high and takes a
// compact copy of the active theme for its subtree only: the framework's
// compact widget spacing keeps the magnifier and clear button proportioned
// and unclipped without changing the window's theme or the chat input.
func (a *App) sidebarSearch(c *ui.Context) {
	t := c.Theme()
	compact := *t
	compact.Spacing = 3
	compact.FontSize = 12.5
	compact.Radius = 6
	ui.Row(c).FillWidth().Height(sidebarRowHeight).Gap(4).AlignItems(ui.Center).Children(func() {
		ui.Themed(c, &compact).Background(ui.Transparent).Grow(1).Shrink(1).MinWidth(0).Height(26).
			Children(func() {
				// The field's border sits at the row's left edge and its 7 DIP
				// padding puts the magnifier on the same left line as the
				// sidebar's 15 DIP icons (10 column inset + 1 border + 7).
				field := ui.SearchField(c, &a.query).Placeholder("搜索会话").
					FillWidth().Height(26).Padding(2, 7).Radius(6)
				if a.searching {
					field.AutoFocus()
				}
			})
		var closeText ui.Element
		close := ui.Row(c).Height(26).Padding(0, 6).Radius(6).AlignItems(ui.Center).Children(func() {
			closeText = ui.Text(c, "取消").FontSize(12).TextColor(t.TextMuted).SingleLine()
		})
		if close.Hovered() {
			close.Background(t.SurfaceHover)
			closeText.TextColor(t.Text)
		}
		if close.Clicked() {
			a.searching, a.query = false, ""
		}
	})
}

func (a *App) sidebarModeRow(c *ui.Context, icon *ui.SVG, label string, selected bool, run, create func()) {
	t := c.Theme()
	row := ui.ButtonBase(c).Role(ui.RoleButton).Label(label).Justify(ui.Start).FillWidth().Height(26).Gap(9).AlignItems(ui.Center).Padding(5, 8).Radius(8).AccessSelected(selected)
	// A leaf button hides nested actions from the accessibility tree.
	if create != nil {
		row.Role(ui.RoleGroup)
	}
	switch {
	case selected:
		row.Background(tint(t.Text, 0.05))
	case row.Hovered():
		row.Background(tint(t.Text, 0.03))
	}
	fg, weight := t.TextMuted, 500
	if selected {
		fg, weight = t.Text, 600
	}
	created := false
	row.Children(func() {
		ui.Icon(c, icon).Size(15, 15).TextColor(fg)
		ui.Text(c, label).FontSize(13).FontWeight(weight).TextColor(fg).SingleLine().Grow(1).
			Shrink(1).MinWidth(0)
		if create != nil && (row.Hovered() || row.Focused()) {
			add := ui.Row(c).Size(20, 20).Shrink(0).Radius(5).Justify(ui.Center).
				AlignItems(ui.Center).Role(ui.RoleButton).Label("新建工作空间").
				Tooltip("新建工作空间").OnClick(create)
			if add.Hovered() {
				add.Background(t.SurfaceHover)
			}
			add.Children(func() {
				ui.Icon(c, plusMark).Size(13, 13).TextColor(t.TextMuted)
			})
			created = add.Clicked()
		}
	})
	if row.Clicked() && !created {
		run()
	}
}

// switchSidebarMode changes the list without disturbing the conversation on
// the right, the draft, the filters, or the other list's scroll position.
func (a *App) switchSidebarMode(mode int) {
	a.closeBoard()
	changed := a.mode != mode
	exitedPage := a.assistant != nil || a.recap != nil
	a.mode = mode
	a.assistant = nil
	a.recap = nil
	if changed {
		a.locateKey, a.locateReveal, a.sidebarHint = "", "", ""
	}
	if changed || exitedPage {
		a.invalidate()
	}
}

// expandSidebar restores the sidebar with the frame's own visibility rules:
// a narrow window's file pane yields to it and a narrow paper window keeps it
// open, while a normal-width file pane, the open conversation and its draft
// stay where they are. The frame's expand button and locating from the top
// bar share this.
func (a *App) expandSidebar() {
	a.tabs.foldedSidebar = false
	width := a.layoutWidth
	if width <= 0 && a.win != nil {
		w, _ := a.win.Size()
		width = float32(w)
	}
	narrowFiles := a.hasSidePane() && width > 0 && width-a.sidebarWidth < 680
	narrowPaper := a.theme == paperPalette && width > 0 && width < 880
	a.sidebarCollapsed = false
	if a.btwVisible() && width-a.sidebarWidth < minSessionPair {
		a.btw.collapsed = true
	}
	a.paperSidebarOpen = narrowPaper
	if narrowFiles {
		a.closeTurnResult()
		a.filePane = nil
	}
	if a.isReadingPaper() {
		a.readingSession = ""
	}
}

// sidebarScroll is the scroll state of the arrangement on screen, kept per
// mode so switching back returns to the same place.
func (a *App) sidebarScroll() *ui.ScrollState {
	if a.treeScrolls == nil {
		a.treeScrolls = map[int]*ui.ScrollState{}
	}
	scroll := a.treeScrolls[a.mode]
	if scroll == nil {
		scroll = &ui.ScrollState{}
		a.treeScrolls[a.mode] = scroll
	}
	return scroll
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

func sidebarControl(c *ui.Context, icon *ui.SVG, label, tip string, selected bool, count int) ui.Element {
	t := c.Theme()
	btn := ui.Row(c).Gap(4).Height(30).Padding(0, 8).AlignItems(ui.Center).Radius(7).
		Label(label).Tooltip(tip).Background(tint(t.Text, 0.045))
	fg := t.TextMuted
	if btn.Hovered() || selected {
		btn.Background(t.SurfaceHover)
		fg = t.Text
	}
	btn.Children(func() {
		ui.Icon(c, icon).Size(15, 15).TextColor(fg)
		ui.Text(c, label).FontSize(12).TextColor(fg).SingleLine().Shrink(1).MinWidth(0)
		if count > 0 {
			ui.Text(c, strconv.Itoa(count)).FontSize(10.5).TextColor(fg)
		}
		ui.Spacer(c)
		ui.Icon(c, chevronDownMark).Size(8, 8).TextColor(fg)
	})
	return btn
}

type sidebarFilterGroup struct {
	label   string
	multi   bool
	options []pickOption
	pick    func(string)
}

func multiSidebarFilter(label, all string, options []string, selection *[]string) sidebarFilterGroup {
	rows := []pickOption{{label: all, checked: len(*selection) == 0}}
	for _, option := range options {
		rows = append(rows, pickOption{label: option, value: option, checked: slices.Contains(*selection, option)})
	}
	// A workspace or Agent can disappear from the live inventory while selected.
	for _, value := range *selection {
		if !slices.Contains(options, value) {
			rows = append(rows, pickOption{label: value, value: value, checked: true})
		}
	}
	return sidebarFilterGroup{label: label, multi: true, options: rows, pick: func(value string) {
		switch pos := slices.Index(*selection, value); {
		case value == "":
			*selection = nil
		case pos >= 0:
			*selection = slices.Delete(*selection, pos, pos+1)
		default:
			*selection = append(*selection, value)
		}
	}}
}

func (a *App) filterButton(c *ui.Context) {
	count := len(a.workspaceChoices) + len(a.engineChoices) + len(a.statusChoices)
	if a.windowChoice != "" {
		count++
	}
	btn := sidebarControl(c, filterMark, "筛选", "筛选会话", count > 0 || a.pickOpen == "filter", count).Width(100)
	if btn.Clicked() {
		if a.pickOpen == "filter" {
			a.pickOpen = ""
		} else {
			a.pickOpen, a.filterSection = "filter", "工作空间"
			a.pickQuery, a.pickIndex, a.pickReveal = "", 0, -1
		}
	}
	if a.pickOpen != "filter" {
		return
	}

	windows := []pickOption{{label: "不限时间", checked: a.windowChoice == ""}}
	for _, label := range a.windowOptions()[1:] {
		windows = append(windows, pickOption{label: label, value: label, checked: a.windowChoice == label})
	}
	agents := multiSidebarFilter("Agent", "全部 Agent", a.engineOptions(), &a.engineChoices)
	for i := range agents.options {
		agents.options[i].label = engineDisplayID(agents.options[i].label)
	}
	groups := []sidebarFilterGroup{
		multiSidebarFilter("工作空间", "全部工作空间", a.homeWorkspaceNames(), &a.workspaceChoices),
		agents,
		multiSidebarFilter("状态", "全部状态", []string{"仅活跃", "运行中", "待处理", "待审批", "待回答", "已结束", "已完成", "失败", sidebarArchived}, &a.statusChoices),
		{label: "最近更新时间", options: windows, pick: func(value string) { a.windowChoice = value }},
	}
	t := c.Theme()
	width, _ := c.Size()
	open := true
	ui.PopoverBase(c, btn, &open, func(panel ui.Element) {
		panel.Width(min(420, width-16)).Padding(6).Gap(5).Radius(10).
			Background(t.Surface).Border(1, t.Border).Shadow(0, 6, 18, 0, ui.RGBA(0, 0, 0, 0.12))
		panel.Children(func() {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Stretch).Children(func() {
				active := 0
				ui.Column(c).Width(130).Gap(2).Children(func() {
					for i, group := range groups {
						row := ui.Row(c).FillWidth().Gap(5).Padding(7, 8).Radius(6).AlignItems(ui.Center).Label(group.label)
						if (row.Clicked() || row.Hovered()) && a.filterSection != group.label {
							a.filterSection = group.label
							a.pickQuery, a.pickIndex, a.pickReveal = "", 0, -1
							a.invalidate()
						}
						highlight := a.filterSection == group.label
						fg := t.TextMuted
						if highlight {
							active = i
							fg = t.Text
							row.Background(t.SurfaceHover)
						}
						row.Children(func() {
							ui.Text(c, group.label).FontSize(11.5).SingleLine().Grow(1).TextColor(fg)
							ui.Icon(c, chevronRightMark).Size(7, 7).TextColor(fg)
						})
					}
					if ui.Button(c, "筛选当前列表").FontSize(11.5).FillWidth().Clicked() {
						a.searching = true
						open = false
					}
					ui.Box(c).FillWidth().Height(1).Margin(3, 4).Background(t.Border)
					reset := ui.Row(c).FillWidth().Padding(5, 8).Radius(6).
						Role(ui.RoleButton).Label("重置").Disabled(count == 0)
					fg := t.TextMuted
					if count > 0 && reset.Hovered() {
						reset.Background(t.SurfaceHover)
						fg = t.Text
					}
					reset.Children(func() {
						ui.Text(c, "重置").FontSize(11.5).TextColor(fg)
					})
					if reset.Clicked() {
						a.workspaceChoices, a.engineChoices, a.statusChoices = nil, nil, nil
						a.windowChoice, a.pickQuery = "", ""
						a.homeOlder = false
						a.invalidate()
					}
				})
				ui.Box(c).Width(1).Background(t.Border)

				group := groups[active]
				c.Key(group.label)
				ui.Column(c).Grow(1).MinWidth(0).Children(func() {
					spec := pickSpec{
						multi:       group.multi,
						search:      group.label == "工作空间" || len(group.options) > 9,
						placeholder: "搜索" + group.label,
						sections:    []pickSection{{options: group.options}},
					}
					a.pickChoiceList(c, spec, pickSections(spec, a.pickQuery), func(value string) {
						group.pick(value)
						a.homeOlder = false
						a.invalidate()
					})
				})
			})
		})
	})
	if !open && a.pickOpen == "filter" {
		a.pickOpen = ""
	}
}

const sidebarArchived = "已归档"

func (a *App) onlyArchived() bool {
	return len(a.statusChoices) == 1 && a.statusChoices[0] == sidebarArchived
}

func sidebarStatusMatches(status string, s model.Session, now time.Time) bool {
	if s.Archived {
		return status == sidebarArchived
	}
	running := runningStatus(s.Status) && waitLabel(s) == "" || s.Status == "" && s.Active
	switch status {
	case "仅活跃":
		return s.Active
	case "运行中":
		return running
	case "待处理":
		return !running && wantsAttention(s, now)
	case "待审批", "待回答":
		return statusLabel(s.Status, s.IncompleteReason) == status
	case "已结束":
		return !s.Active && quietStatus(s.Status, s.IncompleteReason, s.Updated, now)
	case "已完成", "失败":
		return statusLabel(s.Status, s.IncompleteReason) == status
	}
	return false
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
	go func() {
		prefs, ok := a.src.(bubblePrefs)
		if !ok {
			return
		}
		err := prefs.SetBubbleStyle(name)
		a.onMain(func() {
			a.sidebarResult("保存气泡样式", err)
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
	go func() {
		prefs, ok := a.src.(headerPrefs)
		if !ok {
			return
		}
		err := prefs.SetHeaderAutoHide(hide)
		a.onMain(func() {
			a.sidebarResult("保存工具栏设置", err)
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
	go func() {
		err := a.src.SetTheme(context.Background(), name)
		a.onMain(func() {
			a.sidebarResult("保存外观", err)
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// A workspace's first level gets half a step. Nested sessions and tasks
// keep a full step between levels, including their disclosure controls.
func sessionRowInset(depth int) float32 {
	return 8 + 6*float32(min(depth, 1)) + 12*float32(max(0, depth-1))
}

// treeView builds the sidebar's rows with TreeBase, so the keyboard can move
// among them and open branches. A branch the user has not touched follows
// DefaultOpen, which keeps only the newest few conversations' folders open.
// Writing that default back would freeze it, so a folder stays closed even
// after a newer conversation lands in it.
func (a *App) treeView(c *ui.Context, roots []*tree.Node) {
	roots, groups := a.finalTreeRoots(roots)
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
					x := r.X + sessionRowInset(n.Depth) + 7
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
		Padding(4, 8).PaddingStart(sessionRowInset(n.Depth + 1)).Radius(7)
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
			tip = n.Name
			if n.MachineRoot {
				tip = "机器 · " + n.Name
			}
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
		if n.Workspace && a.mode == int(tree.ByWorkspace) {
			btn := ui.ButtonBase(c).Size(22, 22).Radius(5).Center().Label("工作空间看板 · " + n.Name).Tooltip("按状态查看此工作空间的会话")
			if btn.Hovered() {
				btn.Background(t.SurfaceHover)
			}
			btn.Children(func() { ui.Icon(c, boardMark).Size(15, 15).TextColor(t.TextMuted) })
			if btn.Clicked() {
				a.showWorkspaceBoard(n)
			}
		}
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
	if n.Workspace && a.mode == int(tree.ByWorkspace) {
		if m.Item("打开看板").Chosen() {
			a.showWorkspaceBoard(n)
		}
		m.Separator()
	}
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
		Padding(7, 8).PaddingStart(sessionRowInset(n.Depth)).Radius(8)
	selected := a.sessionRowSelected(s)
	a.styleSessionRow(row, t, selected)
	btw := 0
	for _, child := range n.Children {
		if child.Session != nil && child.Session.BTW {
			btw++
		}
	}
	family := childSummary(len(n.Children), btw)
	locate := a.locateKey == s.Key
	if locate && !selected {
		row.Background(tint(t.Accent, 0.07)).Border(1, tint(t.Accent, 0.3))
	}
	reveal := a.locateReveal == s.Key
	if reveal {
		row.ScrollIntoView(ui.ScrollIntoViewOptions{Block: ui.ScrollCenter})
		a.locateReveal = ""
	}
	row.Children(func() {
		a.sessionRowBody(c, s, selected, family, handoffMember, open)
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
	return a.board == nil && a.assistant == nil && a.recap == nil && a.selected == s.Key && a.newChat == nil && a.reviews.overview.NativeID == ""
}

func (a *App) styleSessionRow(row ui.Element, t *ui.Theme, selected bool) {
	row.AccessSelected(selected)
	switch {
	case selected:
		row.Background(tint(colorsFor(a.theme, t.Dark).action, .105))
	case row.Hovered():
		row.Background(tint(t.Text, 0.045))
	}
}

// The tree keeps the engine icon aligned for rows with and without children.
// A group opens from its count badge. Cost and the long status stay
// in the tooltip, where they are available without competing with the title.
// subs summarizes direct children, including folded side questions.
func (a *App) sessionRowBody(c *ui.Context, s *model.Session, selected bool, subs string, handoffMember bool, open *bool) {
	t := c.Theme()
	if selected {
		ui.Box(c).Absolute().Left(1).Top(6).Bottom(6).Width(3).Radius(2).Background(a.colors(c).action).IgnoreInput(true)
	}
	engineAvatar(c, s.Engine, 14)
	title := ui.Text(c, tree.AgentLabel(*s)).FontSize(13).SingleLine().Grow(1).Tooltip(a.sessionTip(s))
	if subs != "" {
		arrow := chevronRightMark
		if *open {
			arrow = chevronDownMark
		}
		toggle := ui.ButtonBase(c).Height(20).Padding(0, 4).Gap(3).AlignItems(ui.Center).Radius(5).
			Label("展开或收起 · " + subs).Tooltip(subs + " · 点击展开或折叠").Background(tint(t.TextMuted, .08))
		toggle.Children(func() {
			ui.Icon(c, arrow).Size(9, 9).TextColor(t.TextMuted)
			ui.Text(c, subs).FontSize(10).TextColor(t.TextMuted).SingleLine()
		})
		if toggle.Clicked() {
			*open = !*open
		}
	}
	if selected {
		title.FontWeight(600)
	}
	if s.Pinned {
		ui.Icon(c, pinMark).Size(10, 10).TextColor(t.TextMuted)
	}
	a.sessionStateMark(c, s)
	when := t.TextMuted
	if showUnread(s) {
		when = t.Text
		title.FontWeight(600)
	}
	at := s.Updated
	if handoffMember {
		at = reviewSessionTime(*s)
	}
	ui.Text(c, relative(at)).FontSize(10.5).TextColor(when).SingleLine()
}

// sessionStateMark draws the row's live state beside its title: a spinner
// while work is in flight, an unread dot, or the words that name a turn that
// stopped short. Both the one-line tree row and the active list use it.
func (a *App) sessionStateMark(c *ui.Context, s *model.Session) {
	t := c.Theme()
	display := displaySession(*s, a.detail)
	s = &display
	if s.IsWorktree {
		ui.Icon(c, branchMark).Size(12, 12).TextColor(t.TextMuted).Label("独立工作树").Tooltip("独立工作树")
	}
	completed := s.Status == "completed" || s.Status == "done"
	switch {
	case runningStatus(s.Status) && waitLabel(*s) == "" || s.Status == "" && s.Active:
		ui.Spinner(c).Size(10, 10).TextColor(a.colors(c).action).
			Tooltip(statusLabel(s.Status, s.IncompleteReason))
	case showUnread(s) && (completed || s.Status == ""):
		// A finished answer stays green even as an unread mark; the accent
		// is nearly black in this palette and reads as a hole, not a state.
		dot := t.Accent
		if completed {
			dot = t.Success
		}
		ui.Row(c).Width(6).Height(6).Radius(3).Background(dot).Tooltip("未读")
	case s.Status != "" && !quietStatus(s.Status, s.IncompleteReason, s.Updated, time.Now()):
		// A turn that stopped short says so in words, not only in a colored
		// dot: 「待回答」「失败」read at a glance, where amber and red dots had
		// to be told apart by hue alone.
		color := statusColor(t, s.Status)
		ui.Row(c).Gap(4).AlignItems(ui.Center).
			Tooltip(statusLabel(s.Status, s.IncompleteReason)).Children(func() {
			ui.Row(c).Width(6).Height(6).Radius(3).Background(color)
			ui.Text(c, statusLabel(s.Status, s.IncompleteReason)).
				FontSize(10).FontWeight(600).TextColor(color).SingleLine()
		})
	}
}

// sessionTip is the hover text of a session row: the full title, then the
// facts the one line has no room for.
func (a *App) sessionTip(s *model.Session) string {
	tip := s.Title
	if s.IsWorktree && tip == s.CWD {
		tip = "未命名会话"
	}
	if childAgent(s) {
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
		if a.tabsAvailable() && s.Key != a.selected && !s.Archived && !completionOnly(*s) {
			if m.Item("在新标签页打开").Chosen() {
				a.openTab(s.Key, switchNewTab)
			}
			if m.Item("在右侧分屏打开").Chosen() {
				a.openTab(s.Key, switchBeside)
			}
			m.Separator()
		}
		same := m.Item("在同目录新建对话").Tooltip(s.CWD)
		same.Disabled(!canOpenSameDirChat(*s))
		if same.Chosen() {
			a.openSameDirChat(*s)
		}
		if m.Item("在工作空间中定位").Chosen() {
			a.locateSessionWorkspace(*s)
		}
		if s.CWD != "" {
			if m.Item("复制工作目录").Chosen() {
				copyText(s.CWD)
			}
		}
		m.Separator()
		if m.Item("重命名…").Chosen() {
			a.beginSessionRename(s)
		}
		if sessionID := sessionCopyID(*s); sessionID != "" && m.Item("复制会话 ID").Chosen() {
			copyText(sessionID)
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
			eligible := func(w source.Workspace) bool { return w.ID != "" && w.ID != s.WorkspaceID }
			if slices.ContainsFunc(a.workspaces, eligible) {
				m.Submenu("移入工作空间", func(sub *ui.Menu) {
					for _, w := range a.workspaces {
						if !eligible(w) {
							continue
						}
						if sub.Item(w.Name).Chosen() {
							a.setSessionWorkspaceOverride(s.Key, w.ID)
						}
					}
				})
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
			} else {
				label := "归档"
				if s.Engine == "agy" {
					label = "在 oneAgent 中归档"
				}
				if m.Item(label).Chosen() {
					a.setArchived(s.Key, true)
				}
			}
		}
	}
}

var quickStatuses = [...]string{"运行中", "待回答", "失败"}

type sidebarCounts [len(quickStatuses)]int

// The shortcuts replace only the status filter. Counts describe the next
// selection, before status filtering or adding ancestors for tree context.
func (a *App) statusShortcuts(c *ui.Context, counts sidebarCounts) {
	t := c.Theme()
	ink := a.colors(c).action
	ui.Row(c).FillWidth().Gap(4).Padding(4, 0, 0, 0).Children(func() {
		for i, status := range quickStatuses {
			selected := len(a.statusChoices) == 1 && a.statusChoices[0] == status
			n := counts[i]
			label := fmt.Sprintf("%s %d", status, n)
			btn := ui.ButtonBase(c).Grow(1).Height(26).Radius(7).Gap(5).AlignItems(ui.Center).Justify(ui.Center).
				Label("筛选" + label).Selected(selected)
			fg := t.TextMuted
			if selected {
				fg = ink
				btn.Background(tint(ink, .13)).Tooltip("清除状态筛选")
			} else {
				btn.Tooltip("只看" + status + "的会话")
				if btn.Hovered() {
					btn.Background(t.Surface)
				}
			}
			btn.Children(func() {
				if n > 0 {
					ui.Box(c).Size(6, 6).Radius(3).Background([]ui.Color{ink, t.Warning, t.Danger}[i])
				}
				ui.Text(c, status).FontSize(11.5).TextColor(fg).SingleLine()
				if n > 0 {
					fg = []ui.Color{ink, t.Warning, t.Danger}[i]
				}
				ui.Text(c, strconv.Itoa(n)).FontSize(12).FontWeight(650).TextColor(fg).SingleLine()
			})
			if btn.Clicked() {
				a.statusChoices = nil
				if !selected {
					a.statusChoices = []string{status}
				}
				a.homeOlder = false
				a.sidebarScroll().Y = 0
				if a.mode == modeHome {
					a.homeList.ScrollTo(0, ui.Start)
				}
				a.invalidate()
			}
		}
	})
}

func (a *App) hiddenInSidebar(s *model.Session) bool {
	return a.display.Workspace.HideSubagents && childAgent(s)
}

func (a *App) sidebarTotals() (total, archived int) {
	for i := range a.sessions {
		s := &a.sessions[i]
		if a.hiddenInSidebar(s) {
			continue
		}
		total++
		if s.Archived {
			archived++
		}
	}
	return total, archived
}

func (a *App) filterSidebar(grouped bool) ([]model.Session, sidebarCounts) {
	return a.filterSessionRows(sessionRowFilter{
		grouped: grouped, sidebarWorkspace: true, cutoff: windowCutoff(a.windowChoice, time.Now()),
		hideSubagents: a.display.Workspace.HideSubagents,
		keepPinned:    a.mode == modeHome || a.mode == int(tree.ByActivity),
	})
}

type sessionRowFilter struct {
	grouped, sidebarWorkspace, keepPinned bool
	hideSubagents                         bool
	cutoff                                time.Time
}

func (a *App) filterSessionRows(filter sessionRowFilter) ([]model.Session, sidebarCounts) {
	grouped, sidebarWorkspace, cutoff := filter.grouped, filter.sidebarWorkspace, filter.cutoff
	var counts sidebarCounts
	q := strings.ToLower(strings.TrimSpace(a.query))
	now := time.Now()
	rows := a.sessions
	if sidebarWorkspace && len(a.workspaceChoices) > 0 {
		rows = tree.ResolveWorkspaces(rows, a.treeWorkspaces())
	}
	out := make([]model.Session, 0, len(rows))
	var eligible []model.Session
	if grouped {
		eligible = make([]model.Session, 0, len(rows))
	}
	includeArchived := slices.Contains(a.statusChoices, sidebarArchived)
	onlyArchived := a.onlyArchived()
	for _, s := range rows {
		s = displaySession(s, a.detail)
		if filter.hideSubagents && childAgent(&s) {
			continue
		}
		if s.Archived && !includeArchived || !s.Archived && onlyArchived {
			continue
		}
		// The machine picker scopes every tab, the trees included.
		if !a.homeMachineMatch(s) || sidebarWorkspace && !a.homeWorkspaceMatch(s) {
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
		if len(a.engineChoices) > 0 && !slices.Contains(a.engineChoices, strings.ToLower(s.Engine)) {
			continue
		}
		if grouped {
			eligible = append(eligible, s)
		}
		if !s.Archived && !cutoff.IsZero() && s.Updated.Before(cutoff) && !(filter.keepPinned && s.Pinned) {
			continue
		}
		if q != "" && !matches(s, q) {
			continue
		}
		for i, status := range quickStatuses {
			if sidebarStatusMatches(status, s, now) {
				counts[i]++
			}
		}
		if len(a.statusChoices) > 0 && !slices.ContainsFunc(a.statusChoices, func(status string) bool {
			return sidebarStatusMatches(status, s, now)
		}) {
			continue
		}
		out = append(out, s)
	}
	if grouped {
		out = tree.WithAncestors(out, eligible)
		present.SortSessions(out)
	} else {
		slices.SortStableFunc(out, model.CompareSessionActivity)
	}
	return out, counts
}

// sidebarTree returns the rows the sidebar shows and their tree, rebuilding
// them only when one of their inputs changed.
func (a *App) sidebarTree() ([]model.Session, []*tree.Node) {
	c := &a.treeCache
	if c.valid && time.Since(c.at) < sidebarCacheFor &&
		c.query == a.query && c.window == a.windowChoice && c.machine == a.homeMachine &&
		slices.Equal(c.engines, a.engineChoices) && slices.Equal(c.workspace, a.workspaceChoices) &&
		slices.Equal(c.statuses, a.statusChoices) &&
		c.mode == a.mode &&
		c.sessions == a.sessionsRev && c.workspaces == a.workspacesRev {
		return c.visible, c.roots
	}
	c.valid, c.at = true, time.Now()
	c.query, c.window, c.machine = a.query, a.windowChoice, a.homeMachine
	c.engines, c.workspace, c.statuses = slices.Clone(a.engineChoices), slices.Clone(a.workspaceChoices), slices.Clone(a.statusChoices)
	c.mode = a.mode
	c.sessions, c.workspaces = a.sessionsRev, a.workspacesRev
	c.total, c.archived = a.sidebarTotals()
	c.visible, c.counts = a.filterSidebar(a.mode != modeHome)
	if a.mode == modeHome {
		c.roots = nil
		c.timeline = a.buildHomeTimeline(c.visible)
		return c.visible, nil
	}
	c.timeline = homeTimeline{}
	c.roots = tree.BuildWithWorkspaces(c.visible, tree.Mode(a.mode), a.treeWorkspaces())
	showEmpty := a.display.Workspace.ShowEmpty && a.query == "" && a.windowChoice == "" &&
		a.homeMachine == "" && len(a.engineChoices)+len(a.workspaceChoices)+len(a.statusChoices) == 0
	if a.mode == int(tree.ByWorkspace) && !showEmpty {
		c.roots = slices.DeleteFunc(c.roots, func(root *tree.Node) bool {
			return root.Count == 0
		})
	}
	return c.visible, c.roots
}

func matches(s model.Session, q string) bool {
	fields := []string{s.Title, s.CWD, s.Workspace, s.WorkspaceGroup, s.Engine, s.Machine, s.Model, s.Status, s.Key, s.AgentPath, s.ProjectID, s.ProjectName, s.ProjectPath}
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
}
