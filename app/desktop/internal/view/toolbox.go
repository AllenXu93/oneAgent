package view

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui"
)

const (
	boxFiles = iota
	boxEnvironment
	boxContext
)

type sessionToolbox struct {
	changesFolded, filesFolded           bool
	native                               *nativeContext
	sampleAt                             time.Time
	last                                 *model.Block
	scope                                fileScope
	engine, group                        string
	open                                 bool
	tab                                  int
	expanded                             [3]map[string]bool
	shownNames                           map[string]int
	scroll                               [3]ui.ScrollState
	dialog                               bool
	document                             string
	viewer                               documentViewer
	local                                *toolboxLocal
	environment                          *environmentLoad
	data                                 *model.Detail
	tail                                 *model.Turn
	blocks                               int
	files                                []sessionFile
	fileLoad                             *model.Detail
	sections                             []contextGroup
	tools                                []string
	preview                              *turnResultPanel
	changeTurn                           string
	changeRunning, wasOpen, openedBefore bool
	focusDraft                           bool
}

func (b *sessionToolbox) clearPreview() {
	if b.preview != nil {
		b.preview.cancel()
		b.preview = nil
	}
}

func (a *App) syncToolbox() {
	b := &a.toolbox
	if a.detail == nil || a.newChat != nil || a.settings != nil || a.recap != nil || a.reviews.overview.NativeID != "" || a.isReadingPaper() {
		b.clearPreview()
		b.stopContext()
		b.stopEnvironment()
		*b = sessionToolbox{}
		return
	}
	s := a.detail.Session
	if scope := a.fileScope(); scope != b.scope || b.engine != s.Engine || b.group != s.WorkspaceGroupID {
		b.clearPreview()
		b.stopContext()
		b.stopEnvironment()
		*b = sessionToolbox{scope: scope, engine: s.Engine, group: s.WorkspaceGroupID, tab: boxContext}
	}
	if !b.open {
		b.files, b.fileLoad = nil, nil
		if b.data != a.detail {
			b.data, b.tail, b.last = nil, nil, nil
			b.sections, b.tools = nil, nil
		}
	}
}

// Keep the current session warm independently of the popover and selected tab.
func (a *App) prepareToolbox(c *ui.Context, force bool) {
	b, d := &a.toolbox, a.detail
	s := d.Session
	if s.Key != a.selected {
		b.clearPreview()
		b.stopEnvironment()
		return
	}
	var last *model.Turn
	if len(d.Turns) > 0 {
		last = d.Turns[len(d.Turns)-1]
	}
	id := turnStableKey(last)
	running := s.Status == "in_progress"
	finished := b.changeRunning && !running
	changed := b.changeTurn != id
	b.changeTurn, b.changeRunning = id, running
	if force || finished || changed && !running || b.environment == nil {
		b.loadLocal(a, s)
	}
	a.prepareChanges(c, force, changed, finished)
}

var floatToolboxMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<g fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" stroke-linecap="round">
<path d="M8 5H4a2 2 0 0 0-2 2v12a2 2 0 0 0 2 2h13a2 2 0 0 0 2-2v-4"/>
<rect x="10" y="3" width="12" height="9" rx="1.5"/></g></svg>`))

func (a *App) placeToolbox(collapsed bool) {
	a.toolbox.open = false
	if a.display.Appearance.ToolboxCollapsed != collapsed {
		a.display.Appearance.ToolboxCollapsed = collapsed
		a.saveDisplay()
	}
	a.invalidate()
}

func (a *App) toolboxButton(c *ui.Context) {
	b := &a.toolbox
	t := c.Theme()
	d := a.detail
	b.refreshContext(a, c, d.Session)
	sample, _, hint := b.contextSample(d)
	used, limit := sample.Tokens, sample.Window
	color := t.TextMuted
	text := "工具箱"
	tip := "会话工具箱"
	var fraction float32
	if used > 0 && limit > 0 {
		fraction = min(1, float32(used)/float32(limit))
		text = fmt.Sprintf("%.0f%%", 100*fraction)
		tip = fmt.Sprintf("最近上下文 · %d / %d tokens", used, limit)
		if hint {
			text = "≈" + text
			tip += " · 窗口按模型标识估算"
		}
		if fraction >= .8 {
			color = contextUsageColor(fraction)
		}
	} else if limit > 0 {
		text = windowSizeLabel(limit)
		tip = fmt.Sprintf("上下文窗口 · %d tokens · 暂无用量", limit)
		if hint {
			text = "≈" + text
			tip += " · 按模型估算"
		}
	} else if used > 0 {
		text = tokenCount(used)
		tip = fmt.Sprintf("最近一次调用 · %d tokens · 窗口上限未知", used)
	}
	collapsed := a.display.Appearance.ToolboxCollapsed
	anchor := ui.ButtonBase(c).Shrink(0).Center().Label("会话工具箱").Tooltip(tip).Radius(7).Background(t.Surface)
	if collapsed {
		anchor.Size(26, 26)
		if used > 0 || limit > 0 {
			anchor.Tooltip("会话工具箱 · " + tip)
		}
	} else {
		anchor.Absolute().Right(19).Top(7).Height(28).Padding(0, 10).Gap(6).Radius(15).Border(1, t.Border).
			Shadow(0, 2, 6, 0, ui.RGBA(0, 0, 0, .08))
	}
	if anchor.Hovered() || b.open {
		anchor.Border(1, tint(t.Accent, .52))
	}
	anchor.Children(func() {
		if fraction > 0 {
			ui.Box(c).Size(17, 17).Radius(9).Center().ConicGradient(ui.ConicGradient{Stops: []ui.GradientStop{
				{At: 0, Color: color}, {At: fraction, Color: color}, {At: fraction, Color: t.Border}, {At: 1, Color: t.Border},
			}}).Children(func() { ui.Box(c).Size(11, 11).Radius(6).Background(t.Surface) })
		} else {
			ui.Icon(c, workspaceMark).Size(14, 14).TextColor(color)
		}
		if collapsed {
			return
		}
		ui.Text(c, text).FontSize(12).FontWeight(600).TextColor(color)
		arrow := chevronDownMark
		if b.open {
			arrow = chevronUpMark
		}
		ui.Icon(c, arrow).Size(10, 10).TextColor(t.TextMuted)
	})
	if anchor.Clicked() {
		b.open = !b.open
		b.scroll[boxFiles] = ui.ScrollState{}
		delete(b.expanded[boxFiles], "全部改动")
	}
	if !b.open {
		return
	}
	width, height := c.Size()
	b.syncData(d)
	changed := 0
	if p := b.preview; p != nil && p.worktree != nil {
		changed = resultFiles(p.summary.Review.Summary)
	} else if len(d.Turns) > 0 && a.results.summaryKey == d.Session.Key {
		changed = resultFiles(a.results.summaries[d.Turns[len(d.Turns)-1].ID].Review.Summary)
	}
	// A press inside the document dialog must not dismiss its parent popover.
	open := true
	popover := ui.PopoverBase(c, anchor, &open, func(panel ui.Element) {
		panel.Column().Width(min(380, width-20)).Radius(14).Border(1, t.Border).Background(t.Surface).
			Shadow(0, 8, 24, 0, ui.RGBA(0, 0, 0, .16)).Padding(0, 0, 8, 0)
		panel.Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Padding(6, 9).Gap(4).Children(func() {
				for i, label := range []string{"文件", "环境", "上下文"} {
					icon := []*ui.SVG{fileMark, machineMark, usageMark}[i]
					btn := ui.ButtonBase(c).Label("工具箱 · "+label).Height(29).Padding(0, 8).Radius(7).AlignItems(ui.Center).Gap(5).Selected(i == b.tab)
					fg := t.TextMuted
					if i == b.tab {
						fg = t.Accent
						btn.Background(tint(t.Accent, .11))
					} else if btn.Hovered() {
						btn.Background(t.SurfaceHover)
					}
					btn.Children(func() {
						ui.Icon(c, icon).Size(14, 14).TextColor(fg)
						ui.Text(c, label).FontSize(12).FontWeight(550).TextColor(fg)
						if i == boxFiles && changed > 0 {
							ui.Text(c, fmt.Sprint(changed)).FontSize(10.5).FontWeight(600).TextColor(fg).Padding(1, 4).Radius(5).Background(tint(fg, .10))
						}
					})
					if btn.Clicked() {
						b.tab = i
					}
				}
				ui.Spacer(c)
				if b.tab == boxFiles && a.headerGlyph(c, refreshMark, "刷新文件列表", t.TextMuted, false).Tooltip("重新读取会话文件和改动").Clicked() {
					b.files, b.fileLoad = nil, nil
					b.scroll[boxFiles] = ui.ScrollState{}
					a.prepareToolbox(c, true)
				}
				if b.tab == boxEnvironment && a.headerGlyph(c, refreshMark, "刷新环境", t.TextMuted, false).Tooltip("重新读取工作区和 Git 状态").Clicked() {
					a.prepareToolbox(c, true)
				}
				if a.headerGlyph(c, floatToolboxMark, "悬浮工具箱", t.TextMuted, !collapsed).Tooltip("悬浮在消息区右上角").Clicked() {
					a.placeToolbox(false)
				}
				if ui.Button(c, "−").Size(26, 26).Padding(0).FontSize(15).Label("收起工具箱").Tooltip("收进标题栏").Clicked() {
					a.placeToolbox(true)
				}
			})
			ui.Divider(c)
			c.Key(b.tab)
			ui.Scroll(c).FillWidth().MaxHeight(max(110, min(485, height-170))).TrackScroll(&b.scroll[b.tab]).Children(func() {
				ui.Column(c).FillWidth().Padding(8, 10, 2, 10).Gap(2).Children(func() {
					switch b.tab {
					case boxFiles:
						a.toolboxFiles(c)
					case boxEnvironment:
						a.toolboxEnvironment(c)
					case boxContext:
						a.toolboxContext(c)
					}
				})
			})
		})
	}).AttachTo(anchor, ui.AnchorBottomEnd, ui.AnchorTopEnd).AttachEdgeMargin(8).Margin(6, 0, 0, 0)
	if b.dialog {
		a.showDocument(c)
	} else if !open && a.results.preview == nil {
		// The side pane is an extension of the toolbox. Allow its controls
		// to be used without dismissing the list or resetting its scroll.
		x, _, _ := anchor.PointerPosition()
		if !popover.PressedOutside() && a.results.panel != nil {
			a.closeTurnResult()
		} else if !a.hasSidePane() || !popover.PressedOutside() || x <= anchor.LayoutBounds().W {
			b.open = false
		}
	}
}

func (b *sessionToolbox) syncData(d *model.Detail) {
	var tail *model.Turn
	n := 0
	if len(d.Turns) > 0 {
		tail = d.Turns[len(d.Turns)-1]
		n = len(tail.Blocks)
	}
	var last *model.Block
	if n > 0 && !tail.Blocks[n-1].Streaming {
		last = tail.Blocks[n-1]
	}
	if b.data != d || tail != b.tail || b.blocks != n || b.sampleAt != d.ContextAt || b.last != last {
		b.data, b.tail, b.blocks = d, tail, n
		b.sampleAt, b.last = d.ContextAt, last
		b.sections, b.tools = nil, nil
	}
	if b.sections == nil {
		sample, at, _ := b.contextSample(d)
		b.sections, b.tools = estimateInventory(d, b.inventory(), sample.Tokens, at)
	}
}

func boxTitle(c *ui.Context, label string) {
	ui.Text(c, label).FontSize(11).FontWeight(600).TextColor(c.Theme().TextMuted).Padding(6, 7, 3, 7)
}
func boxNote(c *ui.Context, text string) {
	ui.Text(c, text).FontSize(11).TextColor(c.Theme().TextMuted).FillWidth().Padding(4, 7)
}
func boxLine(c *ui.Context, icon *ui.SVG, label, value string, end *ui.SVG, active bool) bool {
	t := c.Theme()
	row := ui.Row(c).FillWidth().MinWidth(0).Padding(6, 7).Gap(7).AlignItems(ui.Center).Radius(6)
	fg := t.Text
	if end != nil {
		row.Role(ui.RoleButton).Label(label)
		if row.Hovered() {
			row.Background(t.SurfaceHover)
		}
	}
	if active {
		fg = t.Accent
	}
	row.Children(func() {
		if icon != nil {
			ui.Icon(c, icon).Size(14, 14).TextColor(fg)
		}
		ui.Text(c, label).FontSize(12).SingleLine().TextColor(fg).MaxWidthPercent(60).Shrink(0)
		ui.Text(c, value).FontSize(11.5).SingleLine().TextAlign(ui.End).Grow(1).MinWidth(0).TextColor(t.TextMuted).Tooltip(value)
		if end != nil {
			ui.Icon(c, end).Size(12, 12).TextColor(t.TextMuted)
		}
	})
	return end != nil && row.Clicked()
}

// Expansion is independent for every row and survives switching tabs.
func (b *sessionToolbox) toggleSection(name string) {
	if b.expanded[b.tab] == nil {
		b.expanded[b.tab] = make(map[string]bool)
	}
	rows := b.expanded[b.tab]
	rows[name] = !rows[name]
}

func (b *sessionToolbox) disclosure(c *ui.Context, icon *ui.SVG, label, value string, body func()) {
	arrow := chevronRightMark
	active := b.expanded[b.tab][label]
	if active {
		arrow = chevronDownMark
	}
	if boxLine(c, icon, label, value, arrow, active) {
		b.toggleSection(label)
	}
	if b.expanded[b.tab][label] {
		ui.Column(c).AlignSelf(ui.Stretch).Margin(0, 0, 5, 14).BorderStartWidth(1).BorderColor(c.Theme().Border).Padding(0, 0, 0, 6).Children(body)
	}
}

func (a *App) toolboxEnvironment(c *ui.Context) {
	b := &a.toolbox
	s := a.detail.Session
	boxTitle(c, "工作区")
	if name := homeFirstText(s.WorkspaceGroup, s.Workspace); name != "" {
		boxLine(c, workspaceMark, "名称", name, nil, false)
	}
	machine := s.Machine
	if !s.Remote {
		machine = strings.TrimSpace(machine + " 本机")
	} else {
		machine = strings.TrimSpace(machine + " 远端")
	}
	boxLine(c, machineMark, "环境", machine, nil, false)
	if s.CWD != "" {
		path := s.CWD
		if !s.Remote {
			path = localWorkingDir(path)
		}
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(2).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Children(func() {
				if boxLine(c, folderMark, "路径", s.CWD, copyMark, false) {
					c.WriteClipboard(path)
					c.Toast("已复制工作路径")
				}
			})
			if !s.Remote && filepath.IsAbs(path) {
				if a.headerGlyph(c, sidebarMark, "展开工作目录", c.Theme().TextMuted, false).Tooltip("在右侧展开工作目录").Clicked() {
					a.expandWorkingDirectory()
					b.open = false
				}
			}
		})
	}
	branch := a.sessionBranch(s)
	info := b.local
	if info != nil && info.git.branch != "" {
		g := info.git
		branch = g.branch
		if n := g.changed; n > 0 {
			branch += fmt.Sprintf(" · %d 个改动", n)
		}
		b.disclosure(c, branchMark, "Git", branch, func() {
			if g.remote != "" {
				boxNote(c, g.remote)
			}
			if g.upstream != "" {
				boxLine(c, nil, "上游分支", g.upstream, nil, false)
				boxLine(c, nil, "同步状态", g.sync, nil, false)
			}
			boxLine(c, nil, "工作区", fmt.Sprintf("已暂存 %d · 未暂存 %d", g.staged, g.unstaged), nil, false)
			if turn := b.latestTurn(a); turn != nil && a.results.summaryKey == s.Key && resultFiles(a.results.summaries[turn.ID].Review.Summary) > 0 {
				if resultAction(c, resultsMark, "查看本轮改动", "查看本轮改动", false).Clicked() {
					a.openTurnResult(s.Key, turn.ID, a.turnRunning(turn, a.detail))
				}
			}
		})
	} else if branch != "" {
		boxLine(c, branchMark, "当前分支", branch, nil, false)
	}
	ui.Divider(c)
	boxTitle(c, "当前会话")
	caption := engineLabel(s.Engine)
	if s.Model != "" {
		caption += " · " + s.Model
	}
	b.disclosure(c, infoMark, "会话信息", caption, func() {
		if !s.Started.IsZero() {
			boxLine(c, nil, "开始时间", s.Started.Local().Format("01-02 15:04"), nil, false)
		}
		if !s.Updated.IsZero() {
			boxLine(c, nil, "最近更新", relative(s.Updated), nil, false)
		}
		if s.Effort != "" {
			boxLine(c, nil, "推理强度", effortLabel(s.Effort), nil, false)
		}
		n := max(a.detail.TotalTurns, len(a.detail.Turns))
		label := "累计费用"
		if a.detail.CostPartial {
			label = "已加载费用"
		}
		boxLine(c, nil, label, fmt.Sprintf("%d 轮 · %s", n, estimate(a.detail.Cost)), nil, false)
	})
	if info != nil && len(info.rules) > 0 && boxLine(c, fileMark, "指令", info.ruleLabel(), filePublishMark, false) {
		b.openDocument("指令")
	}
	b.connectors(c, a.detail.Context.Servers)
	if info != nil && len(info.memory) > 0 && boxLine(c, listMark, "记忆", filepath.Base(info.memory[0].path), filePublishMark, false) {
		b.openDocument("记忆")
	}
	if info == nil && (!s.Remote || s.WorkspaceGroupID != "") {
		boxNote(c, "正在读取工作区…")
	}
	if s.Remote {
		boxNote(c, "远端会话仅展示已上报的信息")
	}
}
