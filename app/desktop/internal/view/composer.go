package view

import (
	"fmt"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

// composerPanel is the floating card both composers are drawn in — the one in
// a conversation and the one on the new-chat page — so starting a conversation
// and continuing one look like the same input.
func composerPanel(c *ui.Context) ui.Element {
	t := c.Theme()
	return ui.Column(c).FillWidth().AlignSelf(ui.Center).
		Padding(13, 14, 12, 14).Gap(8).
		Radius(20).Background(t.Surface).Border(1, t.Border)
}

// sidebarShownFor mirrors frame.go's sidebarHidden for the width the window is
// being laid out at: a collapsed sidebar, a narrow window making room for the
// file pane, and a narrow paper window all give the whole width to the main
// pane. Composer sizing has to read the same rule — checking only the manual
// collapse subtracted the sidebar a second time once the file pane opened.
func (a *App) sidebarShownFor(width float32) bool {
	if a.settings != nil {
		return true
	}
	if a.sidebarCollapsed {
		return false
	}
	if a.filePane != nil && !a.resultReviewOpen() && width-a.sidebarWidth < 680 {
		return false
	}
	if a.theme == paperPalette && width < 880 && !a.paperSidebarOpen {
		return false
	}
	return true
}

// mainPaneWidth is the width frame.go gives the page beside the sidebar, with
// the file pane's split already taken out. Both the session composer and the
// new-conversation card size themselves from it.
func (a *App) mainPaneWidth(c *ui.Context) float32 {
	width, _ := c.Size()
	if a.sidebarShownFor(width) {
		width -= a.sidebarWidth
	}
	if a.filePane != nil && !a.resultReviewOpen() {
		width *= a.fileSplit / 100
	}
	return max(width, 0)
}

// composerPaneWidth is the width of the column the composer is drawn in: the
// pane beside the sidebar, narrowed by the file pane's split and, in result
// review, by the 40% the conversation column gets there. An ordinary turn
// result — a side column or a drawer — is drawn by conversationWithResults
// inside the message area, and frame.go draws the composer after that area,
// so the result takes nothing from the card's column.
func (a *App) composerPaneWidth(c *ui.Context) float32 {
	pane := a.mainPaneWidth(c)
	if a.resultReviewOpen() {
		// Result review builds the row itself, with the composer inside the
		// conversation column, not in the whole main pane.
		return min(pane*0.40, conversationWidth)
	}
	return min(pane, conversationWidth)
}

// composerNarrowLimit is the column width below which a single row can no
// longer hold all three selector labels beside stop/send: the Agent, Model and
// Thinking triggers need about 350pt together, and the buttons and gaps add
// another 76pt, so anything under roughly 455pt squeezes the agent's name out
// of its trigger. Ordinary 760×520 keeps its 460pt pane on the existing bar;
// narrower columns — a result review at 184pt or 296pt, a file split — get the
// wrapped card instead, where every label keeps its text.
const composerNarrowLimit = 455

func (a *App) composerNarrow(c *ui.Context) bool {
	return a.composerPaneWidth(c) < composerNarrowLimit
}

// composerPanelNarrow is the card for that narrowest column: the same edge and
// fill as composerPanel, but a 10pt inset instead of 14, which is the few
// points the selectors need to keep a readable line. Every other pane keeps
// the standard card.
func composerPanelNarrow(c *ui.Context) ui.Element {
	t := c.Theme()
	return ui.Column(c).FillWidth().AlignSelf(ui.Center).
		Padding(10, 10, 10, 10).Gap(6).
		Radius(16).Background(t.Surface).Border(1, t.Border)
}

// composerInnerWidth is the width the card's content gets, so the action bar
// can tell whether its controls still fit beside the attachments.
func (a *App) composerInnerWidth(c *ui.Context, pad float32) float32 {
	// The card's horizontal padding is 14 on each side.
	return a.composerPaneWidth(c) - 2*pad - 28
}

// composerPlaceholder names the agent the message will go to, when the catalog
// knows it.
func (a *App) composerPlaceholder(engineID string) string {
	if info, ok := a.engineInfo(engineID); ok && info.Name != "" {
		return "向 " + info.Name + " 提问…"
	}
	return "输入消息…"
}

// composerInput is the text field inside a composer card: no border or fill of
// its own, because the card around it carries both. maxLines caps how far it
// grows before the field scrolls; the narrow card grows less so the action row
// keeps its place in a short window.
func (a *App) composerInput(c *ui.Context, draft *string, engineID string, maxLines int) ui.Element {
	return ui.TextArea(c, draft).Lines(1, maxLines).FillWidth().
		MinHeight(38).Padding(6, 6).Background(c.Theme().Surface).Border(0, c.Theme().Surface).
		Placeholder(a.composerPlaceholder(engineID))
}

func (a *App) composer(c *ui.Context) {
	t := c.Theme()
	s := a.detail.Session
	sending := a.sending[s.Key]
	inflight := a.inflight[s.Key]
	running := sending || s.Active
	reconnecting := a.conversationFeed != nil && a.conversationFeed.key == s.Key && a.conversationFeed.idle

	pad := a.conversationSidePadding()
	pane := a.composerPaneWidth(c)
	// A narrow pane spends its few spare points on the controls instead of on
	// margin: 14pt at the sides keeps them usable in a 760×520 window. Wider
	// panes keep the reading column's margin, so the card still lines up with
	// the messages above it.
	if pane < 620 {
		pad = 14
	}
	// The narrowest column — result review beside a 300pt sidebar — gives the
	// card 8pt of margin so its tighter inset still leaves the selectors a
	// readable line.
	narrow := a.composerNarrow(c)
	if narrow {
		pad = 8
	}
	// The card's action bar stacks once its controls no longer fit beside the
	// attachments, so nothing is clipped in a 760×520 window.
	stacked := !narrow && a.composerInnerWidth(c, pad) < 560
	ui.Column(c).Padding(6, pad, 20, pad).Children(func() {
		if a.reviews.overview.NativeID == "" && a.reviews.create != nil {
			a.linkedCreateFormView(c)
			return
		}
		a.agentActions(c)
		// One floating card holds the text and its actions, as the desktop
		// clients do: the input has no look of its own, and the border is the
		// card's. Its fill is the pane's own white, so the card reads by its
		// edge and its lift rather than by a tint.
		// Only one card is built: the narrow column gets the tighter inset,
		// every other pane the standard one.
		var panel ui.Element
		if narrow {
			panel = composerPanelNarrow(c).MaxWidth(conversationWidth)
		} else {
			panel = composerPanel(c).MaxWidth(conversationWidth)
		}
		panel.Children(func() {
			preparing := a.reviews.key == s.Key
			a.reviewForm(c, s)
			if !preparing {
				a.annotationSummary(c, inflight)
			}
			if len(a.attachments) > 0 {
				// The narrow card keeps its attachments on one height-capped,
				// sideways-scrolling line: a stack of thumbnails would
				// otherwise push the action row out of a short window.
				if narrow {
					a.attachmentRowCompact(c)
				} else {
					a.attachmentRow(c)
				}
			}
			if a.sendErr != "" {
				ui.Text(c, a.sendErr).FontSize(11.5).TextColor(t.Danger).MaxLines(2).
					Tooltip(a.sendErr)
			}
			if !preparing {
				switch {
				case a.stopping[s.Key]:
					ui.Text(c, "正在停止…").FontSize(10.5).TextColor(t.TextMuted)
				case reconnecting:
					ui.Text(c, "实时连接重试中…").FontSize(10.5).TextColor(t.TextMuted)
				}
			}

			// Typing stays possible while a send is on its way: the request
			// may wait for another process, and the next message can be
			// written in the meantime. Only the send action waits.
			targetCLI := s.Engine
			if preparing {
				targetCLI = a.reviews.engine
			}
			skills, agentName := a.engineSkills(targetCLI)
			// A review form is a different composer; the conversation's window
			// commands only apply to the conversation itself.
			var commands []slashItem
			if !preparing {
				commands = a.conversationSlashCommands()
			}
			items := slashItems(commands, skills)
			// The narrow card lets the draft grow three lines and then scrolls
			// inside the field, so a long message cannot take the message area
			// or the action row with it.
			maxLines := 7
			if narrow {
				maxLines = 3
			}
			ta := a.composerInput(c, &a.draft, targetCLI, maxLines).
				Tooltip("Enter 发送 · Shift+Enter 换行 · Ctrl+Enter 并入当前 turn · / 唤起指令与技能 · ⌘V 粘贴图片")
			ta = ta.OnPaste(a.takePaste)
			c.OnShortcut(ui.Cmd, ui.KeyV, func() {
				a.takePaste("")
			})
			// Typing and clicking inside the input are not key events; the frame
			// compares the draft and the caret with what history put there.
			if from, to := ta.TextSelection(); true {
				a.settleHistory(s.Key, from, to)
			}
			ta = ta.OnTextKey(func(k ui.TextKey) bool {
				if !preparing && a.slashKey(k, items, &a.draft) {
					return true
				}
				if k.Key == ui.KeyEnter && (k.Mods == 0 || k.Mods == ui.Ctrl) {
					// A complete window command runs here instead of being sent
					// to the agent. Ctrl+Enter stays a send: steering a command
					// into a running turn is not what it means.
					if k.Mods == 0 {
						// Only a command that leads the message runs here; one
						// written after other words is ordinary text.
						if command, args, ok := slashCommandAt(commands, k.Text()); ok {
							k.SetText("")
							a.draft = ""
							a.slash = slashState{}
							a.invalidate()
							command.run(args)
							return true
						}
					}
					// Ctrl+Enter sends the message and steers it into the
					// running turn. Keep the text when the send cannot start
					// (another request is still on its way), so the keystroke
					// never silently loses a message.
					text := k.Text()
					if a.sendWith(text, k.Mods == ui.Ctrl) && !preparing {
						k.SetText("")
					}
					return true
				}
				// Moving the caret is a decision to edit rather than browse:
				// the arrows go back to line navigation, and the composer
				// stays in edit mode until it is fresh again.
				switch k.Key {
				case ui.KeyLeft, ui.KeyRight, ui.KeyHome, ui.KeyEnd, ui.KeyPageUp, ui.KeyPageDown:
					a.endHistory(a.selected)
				}
				// Up and Down recall earlier messages, as the CLI composers do,
				// but only while the input is fresh and untouched. Once someone
				// has typed or moved the caret, the arrows move the caret;
				// replacing a draft they are writing is never what they meant.
				// Browsing itself keeps working through multi-line prompts.
				if k.Mods == 0 {
					switch k.Key {
					case ui.KeyUp:
						if a.browsingHistory(a.selected) || a.canBrowseHistory(a.selected) {
							if text, ok := a.recallPrompt(a.selected, k.Text(), -1); ok {
								k.SetText(text)
								return true
							}
						}
					case ui.KeyDown:
						if a.browsingHistory(a.selected) {
							if text, ok := a.recallPrompt(a.selected, k.Text(), 1); ok {
								k.SetText(text)
								return true
							}
						}
					}
				}
				return false
			})
			ta = a.applySlashCaret(ta)
			// The command menu completes a command at the start of the draft;
			// a review form is a different composer, so it has none.
			if !preparing {
				a.slashMenu(c, ta, agentName, items, &a.draft)
				a.quotaMenu(c, ta, targetCLI)
				a.watchPanel(c, ta)
			}

			hasDraft := strings.TrimSpace(a.draft) != "" || !preparing && (len(a.quotes) > 0 || len(a.attachments) > 0)
			canSend := !inflight && hasDraft
			if preparing {
				canSend = !inflight && a.reviews.form != nil && !a.reviews.busy && (hasDraft || a.reviews.launch != nil)
			}
			stopping := !preparing && running
			attachmentActions := func() {
				a.attachButton(c)
				a.pasteImageButton(c)
				if !preparing {
					a.conversationActions(c, s)
				}
			}
			controls := func() {
				if a.receipt != "" {
					ui.Text(c, a.receipt).FontSize(10).TextColor(t.TextMuted).SingleLine().MaxWidth(120).Tooltip(a.receipt)
				}
				a.reviewCLI(c, s)
				if preparing {
					a.reviewSettings(c)
				} else {
					a.modelChip(c)
					a.effortChip(c)
				}
			}
			// The send action stays pinned at the right; the pickers shrink
			// within whatever room is left instead of pushing it out.
			var action func()
			if preparing {
				label := "创建并发送"
				if a.reviews.launch != nil {
					label = "重试启动"
				}
				action = func() {
					if ui.PrimaryButton(c, label).Disabled(!canSend).Clicked() {
						a.send(a.draft)
					}
				}
			} else if hasDraft || !stopping {
				action = func() { a.sendButton(c, canSend) }
			}
			// Stopping and sending both belong at the right edge; while a turn
			// runs with a draft queued they sit side by side.
			actions := func() {
				if stopping {
					a.stopButton(c, s.Key)
				}
				if action != nil {
					action()
				}
			}
			actionBar := func(grow bool) {
				// One line of pickers: when the room runs out the chips shorten
				// rather than wrap, so the action never lands on a line of its
				// own. Only a wide pane may wrap, where there is room to spare.
				pickers := ui.Row(c).Shrink(1).MinWidth(0).Gap(8).AlignItems(ui.Center)
				if grow {
					pickers.Grow(1)
				} else {
					pickers.Wrap()
				}
				pickers.Children(controls)
				if stopping || action != nil {
					actions()
				}
			}
			row := func() ui.Element { return ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).MinHeight(32) }
			switch {
			case narrow:
				// The narrowest card stacks every group instead of squeezing
				// them together: attachments and conversation actions wrap,
				// each selector gets a line it can wrap on, and stop/send keep
				// the last row at the right edge. Nothing is hidden and nothing
				// is drawn over anything else.
				row().Wrap().Children(attachmentActions)
				row().Wrap().Children(controls)
				row().Children(func() {
					ui.Spacer(c)
					actions()
				})
			case stacked:
				row().Children(attachmentActions)
				row().Children(func() { actionBar(true) })
			default:
				// Wide panes keep the pickers by the send button at the right,
				// as the message column does.
				row().Children(func() {
					attachmentActions()
					ui.Spacer(c)
					actionBar(false)
				})
			}
		})
		// Files dropped on the composer join the attachments, just as the
		// window-level drop does; this keeps the drop inside the conversation
		// area working even when another element takes the drag first.
		if files := panel.DroppedFiles(); len(files) > 0 {
			a.addAttachments(files)
		}
	})
}

// attachButton opens the file picker; dropping and pasting work too.
func (a *App) attachButton(c *ui.Context) {
	t := c.Theme()
	btn := ui.Row(c).Width(26).Height(26).Radius(13).
		Justify(ui.Center).AlignItems(ui.Center).
		Tooltip("添加附件：选择文件、拖入窗口或粘贴")
	if btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		color := t.TextMuted
		if btn.Hovered() {
			color = t.Text
		}
		ui.Icon(c, plusMark).Size(14, 14).TextColor(color)
	})
	if btn.Clicked() {
		a.pickAttachments()
	}
}

// stopButton stays available while the user writes a follow-up.
func (a *App) stopButton(c *ui.Context, key string) {
	t := c.Theme()
	busy := a.stopping[key]
	btn := ui.Row(c).Width(30).Height(30).Radius(15).
		Justify(ui.Center).AlignItems(ui.Center).Background(t.SurfaceHover).
		Role(ui.RoleButton).Label("停止本轮").Tooltip("停止本轮，保留排队消息")
	if btn.Hovered() && !busy {
		btn.Background(t.Border)
	}
	btn.Children(func() {
		if busy {
			ui.Spinner(c).Size(12, 12)
			return
		}
		ui.Icon(c, stopMark).Size(11, 11).TextColor(t.Text)
	})
	if !busy && btn.Clicked() {
		a.stopTurn()
	}
}

// sendButton is the round arrow at the composer's right. It is the only
// control that waits while a request is on its way.
func (a *App) sendButton(c *ui.Context, canSend bool) {
	t := c.Theme()
	bg, fg := t.SurfaceHover, t.TextMuted
	if canSend {
		// The send action is ink on paper, not another accent: the window's
		// actions are told apart by weight, not by a second color.
		bg, fg = t.Text, t.Background
	}
	btn := ui.Row(c).Width(30).Height(30).Radius(15).
		Justify(ui.Center).AlignItems(ui.Center).
		Background(bg).Role(ui.RoleButton).Label("发送").Tooltip("发送")
	if canSend && btn.Hovered() {
		btn.Background(t.Text.Mix(t.Background, 0.18))
	}
	btn.Children(func() {
		ui.Icon(c, arrowUpMark).Size(13, 13).TextColor(fg)
	})
	if canSend && btn.Clicked() {
		a.send(a.draft)
	}
}

// modelChip shows the model the next turn uses; its panel can be searched, as
// a model list is long and its names are typed more often than browsed.
func (a *App) modelChip(c *ui.Context) {
	model := a.modelChoice
	if model == "" {
		model = "默认"
	}
	label := model
	if model == "默认" {
		// The model and effort chips sit side by side; naming the field keeps
		// their two defaults from looking alike.
		label = "模型 · 默认"
	}
	options := make([]pickOption, 0, len(a.modelOptions()))
	for _, opt := range a.modelOptions() {
		options = append(options, pickOption{label: opt, value: opt, checked: opt == model})
	}
	a.pickChip(c, "model", label, "选择模型", pickSpec{
		search: true, placeholder: "搜索模型", large: true,
		min: 180, max: 320, triggerMax: 170,
		sections: []pickSection{{options: options}},
	}, func(v string) { a.modelChoice = v })
}

// effortChip is the reasoning effort's own control, next to the model's: the
// current level is visible (or "推理强度" until one is chosen), and its panel
// lists the levels the session's engine accepts. It has no counterpart on an
// engine that does not reason.
func (a *App) effortChip(c *ui.Context) {
	options := a.effortOptions()
	if len(options) <= 1 {
		return
	}
	effort := a.effortChoice
	if effort == "" {
		effort = "默认"
	}
	short := "默认"
	if effort != "默认" {
		short = effortLabel(effort)
	}
	// A chosen level needs no field name; only the default does, so it is not
	// mistaken for the model's default beside it.
	label := short
	if short == "默认" {
		label = "推理 · 默认"
	}
	opts := make([]pickOption, 0, len(options))
	for _, opt := range options {
		opts = append(opts, pickOption{
			label: effortLabel(opt), value: opt, checked: opt == effort,
		})
	}
	a.pickChip(c, "effort", label, "推理强度："+short, pickSpec{
		large: true, min: 96, max: 180, triggerMax: 120,
		sections: []pickSection{{options: opts}},
	}, func(v string) { a.effortChoice = v })
}

// queuedRow is one message waiting behind the running turn: it can move into
// that turn, go back to the composer for editing, or be deleted. Several
// messages can wait at once, and each row acts on its own message.
func (a *App) queuedRow(c *ui.Context, p pendingSend) {
	t := c.Theme()
	text := p.Text
	if text == "" && len(p.Quotes) > 0 {
		text = p.Quotes[0].Comment
		if text == "" {
			text = p.Quotes[0].Text
		}
	}
	label := oneLine(text, 60)
	if label == "" {
		label = fmt.Sprintf("附件 · %d", len(p.Attachments))
	}
	status := "已排队"
	if p.awaitingReceipt() {
		status = "正在发送…"
	}
	ui.Row(c).FillWidth().MaxWidth(conversationWidth).AlignSelf(ui.Center).Height(34).
		Gap(6).AlignItems(ui.Center).Padding(0, 10).Radius(7).
		Background(t.Surface).Children(func() {
		ui.Text(c, status).FontSize(10).FontWeight(600).TextColor(t.TextMuted)
		ui.Text(c, label).FontSize(11).SingleLine().Grow(1).Tooltip(text)
		if p.TurnID == "" || p.awaitingReceipt() {
			return
		}
		if a.steering == p.TurnID || a.pendingBusy == p.TurnID {
			ui.Text(c, "处理中…").FontSize(10).TextColor(t.TextMuted)
			return
		}
		if !p.Uneditable {
			a.queueIcon(c, pencilMark, "取回编辑", t.TextMuted, func() { a.editPending(p) })
		}
		a.queueIcon(c, trashMark, "删除", t.Danger, func() { a.confirmDeletePending(p) })
		a.steerButton(c, p)
	})
}

// queueIcon is one of a queued message's small icon actions.
func (a *App) queueIcon(c *ui.Context, mark *ui.SVG, tip string, color ui.Color, run func()) {
	el := ui.Row(c).AlignItems(ui.Center).Justify(ui.Center).
		Padding(3, 4).Radius(5).Tooltip(tip)
	if el.Hovered() {
		el.Background(c.Theme().SurfaceHover)
	}
	el.Children(func() {
		ui.Icon(c, mark).Size(11, 11).TextColor(color)
	})
	if el.Clicked() {
		run()
	}
}

// steerButton moves the message into the running turn. A message that belongs
// to its own turn — a picture, or a model or effort change — cannot join the
// process already running, so its button says why instead of failing.
func (a *App) steerButton(c *ui.Context, p pendingSend) {
	t := c.Theme()
	if !p.Steerable {
		reason := p.SteerReason
		if reason == "" {
			reason = "这条消息需要单独一轮"
		}
		ui.Text(c, "需单独一轮").FontSize(10).FontWeight(600).TextColor(t.TextMuted).
			Padding(2, 6).Radius(5).Background(t.SurfaceHover).
			Tooltip(reason + "；本轮结束后会自动运行")
		return
	}
	// An engine that only queues input never joins the running turn, so
	// its queued rows must not look like they can.
	if s, ok := a.session(p.Key); ok && !engineSteers(s.Engine) {
		ui.Text(c, "不支持中途插入").FontSize(10).FontWeight(600).TextColor(t.TextMuted).
			Padding(2, 6).Radius(5).Background(t.SurfaceHover).
			Tooltip("这个 agent 不能在 turn 运行中接收消息；本轮结束后会自动运行")
		return
	}
	btn := ui.Text(c, "steer").FontSize(10).FontWeight(600).TextColor(t.Text).
		Padding(2, 6).Radius(5).Background(tint(t.Text, 0.07)).
		Tooltip("把这条消息加入正在运行的 turn")
	if btn.Hovered() {
		btn.Background(tint(t.Text, 0.12))
	}
	if btn.Clicked() {
		a.steerPending(p)
	}
}

// modelOptions is this session's engine's catalog: a CLI accepts its own
// models only, so another CLI's names would turn a choice into a failed send.
// The session's current model stays in the list while the catalog is being
// read, and "默认" asks the CLI to pick.
func (a *App) modelOptions() []string {
	options := []string{"默认"}
	if a.detail != nil {
		if info, ok := a.engineInfo(a.detail.Session.Engine); ok {
			for _, model := range info.Models {
				if model != "" && !contains(options, model) {
					options = append(options, model)
				}
			}
		}
	}
	for _, model := range []string{a.sessionModel, a.modelChoice} {
		if model != "" && model != "默认" && !contains(options, model) {
			options = append(options, model)
		}
	}
	return options
}

// effortOptions is the unified scale limited to what this session's engine
// accepts: codex has no off or max, for instance, and offering a level the
// engine refuses would turn a choice into a failed send.
func (a *App) effortOptions() []string {
	accepted := engine.Efforts
	if a.detail != nil {
		if d, err := engine.Lookup(a.detail.Session.Engine); err == nil {
			accepted = d.Capabilities().Efforts
		}
	}
	options := []string{"默认"}
	for _, level := range engine.Efforts {
		if contains(accepted, level) {
			options = append(options, level)
		}
	}
	if a.effortChoice != "" && a.effortChoice != "默认" && !contains(options, a.effortChoice) {
		options = append(options, a.effortChoice)
	}
	return options
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
