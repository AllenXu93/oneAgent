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
		Padding(13, 15, 12, 13).Gap(8).
		Radius(20).Background(t.Surface).Border(1, t.Border)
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
// its own, because the card around it carries both.
func (a *App) composerInput(c *ui.Context, draft *string, engineID string) ui.Element {
	return ui.TextArea(c, draft).Lines(1, 7).FillWidth().
		MinHeight(0).Padding(4, 4).Background(c.Theme().Surface).Border(0, c.Theme().Surface).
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
	narrow := a.resultReviewOpen()
	if a.filePane != nil && !narrow {
		width, _ := c.Size()
		if width-a.sidebarWidth >= 680 {
			width -= a.sidebarWidth
		}
		narrow = width*a.fileSplit/100 < 570
	}
	ui.Column(c).Padding(12, pad, 20, pad).Children(func() {
		if a.reviews.overview.NativeID == "" && a.reviews.create != nil {
			a.linkedCreateFormView(c)
			return
		}
		a.agentActions(c)
		// One floating card holds the text and its actions, as the desktop
		// clients do: the input has no look of its own, and the border is the
		// card's. Its fill is the pane's own white, so the card reads by its
		// edge and its lift rather than by a tint.
		panel := composerPanel(c).MaxWidth(conversationWidth)
		panel.Children(func() {
			preparing := a.reviews.key == s.Key
			for _, p := range a.pendings(s.Key) {
				a.queuedRow(c, p)
			}
			a.reviewForm(c, s)
			if !preparing {
				a.annotationSummary(c, inflight)
			}
			if len(a.attachments) > 0 {
				a.attachmentRow(c)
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
				case running:
					ui.Text(c, "正在执行").FontSize(10.5).TextColor(t.TextMuted)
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
			ta := a.composerInput(c, &a.draft, targetCLI).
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
				if stopping {
					a.stopButton(c, s.Key)
				}
				if preparing {
					label := "创建并发送"
					if a.reviews.launch != nil {
						label = "重试启动"
					}
					if ui.PrimaryButton(c, label).Disabled(!canSend).Clicked() {
						a.send(a.draft)
					}
				} else if hasDraft || !stopping {
					a.sendButton(c, canSend)
				}
			}
			row := func() ui.Element { return ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Height(30) }
			if narrow {
				row().Children(attachmentActions)
				row().Children(func() {
					ui.Spacer(c)
					controls()
				})
			} else {
				row().Children(func() {
					attachmentActions()
					ui.Spacer(c)
					controls()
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
		Label("停止本轮").Tooltip("停止本轮，保留排队消息")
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
		Background(bg).Tooltip("发送")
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
	options := make([]pickOption, 0, len(a.modelOptions()))
	for _, opt := range a.modelOptions() {
		options = append(options, pickOption{label: opt, value: opt, checked: opt == model})
	}
	a.pickChip(c, "model", model, "选择模型", pickSpec{
		search: true, placeholder: "搜索模型", min: 180, max: 320,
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
	label := "默认"
	if effort != "默认" {
		label = effortLabel(effort)
	}
	opts := make([]pickOption, 0, len(options))
	for _, opt := range options {
		opts = append(opts, pickOption{
			label: effortLabel(opt), value: opt, checked: opt == effort,
		})
	}
	a.pickChip(c, "effort", label, "推理强度："+label, pickSpec{
		min: 84, max: 160,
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
	ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Padding(6, 10).Radius(7).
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
