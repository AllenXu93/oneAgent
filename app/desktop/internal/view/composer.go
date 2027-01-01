package view

import (
	"fmt"
	"net/url"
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
		Radius(16).Background(t.Surface).Border(1, tint(t.Text, .14)).Shadow(0, 3, 14, 0, ui.RGBA(0, 0, 0, .065))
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
	if a.sidebarCollapsed || (a.btwVisible() || a.assistant != nil && a.assistant.peerKey != "") && width-a.sidebarWidth < minSessionPair {
		return false
	}
	if a.hasSidePane() && width-a.sidebarWidth < 680 {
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
	if a.tabs.mainWidth > 0 {
		return a.tabs.mainWidth
	}
	width, _ := c.Size()
	if a.sidebarShownFor(width) {
		width -= a.sidebarWidth
	}
	if a.hasSidePane() {
		if a.directoryDrawerOnly() {
			width = max(width-1-a.effectiveDrawerWidth(width), 0)
		} else {
			width *= a.previewSplit(width) / 100
		}
	}
	return max(width, 0)
}

func (a *App) composerPaneWidth(c *ui.Context) float32 {
	return min(a.mainPaneWidth(c), a.chatWidth())
}

// composerNarrowLimit is the column width below which a single row can no
// longer hold all three selector labels beside stop/send: the Agent, Model and
// Thinking triggers need about 350pt together, and the buttons and gaps add
// another 76pt, so anything under roughly 455pt squeezes the agent's name out
// of its trigger. Ordinary 760×520 keeps its 460pt pane on the existing bar;
// narrower columns beside the file pane get the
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

func (a *App) composerPad(c *ui.Context) float32 {
	if a.composerNarrow(c) {
		return 8
	}
	if a.composerPaneWidth(c) < 620 {
		return 14
	}
	return a.conversationSidePadding()
}

func (a *App) composerCard(c *ui.Context) ui.Element {
	if a.composerNarrow(c) {
		return composerPanelNarrow(c).MaxWidth(a.chatWidth())
	}
	return composerPanel(c).MaxWidth(a.chatWidth())
}

func (a *App) composerBar(c *ui.Context, attachmentActions, controls, actions func()) {
	narrow := a.composerNarrow(c)
	stacked := a.composerInnerWidth(c, a.composerPad(c)) < 560
	actionBar := func(grow bool) {
		// One line of pickers: when the room runs out the chips shorten
		// rather than wrap, so the action never lands on a line of its
		// own. The narrow layout below gives the controls a separate row.
		pickers := ui.Row(c).Shrink(1).MinWidth(0).Gap(3).AlignItems(ui.Center)
		if grow {
			pickers.Grow(1)
		}
		pickers.Children(controls)
		actions()
	}
	row := func() ui.Element { return ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).MinHeight(32) }
	switch {
	case narrow && a.tabs.mainWidth == 0:
		// Give the selectors their own line, and keep the actions at
		// the bottom without spending a whole row on the send arrow.
		row().Wrap().Children(controls)
		row().Gap(3).Wrap().Children(func() {
			attachmentActions()
			ui.Spacer(c)
			ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(actions)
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
}

// composerPlaceholder names the agent the message will go to, when the catalog
// knows it.
func (a *App) composerPlaceholder(engineID string) string {
	if info, ok := a.engineInfo(engineID); ok && info.Name != "" {
		return "向 " + info.Name + " 提问…"
	}
	return "输入消息…"
}

const composerTextPad = 6

// composerInput is the text field inside a composer card: no border or fill of
// its own, because the card around it carries both. maxLines caps how far it
// grows before the field scrolls; the narrow card grows less so the action row
// keeps its place in a short window.
func (a *App) composerInput(c *ui.Context, draft *string, engineID string) ui.Element {
	maxLines := 7
	if a.composerNarrow(c) {
		maxLines = 3
	}
	input := ui.TextArea(c, draft).Lines(1, maxLines).FillWidth()
	if style := a.display.Appearance; style.Monospace {
		input.Font("monospace")
	}
	if size := a.display.Appearance.FontSize; size >= 12 && size <= 20 {
		input.FontSize(size)
	}
	a.markdownInput(c, input, draft)
	return input.
		MinHeight(38).Padding(composerTextPad, composerTextPad).Background(c.Theme().Surface).Border(0, c.Theme().Surface).
		Placeholder(a.composerPlaceholder(engineID))
}

func (a *App) composer(c *ui.Context) {
	t := c.Theme()
	s := a.detail.Session
	sending := a.sending[s.Key]
	inflight := a.inflight[s.Key]
	running := sending || s.Active
	reconnecting := a.conversationFeed != nil && a.conversationFeed.key == s.Key && a.conversationFeed.idle

	pad := a.composerPad(c)
	ui.Column(c).Padding(6, pad, 20, pad).Children(func() {
		if a.reviews.overview.NativeID == "" && a.reviews.create != nil {
			a.linkedCreateFormView(c)
			return
		}
		a.agentActions(c)
		a.btwCollapsed(c)
		a.reviewPickerView(c, s)
		a.reviewProgress(c, s)
		panel := a.composerCard(c)
		panel.Children(func() {
			preparing := a.reviews.key == s.Key
			a.reviewForm(c, s)
			if !preparing {
				a.failedSendRow(c, s.Key)
				a.annotationSummary(c, inflight)
			}
			if len(a.attachments) > 0 {
				a.attachmentRow(c)
			} else {
				a.resetAttachmentsScroll()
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
				case a.receipt != "" && a.sendErr == "" && len(a.failedSends[s.Key]) == 0 && !(strings.HasPrefix(a.receipt, "已排队") && len(a.pendings(s.Key)) > 0):
					ui.Text(c, a.receipt).FontSize(11).TextColor(t.TextMuted).MaxLines(2).Tooltip(a.receipt)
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
			c.Key("conversation-input")
			ta := a.composerInput(c, &a.draft, targetCLI).
				Tooltip(a.sendHint())
			if suggestion := a.visibleSuggestion(); suggestion != "" {
				ta = ta.Placeholder(suggestion + "   ⇥ Tab").Tooltip(suggestion + "\nTab 采纳 · Esc 忽略")
			}
			ta = ta.OnPaste(a.takePaste)
			if a.toolbox.focusDraft {
				ta.Focus().SetTextSelection(len(a.draft), len(a.draft))
				a.toolbox.focusDraft = false
			}
			if !a.btwVisible() || ta.Focused() {
				c.OnShortcut(ui.Cmd, ui.KeyV, func() { a.takePaste("") })
			}
			// Typing and clicking inside the input are not key events; the frame
			// compares the draft and the caret with what history put there.
			if from, to := ta.TextSelection(); true {
				a.settleHistory(s.Key, from, to)
			}
			ta = ta.OnTextKey(func(k ui.TextKey) bool {
				if p := a.reviews.picker; p != nil && p.key == s.Key && k.Mods == 0 && a.pickOpen == "" {
					switch k.Key {
					case ui.KeyEscape:
						a.reviews.picker = nil
						a.invalidate()
						return true
					case ui.KeyEnter:
						if k.Text() == "" {
							a.startReviewChoice(s, *p)
							return true
						}
					}
				}
				if !preparing && a.slashKey(k, items, &a.draft) {
					return true
				}
				if !preparing && a.suggestionKey(k) {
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
					// Ctrl+Enter reverses the queue preference. Keep text when a send cannot start
					// (another request is still on its way), so the keystroke
					// never silently loses a message.
					text := k.Text()
					if a.sendWith(text, a.display.Behavior.PreferSteer != (k.Mods == ui.Ctrl)) && !preparing {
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
				if k.Mods == 0 && !a.display.Behavior.DisableHistory {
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

			markdownButton := a.markdownTools(c, ta, &a.draft)
			hasDraft := strings.TrimSpace(a.draft) != "" || !preparing && (len(a.quotes) > 0 || len(a.attachments) > 0)
			canSend := !inflight && hasDraft
			if preparing {
				canSend = !inflight && a.reviews.form != nil && !a.reviews.busy && (hasDraft || a.reviews.launch != nil)
			}
			stopping := !preparing && running
			attachmentActions := func() {
				a.attachButton(c)
				a.pasteImageButton(c)
				markdownButton()
				if !preparing {
					a.conversationActions(c, s)
				}
			}
			controls := func() {
				a.reviewCLI(c, s)
				if preparing {
					a.reviewSettings(c)
				} else {
					a.modelChip(c)
					a.effortChip(c)
					a.sessionSpeedChip(c, s)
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
			c.Key("conversation-controls")
			a.composerBar(c, attachmentActions, controls, actions)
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
	btn := ui.ButtonBase(c).Width(26).Height(26).Radius(13).
		Justify(ui.Center).AlignItems(ui.Center).
		Role(ui.RoleButton).Label("添加附件").Tooltip("添加附件：选择文件、拖入窗口或粘贴")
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
	btn := ui.ButtonBase(c).Width(30).Height(30).Radius(15).
		Justify(ui.Center).AlignItems(ui.Center).Background(t.SurfaceHover).
		Role(ui.RoleButton).Label("停止本轮").Disabled(busy).KeyShortcuts(ui.Cmd, ui.KeyPeriod).Tooltip("停止本轮，保留排队消息")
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
	if !busy && a.pickOpen == "" && a.lightbox == nil && a.results.preview == nil && !a.toolbox.dialog {
		c.OnWindowShortcut(ui.Cmd, ui.KeyPeriod, a.stopTurn)
	}
	if !busy && btn.Clicked() {
		a.stopTurn()
	}
}

// sendButton is the round arrow at the composer's right. It is the only
// control that waits while a request is on its way.
func (a *App) sendButton(c *ui.Context, canSend bool) {
	hint, caption := "发送", ""
	if (a.sending[a.selected] || a.detail.Session.Active) && !strings.HasPrefix(strings.TrimSpace(a.draft), "/") {
		hint, caption = "排队，本轮结束后发送", "排队"
		if a.display.Behavior.PreferSteer && engineSteers(a.detail.Session.Engine) {
			hint, caption = "优先加入本轮，无法加入时排队", ""
		}
	}
	a.composerAction(c, "发送", caption, canSend, func() { a.send(a.draft) }).Tooltip(hint)
}

func (a *App) composerSend(c *ui.Context, label string, canSend bool, send func()) ui.Element {
	return a.composerAction(c, label, "", canSend, send)
}

func (a *App) composerAction(c *ui.Context, label, caption string, canSend bool, send func()) ui.Element {
	t := c.Theme()
	bg, fg := t.SurfaceHover, t.TextMuted
	if canSend {
		bg, fg = a.colors(c).action, t.Background
	}
	width := float32(30)
	if caption != "" {
		width = 46
		label = caption
	}
	btn := ui.ButtonBase(c).Disabled(!canSend).Width(width).Height(30).Radius(15).
		Justify(ui.Center).AlignItems(ui.Center).
		Background(bg).Role(ui.RoleButton).Label(label).Tooltip(label)
	if canSend && btn.Hovered() {
		btn.Background(bg.Mix(t.Text, 0.18))
	}
	btn.Children(func() {
		if caption != "" {
			ui.Text(c, caption).FontSize(12).FontWeight(600).TextColor(fg).SingleLine()
		} else {
			ui.Icon(c, arrowUpMark).Size(13, 13).TextColor(fg)
		}
	})
	if canSend && btn.Clicked() {
		send()
	}
	return btn
}

func (a *App) composerModel() string {
	if a.modelChoice != "" && a.modelChoice != "默认" {
		return a.modelChoice
	}
	return a.sessionModel
}

// Existing conversations keep their selected model even if the latest
// inventory no longer lists it.
func (a *App) modelChip(c *ui.Context) {
	info, _ := a.engineInfo(a.detail.Session.Engine)
	info.Models = a.modelOptions()[1:]
	a.startModelChip(c, "model", info, &a.modelChoice, true)
}

func (a *App) effortChip(c *ui.Context) {
	a.startEffortChip(c, "effort", a.effortOptions()[1:], &a.effortChoice, true)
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
	ui.Row(c).FillWidth().MaxWidth(a.chatWidth()).AlignSelf(ui.Center).Height(34).
		Gap(6).AlignItems(ui.Center).Padding(0, 10).Radius(7).
		Background(t.Surface).Children(func() {
		ui.Text(c, status).FontSize(11).FontWeight(600).TextColor(t.TextMuted)
		ui.Text(c, label).FontSize(12.5).SingleLine().Grow(1).Shrink(1).MinWidth(0).Tooltip(text)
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
	el := ui.ButtonBase(c).Size(24, 24).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).
		Radius(5).Label(tip).Tooltip(tip)
	if el.Hovered() {
		el.Background(c.Theme().SurfaceHover)
	}
	el.Children(func() {
		ui.Icon(c, mark).Size(13, 13).TextColor(color)
	})
	if el.Clicked() {
		run()
	}
}

// Only the writer can steer a turn. Offer a manual handoff when the
// original Codex thread and the entire text are available on this Mac.
func (a *App) steerButton(c *ui.Context, p pendingSend) {
	t := c.Theme()
	label, reason := "等待下一轮", ""
	if p.ExternalWriter {
		if s, ok := a.session(p.Key); ok && s.Engine == "codex" && !s.Remote && s.NativeID != "" &&
			!p.Uneditable && len(p.Attachments) == 0 && p.SteerReason == "" && strings.TrimSpace(p.Text) != "" {
			btn := ui.ButtonBase(c).Label("取回并复制").Tooltip("原窗口控制本轮。移出队列、复制文字并打开 Codex 原对话，粘贴后即可插话。").
				Height(24).Shrink(0).Padding(0, 7).Radius(6).Background(t.SurfaceHover).Center()
			btn.Children(func() { ui.Text(c, "取回并复制").FontSize(11.5).TextColor(a.colors(c).action).SingleLine() })
			if btn.Clicked() {
				services := c.Services()
				a.takeBackPending(p, func() {
					services.WriteClipboard(steerPrompt(p))
					services.OpenURL("codex://threads/" + url.PathEscape(s.NativeID))
				})
			}
			return
		}
		reason = "本轮由原 Codex 窗口控制，只有在原窗口才能插话。保留在这里"
	} else if !p.Steerable {
		reason = p.SteerReason
		if reason == "" {
			reason = "这条消息需要单独一轮"
		}
	} else if s, ok := a.session(p.Key); ok && !engineSteers(s.Engine) {
		reason = "这个 Agent 不支持中途插入消息"
	}
	if reason != "" {
		ui.Text(c, label).FontSize(11).FontWeight(600).TextColor(t.TextMuted).
			Padding(3, 6).Radius(5).Background(t.SurfaceHover).SingleLine().
			Tooltip(reason + "，本轮结束后会自动运行")
		return
	}
	ink := a.colors(c).action
	btn := ui.ButtonBase(c).Label("加入本轮").Tooltip("立即把这条消息加入正在运行的这一轮").
		Height(24).Shrink(0).Padding(0, 7).Radius(6).Background(tint(ink, .10)).Center()
	if btn.Hovered() {
		btn.Background(tint(ink, .18))
	}
	btn.Children(func() { ui.Text(c, "加入本轮").FontSize(11.5).FontWeight(600).TextColor(ink).SingleLine() })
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
