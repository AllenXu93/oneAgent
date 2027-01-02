package view

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/resources"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// mark is the app's face on the empty pane.
func (a *App) mark(c *ui.Context) {
	ui.Image(c, resources.AppIcon).Size(58, 58)
}

const (
	paneHeaderLeft    float32 = 32
	headerBranchWidth         = 860
	headerCostWidth           = 980
)

func paneHeader(c *ui.Context) ui.Element {
	return ui.Column(c).FillWidth().Padding(12, 12, 10, paneHeaderLeft).Gap(8).DragWindow()
}

func paneHeaderRow(c *ui.Context) ui.Element {
	return ui.Row(c).FillWidth().MinHeight(26).Gap(8).AlignItems(ui.Center)
}

func paneTitle(c *ui.Context, title string) ui.Element {
	return ui.Text(c, title).Role(ui.RoleHeading).Level(1).FontSize(15).FontWeight(600).
		LetterSpacing(-0.2).SingleLine().Shrink(1).MinWidth(0)
}

// header is one compact line: whose conversation this is and what state it
// is in, with the price and the pane toggles at the right. The longer facts
// — the model's rate card, the token ledger, the full directory — unfold
// below it from the ⓘ icon.
func (a *App) header(c *ui.Context) {
	t := c.Theme()
	d := a.detail
	s := d.Session
	width := a.mainPaneWidth(c)
	compact := width < 780
	stack := width < 410
	// The last committed viewport includes the composer, expanded details
	// and terminal. Dock temporarily without changing the saved preference.
	height := a.chat.Bounds(c).H
	_, windowHeight := c.Size()
	queued := false
	if windowHeight < 640 {
		for _, pending := range a.pending {
			if pending.Key == s.Key {
				queued = true
				break
			}
		}
	}
	// Review links align the target at the very top of the viewport.
	a.toolbox.docked = a.display.Appearance.ToolboxCollapsed || a.reviews.jump != nil ||
		queued || height > 0 && height+a.toolbox.reserved < 260

	// The header is the window's drag strip too, so it can sit at the very
	// top of the pane with no title band above it.
	paneHeader(c).Children(func() {
		row := paneHeaderRow(c)
		// With the toolbar auto-hidden the icons appear under the pointer;
		// an open ··· menu keeps them on screen so its anchor stays put.
		controls := func(bar ui.Element) {
			showIcons := !a.headerAutoHide || bar.Hovered() || a.pickOpen == "header-more" || a.paper.panel.open
			linkedLabel := "＋ 新建关联对话"
			if compact {
				linkedLabel = "＋"
			}
			if ui.Button(c, linkedLabel).Label("＋ 新建关联对话").Tooltip("新建关联对话").Height(26).Padding(0, 8).FontSize(12).
				Disabled(a.reviews.busy || a.reviews.create != nil).Clicked() {
				a.openLinkedCreate(s, s.Engine, "")
			}
			if a.reviews.overview.NativeID == "" && a.toolbox.docked {
				a.toolboxButton(c)
			}
			a.headerIcons(c, showIcons, width < 700)
		}
		row.Children(func() {
			engineAvatar(c, s.Engine, 22)
			if prefix := sessionPrefix(s); prefix != "" {
				iconOnly := s.Title != ""
				a.sessionDirectoryTrigger(c, s, prefix, iconOnly)
				if !iconOnly {
					ui.Text(c, "/").FontSize(12).TextColor(tint(t.TextMuted, 0.55)).SingleLine()
				}
			}
			// The title keeps its own width and the facts follow it directly,
			// instead of a spacer pushing them to the window's far edge.
			paneTitle(c, s.Title).TruncateMiddle().Tooltip(s.Title)
			// The facts read as a footer line under the title's own size:
			// smaller type, sitting on the title's baseline rather than
			// floating at its middle.
			meta := ui.Row(c).Shrink(0).Gap(6).AlignItems(ui.End)
			meta.Children(func() {
				if branch := a.sessionBranch(s); width >= headerBranchWidth && branch != "" {
					ui.Icon(c, branchMark).Size(10, 10).TextColor(t.TextMuted).Padding(0, 0, 2, 0)
					ui.Text(c, branch).MaxWidth(112).Tooltip(branch).FontSize(11).TextColor(t.TextMuted).SingleLine()
				}
				if s.Status != "" {
					color := statusColor(t, s.Status)
					// The header says how it ended; a conversation abandoned
					// days ago is history, not something still asking.
					if abandoned(s.Status, s.IncompleteReason, s.Updated, time.Now()) {
						color = t.TextMuted
					}
					label := statusLabel(s.Status, s.IncompleteReason)
					ui.Row(c).Size(7, 7).Radius(3.5).Background(color).Label(label).Tooltip(label).
						Margin(0, 0, 3, 0)
				}
				if width >= headerCostWidth {
					ui.Text(c, relative(s.Updated)).FontSize(11).TextColor(t.TextMuted).SingleLine()
					a.headerPrice(c)
				}
			})
			ui.Spacer(c)
			if !stack {
				controls(row)
			}
		})
		if stack {
			bar := ui.Row(c).FillWidth().Wrap().Gap(4).AlignItems(ui.Center)
			bar.Children(func() { controls(bar) })
		}
		a.agentFamily(c, s)
		if a.headerDetail {
			a.headerDetails(c)
		}
	})
	ui.Divider(c)
}

// sessionPrefix names where the conversation lives in a word or two: its
// workspace, else the directory's own name. The full path is in the detail
// section, not the title line.
func sessionPrefix(s model.Session) string {
	if s.Workspace != "" {
		return s.Workspace
	}
	if s.CWD == "" {
		return ""
	}
	return path.Base(strings.TrimSuffix(s.CWD, "/"))
}

// headerPrice is the session's running total; the ⓘ detail says what is in
// it. While older pages are still being read the number is a lower bound,
// and saying "起" is what keeps it from looking like it changed by itself.
func (a *App) headerPrice(c *ui.Context) {
	d := a.detail
	price := usd(d.Cost.CostUSD)
	if d.Cost.CostUSD <= 0 && len(d.Cost.Unpriced) > 0 {
		price = "未定价"
	}
	if d.CostPartial && d.Cost.CostUSD > 0 {
		price += " 起"
	}
	text := ui.Text(c, price).FontSize(10).SingleLine()
	if d.CostPartial {
		text.Tooltip("更早的对话还在读取；读完后显示整个会话的价格，只会更高")
	}
}

// headerIcons is the compact toolbar: detail, copy id, file pane, terminal,
// and the ··· menu that decides whether the toolbar hides until hovered.
// Auto-hide never takes ··· itself away — it is the visible way back — and
// the hidden icons keep their space so the title does not reflow under the
// pointer.
func (a *App) headerIcons(c *ui.Context, show, compact bool) {
	sessionID := sessionCopyID(a.detail.Session)
	paper := a.theme == paperPalette
	ui.Row(c).Shrink(0).Gap(3).AlignItems(ui.Center).Children(func() {
		switch {
		case paper || show:
			a.headerIcon(c, infoMark, "会话详情：模型、用量与目录", a.headerDetail, func() {
				a.headerDetail = !a.headerDetail
			})
			a.paperBookmarkButton(c)
			if paper && !compact {
				if ui.Button(c, "专注阅读").Padding(4, 9).FontSize(11.5).Clicked() {
					a.readingSession = a.selected
				}
			}
			if !compact && sessionID != "" {
				a.copyIcon(c, sessionID, "复制会话 ID: "+sessionID)
			}
			p := a.filePane
			expanded := a.results.panel == nil && p != nil && !p.listCollapsed && (p.mode == workspaceFiles || p.scope.remote)
			icon, tip := folderMark, "展开或收起工作目录"
			if a.detail.Session.Remote {
				icon, tip = sidebarMark, "展开或收起会话文件"
			}
			if a.headerGlyph(c, icon, "展开或收起文件栏", c.Theme().TextMuted, expanded).Tooltip(tip).Clicked() {
				a.toggleWorkspaceDirectory()
			}
			if !compact {
				a.terminalIcons(c)
			}
		case compact:
			ui.Row(c).Width(3*26 + 2*3)
		default:
			n := 4 // detail, bookmark, files, CLI attach
			if !a.detail.Session.Remote {
				n++ // directory shell
			}
			if sessionID != "" {
				n++
			}
			ui.Row(c).Width(float32(n*26 + (n-1)*3))
		}
		more := ui.ButtonBase(c).Role(ui.RoleButton).Size(26, 26).Justify(ui.Center).AlignItems(ui.Center).
			Radius(7).Label("工具栏选项")
		if a.headerAutoHide {
			more.Background(tint(c.Theme().TextMuted, 0.08))
		}
		if more.Hovered() {
			more.Background(c.Theme().SurfaceHover)
		}
		more.Children(func() {
			ui.Icon(c, moreMark).Size(13, 13).TextColor(c.Theme().TextMuted)
		})
		options := []pickOption{{label: "自动隐藏工具栏", value: "autohide", checked: a.headerAutoHide}}
		if compact {
			if paper {
				options = append(options, pickOption{label: "专注阅读", value: "read"})
			}
			if sessionID != "" {
				options = append(options, pickOption{label: "复制会话 ID", value: "copy", tip: sessionID})
			}
			if !a.detail.Session.Remote {
				options = append(options, a.terminalOption("shell"))
			}
			options = append(options, a.terminalOption("attach"))
		}
		a.pickOpenOn(c, more, "header-more", pickSpec{min: 160, max: 260, sections: []pickSection{{options: options}}}, func(value string) {
			switch value {
			case "autohide":
				a.setHeaderAutoHide(!a.headerAutoHide)
			case "copy":
				copyText(sessionID)
				c.Toast("已复制会话 ID")
			case "read":
				a.readingSession = a.selected
			case "shell", "attach":
				a.toggleSessionTerminal(value)
			}
		})
	})
}

// headerIcon is one quiet glyph action, in the sidebar footer's style: a
// small muted mark on a faint chip, the accent fill only while its pane is
// open.
func (a *App) headerIcon(c *ui.Context, mark *ui.SVG, tip string, active bool, onClick func()) {
	if a.headerGlyph(c, mark, tip, c.Theme().TextMuted, active).Clicked() {
		onClick()
	}
}

func iconAction(c *ui.Context, mark *ui.SVG, label, tip string) ui.Element {
	btn := ui.ButtonBase(c).Size(28, 28).Center().Radius(7).Role(ui.RoleButton).Label(label).Tooltip(tip)
	fg := c.Theme().TextMuted
	if btn.Hovered() {
		btn.Background(c.Theme().SurfaceHover)
		fg = c.Theme().Text
	}
	btn.Children(func() { ui.Icon(c, mark).Size(15, 15).TextColor(fg) })
	return btn
}

// headerGlyph is headerIcon with the mark's color chosen by the caller, for
// the copy control's green check. It returns the element so a caller that
// opens a panel instead of running an action can hand it to pickOpenOn.
func (a *App) headerGlyph(c *ui.Context, mark *ui.SVG, tip string, color ui.Color, active bool) ui.Element {
	t := c.Theme()
	btn := ui.ButtonBase(c).Size(26, 26).Justify(ui.Center).AlignItems(ui.Center).
		Radius(7).Role(ui.RoleButton).Label(tip).Tooltip(tip)
	if active {
		btn.Background(t.Selection)
	} else if btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		ui.Icon(c, mark).Size(15, 15).TextColor(color)
	})
	return btn
}

// copyIcon is the header's copy control: after the click the copy mark flips
// to a green check for a moment, so the copy visibly landed.
func (a *App) copyIcon(c *ui.Context, text, tip string) {
	mark, color := copyMark, c.Theme().TextMuted
	if a.isCopied(text) {
		mark, color = checkMark, c.Theme().Success
	}
	if a.headerGlyph(c, mark, tip, color, false).Clicked() {
		copyText(text)
		a.flashCopied(text)
	}
}

// The toolbar and its compact menu share the same two actions. The terminal
// mark opens a shell in the session's directory, and the engine's own icon
// attaches the session's CLI to the conversation. A remote session has no
// shell — only the attach. Hiding a pane keeps the process running.
func (a *App) terminalOption(kind string) pickOption {
	pane := a.terminals[a.selected]
	attach := kind == "attach"
	label := "目录终端"
	if attach {
		label = "接管 CLI"
	}
	if pane != nil && pane.attach != attach {
		pane = pane.other
	}
	opt := pickOption{value: kind, label: label}
	switch {
	case pane != nil && !pane.hidden:
		opt.label, opt.checked = "隐藏"+label, true
	case pane != nil:
		opt.label = "显示" + label
	case attach && runningStatus(a.detail.Session.Status):
		opt.label, opt.disabled = "会话正在运行，结束后才能接管 CLI", true
	}
	return opt
}

func (a *App) toggleSessionTerminal(kind string) {
	opt := a.terminalOption(kind)
	if opt.checked {
		a.toggleTerminal()
	} else if !opt.disabled {
		a.openTerminal(kind)
	}
}

func (a *App) terminalIcons(c *ui.Context) {
	s := a.detail.Session
	if !s.Remote {
		shell := a.terminalOption("shell")
		a.headerIcon(c, terminalMark, shell.label, shell.checked, func() { a.toggleSessionTerminal("shell") })
	}
	t := c.Theme()
	attach := a.terminalOption("attach")
	tip, active, working := attach.label, attach.checked, attach.disabled
	btn := ui.Row(c).Size(26, 26).Justify(ui.Center).AlignItems(ui.Center).
		Radius(7).Background(tint(t.TextMuted, 0.08)).Role(ui.RoleButton).Focusable().Disabled(working).Label(tip).Tooltip(tip)
	if active {
		btn.Background(t.Selection)
	} else if !working && btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		icon := ui.Row(c)
		icon.Children(func() {
			engineAvatar(c, s.Engine, 14)
		})
		if working {
			icon.Opacity(0.35)
		}
	})
	if working {
		return
	}
	if btn.Clicked() {
		a.toggleSessionTerminal("attach")
	}
}

// headerDetails is what ⓘ unfolds: the model and its rate card, the token
// ledger, and the working directory with its own actions.
func (a *App) headerDetails(c *ui.Context) {
	t := c.Theme()
	d := a.detail
	s := d.Session
	ui.Column(c).Gap(5).Padding(2, 0, 2, 30).Children(func() {
		a.headerDirectory(c, s)
		policy := "未同步"
		if s.ManagedID == "" {
			policy = "原生 CLI 管理"
		} else if a.approvalKey == a.selected {
			switch a.approvalMode {
			case "default":
				policy = "默认策略"
			case "native":
				policy = "由原生 CLI 决定"
			case "interactive":
				policy = "交互审批"
			case "no-tools":
				policy = "禁用工具"
			case "bypass":
				policy = "Full · 跳过审批"
			}
		}
		ui.Text(c, "权限 · "+policy).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
		if width := a.mainPaneWidth(c); width < headerCostWidth {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if branch := a.sessionBranch(s); width < headerBranchWidth && branch != "" {
					ui.Icon(c, branchMark).Size(11, 11).TextColor(t.TextMuted)
					ui.Text(c, branch).Shrink(1).MinWidth(0).Tooltip(branch).FontSize(11.5).SingleLine()
				}
				ui.Text(c, relative(s.Updated)).FontSize(11).TextColor(t.TextMuted).SingleLine()
				a.headerPrice(c)
			})
		}
		if s.Model != "" {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, s.Model).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
				if rate := rateLabel(s.Model); rate != "" {
					ui.Text(c, rate).FontSize(11).TextColor(t.TextMuted).SingleLine().
						Tooltip("每百万 token 的标价；估算按实际用量（含缓存读写）和计价档计算")
				}
			})
		}
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			tokens := ui.Text(c, tokenLine(d.Cost)).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
			if _, ok := cacheHitRate(d.Cost); ok {
				tokens.Tooltip("缓存命中率 = 缓存读 / (输入 + 缓存读 + 缓存写)")
			}
			if len(d.Cost.Unpriced) > 0 {
				ui.Text(c, "未定价: "+strings.Join(d.Cost.Unpriced, ", ")).
					FontSize(11.5).TextColor(t.Warning).SingleLine()
			}
		})
	})
}

// headerDirectory is the detail section's directory line: the machine for a
// remote row, the full path, and the two things one does with a path.
func (a *App) headerDirectory(c *ui.Context, s model.Session) {
	t := c.Theme()
	dir := s.CWD
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		if s.Machine != "" {
			ui.Text(c, s.Machine).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
		}
		if dir == "" {
			ui.Text(c, "目录未上报").FontSize(11.5).TextColor(t.TextMuted)
			return
		}
		ui.Text(c, dir).FontSize(11.5).TextColor(t.TextMuted).SingleLine().MinWidth(0)
		mark, color := copyMark, t.TextMuted
		if a.isCopied(dir) {
			mark, color = checkMark, t.Success
		}
		a.detailIcon(c, mark, "复制路径", color, func() {
			copyText(dir)
			a.flashCopied(dir)
		})
		if !s.Remote {
			a.detailIcon(c, folderMark, "在 Finder 中显示", t.TextMuted, func() {
				revealPath(localWorkingDir(dir))
			})
		}
	})
}

// detailIcon is the detail rows' small glyph action, quieter than the
// header's 26px chips so it sits inside an 11.5pt text line.
func (a *App) detailIcon(c *ui.Context, mark *ui.SVG, label string, color ui.Color, onClick func()) {
	btn := ui.Row(c).Size(18, 18).Justify(ui.Center).AlignItems(ui.Center).
		Radius(5).Label(label)
	if btn.Hovered() {
		btn.Background(c.Theme().SurfaceHover)
	}
	btn.Children(func() {
		ui.Icon(c, mark).Size(11, 11).TextColor(color)
	})
	if btn.Clicked() {
		onClick()
	}
}

// openExternalTerminal asks the source to hand the open session to its own CLI in a new
// terminal window. It runs off the UI thread: finding the CLI's arguments and
// opening the terminal can each take a moment.
func (a *App) openExternalTerminal() {
	if a.detail == nil {
		return
	}
	key := a.selected
	a.sendErr = ""
	a.receipt = "正在打开终端…"
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		err := a.src.Attach(ctx, key)
		a.onMain(func() {
			a.receipt = ""
			if err != nil {
				a.sendErr = "无法打开终端: " + err.Error()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) conversation(c *ui.Context) {
	d := a.detail
	if key := a.deferredReadKey; key != "" && a.board == nil {
		a.deferredReadKey = ""
		if key == a.selected && key == d.Session.Key {
			a.markRead(key, a.deferredReadAt)
		}
	}
	turns := a.conversationTurns(d)
	a.loadVisibleReplies(turns)
	if a.completions.rendered != d && (len(a.completions.unread) > 0 || (a.conversationFeed != nil && len(a.conversationFeed.replyPreviews) > 0)) {
		// The new transcript has no visible range until this frame is laid out.
		c.AnimationFrame()
	}
	a.readVisibleCompletions()
	a.completions.rendered = d
	if a.resumingChat(c, turns) {
		return
	}
	if target := a.completions.target; target.Session == d.Session.Key {
		for i, turn := range turns {
			if turn.ID == target.TurnID {
				a.chat.FollowEnd = false
				align := ui.End
				if a.completions.searchTarget && a.completions.searchQuestion {
					align = ui.Start
				}
				if jump := a.reviews.jump; jump != nil {
					if jump.Reply && finalReply(turn) == nil && a.reviewHistoryLoaded(d.Session) {
						jump.Reply = false
						c.Toast("这一轮没有回复，已定位到指令")
					}
					if !jump.Reply {
						align = ui.Start
					}
				}
				a.chat.ScrollTo(i, align)
				a.scrollToLast = false
				a.completions.target = source.TurnCompletion{}
				break
			}
		}
		if a.completions.target.TurnID != "" {
			feed := a.conversationFeed
			if a.completions.searchTarget && !a.detailLoading && (feed == nil || (!feed.loading && !feed.paging && !feed.summaryPending && !feed.earlierAvailable())) {
				a.completions.target = source.TurnCompletion{}
				c.Toast("这条消息已不在当前历史中")
			} else if a.reviews.jump != nil && a.reviewHistoryLoaded(d.Session) {
				a.completions.target = source.TurnCompletion{}
				a.reviews.jump = nil
				c.Toast("当前会话找不到对应的评审消息")
			} else {
				ui.Text(c, "正在等待目标轮次同步…").FontSize(11).TextColor(c.Theme().TextMuted)
			}
		}
	}
	queued := a.pendings(d.Session.Key)
	v := transcriptView{detail: d, md: &a.md, branches: forkPoints(d)}
	count := len(turns) + len(queued)
	a.conversationList(c, d.Session.Key, count, func(i int) any {
		if i >= len(turns) {
			return queued[i-len(turns)].rowKey()
		}
		return turnKey(turns[i], i)
	}, func(i int) bool {
		return i >= len(turns)
	}, func(i int) {
		if i >= len(turns) {
			a.queuedRow(c, queued[i-len(turns)])
			return
		}
		a.turn(c, v, turns[i])
	})
	a.autoloadEarlier(count)
}

func (a *App) conversationTurns(d *model.Detail) []*model.Turn {
	// A message sent from here joins the list before the transcript has it.
	turns := d.Turns
	if len(a.unsentTurns) > 0 {
		kept := make([]*model.Turn, 0, len(turns))
		for _, t := range turns {
			// A turn that gained work after the rollback (the native session
			// continued elsewhere) is no longer just a refused message.
			if a.unsentTurns[unsentTurn(d.Session.Key, turnStableKey(t))] && writerRefused(t) {
				continue
			}
			kept = append(kept, t)
		}
		turns = kept
	}
	if e, ok := a.echo[d.Session.Key]; ok {
		turns = append(append([]*model.Turn(nil), turns...), echoTurn(e))
	}
	return turns
}

func turnKey(t *model.Turn, i int) any {
	// Key comes from the transcript (turn id, or its durable ordinal), so it
	// survives paging; the row's index would shift when older turns arrive.
	if t.Key != "" {
		return t.Key
	}
	if t.ID != "" {
		return t.ID
	}
	return i
}

// firstTurnID names the turn at the top of a transcript, so a page of older
// events can tell whether it added a row above or only lengthened the one
// already there.
func firstTurnID(d *model.Detail) string {
	if d == nil || len(d.Turns) == 0 {
		return ""
	}
	return d.Turns[0].ID
}

const conversationWidth = 900

func (a *App) conversationSidePadding() float32 {
	if a.hasSidePane() {
		return 12
	}
	if a.theme == paperPalette {
		return 24
	}
	return 44
}

// conversationListGap is the base spacing between rows; the row wrapper adds
// top padding to reach the larger gap normal turns keep. Queued rows sit
// closer together and closer to the turn they follow than turns do to one
// another, while a normal row keeps its full separation from whatever follows.
const (
	conversationListGap     = 5
	conversationTurnGap     = 26
	conversationTurnToQueue = 9
)

// backToBottomMark is the floating button that returns the list to its end.
var backToBottomMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" d="M12 5v14M5.5 12.5 12 19l6.5-6.5"/>
</svg>`))

// The back-to-bottom button lives in the list's right gutter, clear of the
// scrollbar track and centered in the 44pt reading margin. Narrower side
// padding (file pane, result review, paper) widens that gutter so the button
// never covers row content or its action buttons.
const (
	conversationBackButtonSize   = 24
	conversationBackButtonRight  = 16
	conversationBackButtonBottom = 10
	conversationControlGutter    = conversationBackButtonRight + conversationBackButtonSize + 4
)

// rowTopInset is the extra top padding that turns the list's base gap into the
// spacing the row at i wants from the row above it.
func rowTopInset(i int, isQueued func(int) bool) float32 {
	if i == 0 {
		return 0
	}
	prevQueued := isQueued != nil && isQueued(i-1)
	curQueued := isQueued != nil && isQueued(i)
	gap := float32(conversationTurnGap)
	if curQueued {
		if prevQueued {
			gap = conversationListGap
		} else {
			gap = conversationTurnToQueue
		}
	}
	return gap - conversationListGap
}

// conversationFreeGutter is the space between the row column's right edge and
// the pane's right edge: the side padding, or the centering margin of the
// conversation column when the pane is wider than it.
func (a *App) conversationFreeGutter(c *ui.Context, side float32) float32 {
	if side >= conversationControlGutter {
		return side
	}
	pane := a.mainPaneWidth(c)
	if content := pane - 2*side; content > a.chatWidth() {
		return (pane - a.chatWidth()) / 2
	}
	return side
}

// When the toolbox cannot fit beside the text, keep its strip outside
// the scrolling list. List padding alone scrolls away with the first turn.
func (a *App) conversationTopPadding(c *ui.Context, floating bool) (fixed, inset float32) {
	if !floating {
		return 0, 18
	}
	if a.conversationFreeGutter(c, a.conversationSidePadding()) >= 130 {
		return 0, 43
	}
	return 38, 5
}

func (a *App) conversationList(c *ui.Context, feedKey string, count int, key func(int) any, isQueued func(int) bool, row func(int)) {
	a.chatOwner = feedKey
	a.chat.Key = key
	// Pin the measured end directly. Streaming text and media can resize
	// the last row again before a follow animation has settled.
	a.chat.FollowAnimation = nil
	if a.scrollToLast {
		// Opening a session starts at its newest message, not at the top of
		// its last turn: a long reply should show its end.
		a.chat.FollowEnd = true
		a.chat.ScrollToEnd()
		a.scrollToLast = false
	}

	floating := !a.toolbox.docked && a.detail != nil && feedKey == a.detail.Session.Key && !a.isReadingPaper() && a.reviews.overview.NativeID == ""
	fixed, top := a.conversationTopPadding(c, floating)
	a.toolbox.reserved = fixed
	transcript := ui.Column(c).Grow(1)
	if a.theme == paperPalette {
		colors := a.colors(c)
		transcript.LinearGradient(ui.LinearGradient{Angle: 158, Stops: []ui.GradientStop{
			{Color: colors.deskTop, At: 0}, {Color: colors.deskMiddle, At: 0.48}, {Color: colors.deskBottom, At: 1},
		}})
	}
	// With the composer below it, the list leaves only a thin strip at the
	// bottom (the composer adds its own top pad); focused reading has no
	// composer and keeps the page's reading margin.
	bottom := float32(22)
	if a.detail != nil && !a.isReadingPaper() && !completionOnly(a.detail.Session) {
		bottom = 4
	}
	side := a.conversationSidePadding()
	right := side
	if a.conversationFreeGutter(c, side) < conversationControlGutter {
		right = conversationControlGutter
	}
	transcript.Children(func() {
		if fixed > 0 {
			ui.Box(c).Height(fixed).Shrink(0)
		}
		a.beginPaperList(c, count, key, feedKey)
		list := ui.List(c, a.chat, count, func(i int) {
			a.paper.row = paperRow(key(i))
			ui.Column(c).FillWidth().Padding(rowTopInset(i, isQueued), 0, 0, 0).Children(func() {
				row(i)
			})
			if a.paper.jump != "" && a.paper.jump == a.selected && a.paper.marks.Places[a.selected].Row == a.paper.row {
				// A folded preview may omit the marked paragraph.
				if feedKey != "" && a.detail != nil && i < len(a.detail.Turns) {
					turn := a.detail.Turns[i]
					if turn.Summary && a.turnLoadError(a.detail, turn) == "" && a.conversationFeed != nil && a.conversationFeed.summaryMode {
						turn.Open = true
						a.loadSummaryTurn(feedKey, turn)
						return
					}
				}
				a.paper.jump = ""
				c.Toast("已到书签所在轮次，原段落未显示")
			}
		}).Grow(1).Padding(top, right, bottom, side).Gap(conversationListGap)
		if count == 0 {
			list.Children(func() {
				ui.Text(c, "这个会话还没有事件").FontSize(12).TextColor(c.Theme().TextMuted)
			})
		}
		// Reading up to the top of the pane loads the next page by itself. The
		// note floats over the first rows instead of taking their place: a page
		// loading in must not move the rows being read.
		if feed := a.conversationFeed; feed != nil && feed.key == feedKey {
			switch {
			case (feed.loading || feed.paging) && feed.earlierAvailable():
				ui.Row(c).Absolute().Top(8).Left(0).Right(0).Justify(ui.Center).
					IgnoreInput(true).Children(func() {
					ui.Row(c).Gap(6).AlignItems(ui.Center).Padding(4, 10).Radius(999).
						Background(c.Theme().Surface).Border(1, c.Theme().Border).Children(func() {
						ui.Spinner(c).Size(11, 11).TextColor(c.Theme().TextMuted)
						ui.Text(c, "正在加载更早的消息").FontSize(10.5).TextColor(c.Theme().TextMuted)
					})
				})
			case feed.loadError != "":
				ui.Row(c).Absolute().Top(8).Left(0).Right(0).Justify(ui.Center).Children(func() {
					if ui.Button(c, "重试加载历史消息").Clicked() {
						a.loadEarlier(a.src.(windowFollower), feed)
					}
				})
			}
		}
		// Scrolling up leaves the list at the line the user is reading; this
		// brings it back to the newest one without hunting for the end. The
		// list itself knows whether it showed its end last frame, so the
		// button appears exactly when there is somewhere to go back to. It is
		// a child of the list (out of the flow) so the wheel over it reaches
		// the list instead of dropping on a sibling overlay.
		if !a.chat.AtEnd() && !a.scrollToLast {
			list.Children(func() {
				btn := ui.ButtonBase(c).Role(ui.RoleButton).Label("回到底部").Tooltip("回到底部").
					Absolute().Bottom(conversationBackButtonBottom).Right(conversationBackButtonRight).
					Size(conversationBackButtonSize, conversationBackButtonSize).Radius(conversationBackButtonSize/2).
					Background(c.Theme().Surface).Border(1, c.Theme().Border)
				if btn.Hovered() {
					btn.Background(c.Theme().SurfaceHover)
				}
				btn.Children(func() {
					ui.Icon(c, backToBottomMark).Size(13, 13).TextColor(c.Theme().Text)
				})
				if btn.Clicked() {
					a.chat.FollowEnd = true
					a.chat.ScrollToEnd()
				}
			})
		}
		a.turnNavigator(c, count)
		if floating {
			a.toolboxButton(c)
		}
	})
}

// navTicks caps the navigator's marks: a conversation longer than this maps
// several turns to one tick rather than drawing a strip taller than the pane.
const navTicks = 60

// turnNavigator is the strip of ticks at the conversation's right edge while
// the reader is scrolled up, as the reference client draws it: one tick per
// turn, the visible one lit, a click jumps to that turn.
func (a *App) turnNavigator(c *ui.Context, count int) {
	if count < 4 || a.chat.AtEnd() || a.scrollToLast {
		return
	}
	tm := c.Theme()
	first, _ := a.chat.Visible()
	step := 1
	if count > navTicks {
		step = (count + navTicks - 1) / navTicks
	}
	ui.Column(c).Absolute().Right(8).Top(0).Bottom(conversationControlGutter).
		Justify(ui.Center).AlignItems(ui.End).Gap(1).Children(func() {
		for j := 0; j*step < count; j++ {
			c.Key("nav#" + fmt.Sprint(j))
			row := j * step
			current := first >= row && first < row+step
			tick := ui.Row(c).Padding(2, 4).Radius(3)
			if tick.Hovered() {
				tick.Background(tint(tm.Text, 0.06))
			}
			tick.Children(func() {
				width := float32(9)
				color := tint(tm.Text, 0.16)
				if current {
					width, color = 15, tint(tm.Text, 0.55)
				}
				ui.Row(c).Width(width).Height(2).Radius(1).Background(color)
			})
			if tick.Clicked() {
				a.chat.FollowEnd = false
				a.chat.ScrollTo(row, ui.Start)
			}
		}
	})
}

// echoTurn is a message the composer just sent, drawn as a turn of its own so
// the conversation shows it before the machine's transcript does. The block is
// streaming, which is also what marks it as still on its way.
func echoTurn(e echoMessage) *model.Turn {
	state := "发送中…"
	switch {
	case e.Steered:
		state = "已加入当前 turn"
	case e.Accepted:
		state = "已接受"
	case e.Unknown:
		state = "发送结果未知"
	}
	key := ""
	if e.TurnID != "" && !e.Steered {
		key = "id:" + e.TurnID
	} else if e.RequestID != "" {
		key = pendingLocalPrefix + e.RequestID
	}
	return &model.Turn{
		Key:     key,
		Started: e.At,
		Blocks: []*model.Block{{
			Kind: model.BlockUser, Time: e.At, Text: engine.MessageWithImages(e.Text, e.Images), Streaming: true, SendState: state,
		}},
	}
}

// forkPoints is where a branch starts for each message. An agent reply keeps
// its own native message, so the branch holds exactly what led to it. A prompt
// keeps what came before it: the branch replaces that message with what the
// user types next instead of sending the same text twice.
func forkPoints(d *model.Detail) map[*model.Block]turnview.ForkAction {
	return turnview.ForkActions(d.Session.Engine, d.Turns, d.Session.Status == "in_progress")
}

type transcriptView struct {
	turn             *model.Turn
	detail           *model.Detail
	md               *markdown.Options
	branches         map[*model.Block]turnview.ForkAction
	paperPromptWidth bool
}

// runningGrace keeps a turn folded-open briefly after the session stops
// working. The list row and the detail arrive in separate pushes, so a turn
// that ends between two frames would otherwise flip closed and open again.
const runningGrace = 300 * time.Millisecond

// liveTurnState is a session's running turn. turn is the turn's stable key, so
// an entering turn takes effect at once while the one it replaced cannot keep
// the fold by an accidental index match.
type liveTurnState struct {
	turn  string
	live  bool
	until time.Time
}

// observeLiveTurn records the running turn from a freshly built detail. A turn
// starts at once; it stops after runningGrace so a boundary frame does not
// flip the fold.
func (a *App) observeLiveTurn(d *model.Detail) {
	if d == nil {
		return
	}
	key := d.Session.Key
	if len(d.Turns) == 0 {
		delete(a.liveTurns, key)
		return
	}
	last := d.Turns[len(d.Turns)-1]
	id := turnStableKey(last)
	running := d.Session.Status == "in_progress" && last.Status != "failed" && last.Status != "incomplete"
	state := a.liveTurns[key]
	if running {
		if state == nil || state.turn != id || !state.live {
			a.liveTurns[key] = &liveTurnState{turn: id, live: true}
		}
		return
	}
	if state != nil && state.live && state.turn == id {
		state.live = false
		state.until = time.Now().Add(runningGrace)
		a.foldAfter(key, state, runningGrace)
	}
}

// foldAfter asks for one frame when the grace ends, so the turn folds even if
// nothing else changes.
func (a *App) foldAfter(key string, state *liveTurnState, after time.Duration) {
	if a.win == nil {
		return
	}
	time.AfterFunc(after, func() {
		a.onMain(func() {
			if a.liveTurns[key] != state || state.live {
				return
			}
			a.win.Invalidate()
		})
	})
}

// turnRunning keeps a live turn open. The recorded live turn decides, not the
// transcript: between one tool call's result and the next the turn's last
// block is a finished reply, so a transcript-only check folds work still in
// progress. Only the newest turn can be live; an earlier turn has handed over.
func (a *App) turnRunning(t *model.Turn, d *model.Detail) bool {
	if d == nil || len(d.Turns) == 0 || d.Turns[len(d.Turns)-1] != t {
		return false
	}
	if t.Status == "failed" || t.Status == "incomplete" {
		return false
	}
	state := a.liveTurns[d.Session.Key]
	if state == nil {
		// A detail built outside the live path (tests, cached snapshots) still
		// answers from the session it carries.
		return d.Session.Status == "in_progress" && turnStableKey(t) != ""
	}
	if state.turn != turnStableKey(t) {
		return false
	}
	return state.live || time.Now().Before(state.until)
}
