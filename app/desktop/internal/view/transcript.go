package view

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

func (a *App) turnColumn(c *ui.Context) ui.Element {
	column := ui.Column(c).FillWidth().MaxWidth(a.chatWidth()).AlignSelf(ui.Center).Gap(11)
	if a.isReadingPaper() {
		column.MaxWidth(740)
	}
	return column
}

func (a *App) turn(c *ui.Context, v transcriptView, t *model.Turn) {
	v.turn = t
	// A turn is folded by default, running or not: the prompts and every
	// message the agent wrote are the conversation; the thinking and tools
	// between them are on demand. A turn left unfinished before a restart can
	// be folded too, because its state no longer decides whether the fold
	// exists.
	running := a.turnRunning(t, v.detail)
	// While a turn runs, every reply streams in and stays visible. Once it
	// ends, keep the final answer and standalone images visible. Intermediate
	// text folds away with the work.
	hidden := intermediateBlocks(t, !running)
	hiddenSet := map[*model.Block]bool{}
	for _, b := range hidden {
		hiddenSet[b] = true
	}
	// The status line leads a finished turn, so the fold and the replies it
	// holds sit between the prompts and the final answer. A running turn keeps
	// it at the bottom, where the work is still arriving.
	traceAt := len(t.Blocks)
	if running {
		if len(hidden) > 0 {
			for i, b := range t.Blocks {
				if hiddenSet[b] {
					traceAt = i + 1
				}
			}
		}
	} else if len(hidden) > 0 {
		for i, b := range t.Blocks {
			if hiddenSet[b] {
				traceAt = i
				break
			}
		}
	} else if final := finalReply(t); final != nil {
		for i, b := range t.Blocks {
			if b == final {
				traceAt = i
				break
			}
		}
	}

	messages := map[*model.Block]bool{}
	for _, b := range conversationBlocks(t) {
		messages[b] = true
	}

	a.turnColumn(c).Children(func() {
		if t.Scheduled != nil {
			a.scheduledTask(c, t, running)
			if quietCheck(t, running) && !t.CheckOpen {
				// Keep errors, attachments and intervening user messages visible.
				for _, b := range t.Blocks {
					if messages[b] && !hiddenSet[b] && (b.Kind != model.BlockAssistant || turnview.ImageOnly(b)) {
						a.block(c, v, b)
					}
				}
				a.resultEntry(c, t, running)
				return
			}
		}
		if running && !t.Summary && v.detail.Session.Engine == "codex" && hasTool(hidden) {
			a.liveSteps(c, v, t, messages, hiddenSet)
			a.resultEntry(c, t, running)
			return
		}
		if a.pairPaperMessages(c, v, t, running, hidden, messages, traceAt) {
			a.resultEntry(c, t, running)
			return
		}
		traced := false
		for i, b := range t.Blocks {
			if !traced && i == traceAt {
				a.trace(c, v, t, running, hidden)
				traced = true
			}
			if !messages[b] || hiddenSet[b] {
				continue
			}
			a.block(c, v, b)
		}
		if !traced {
			a.trace(c, v, t, running, hidden)
		}
		a.resultEntry(c, t, running)
	})
}

func (a *App) pairPaperMessages(c *ui.Context, v transcriptView, turn *model.Turn, running bool,
	hidden []*model.Block, messages map[*model.Block]bool, traceAt int,
) bool {
	if a.theme != paperPalette || a.isReadingPaper() || a.filePane != nil || a.results.panel != nil ||
		len(turn.Blocks) < 2 || traceAt == 0 {
		return false
	}
	width, _ := c.Size()
	if !a.sidebarCollapsed && (width >= 880 || a.paperSidebarOpen) {
		width -= a.sidebarWidth
	}
	if width < 714 {
		return false
	}
	prompt, answer := turn.Blocks[0], turn.Blocks[len(turn.Blocks)-1]
	if prompt.Kind != model.BlockUser || answer.Kind != model.BlockAssistant ||
		!messages[prompt] || !messages[answer] || prompt.Streaming {
		return false
	}
	for _, block := range turn.Blocks[1 : len(turn.Blocks)-1] {
		if messages[block] {
			return false
		}
	}
	for _, part := range prompt.Parts {
		if part.Type != "text" || utf8.RuneCountInString(part.Text) > 85 {
			return false
		}
	}
	if len(prompt.Parts) > 1 || utf8.RuneCountInString(prompt.Text) > 85 {
		return false
	}
	ui.Row(c).FillWidth().AlignItems(ui.Start).Children(func() {
		ui.Column(c).WidthPercent(25).Padding(31, 0, 0, 1).Children(func() {
			promptView := v
			promptView.paperPromptWidth = true
			a.block(c, promptView, prompt)
		})
		ui.Column(c).Grow(1).MinWidth(0).Margin(0, 0, 0, -6).Gap(8).Children(func() {
			if traceAt < len(turn.Blocks) {
				a.trace(c, v, turn, running, hidden)
			}
			a.block(c, v, answer)
			if traceAt == len(turn.Blocks) {
				a.trace(c, v, turn, running, hidden)
			}
		})
	})
	return true
}

// trace is one disclosure: the status line is its header, and expanding it
// shows the work under the header, before the answer. The header, the list
// and the bottom-left collapse button all change the same state, so a turn
// cannot have half of its working open.
func (a *App) trace(c *ui.Context, v transcriptView, t *model.Turn, running bool, hidden []*model.Block) {
	tm := c.Theme()
	elapsed := turnElapsed(t, running)
	// A summary row is foldable even though its blocks hold no steps: the
	// steps are on the daemon until the reader asks for them.
	foldable := len(hidden) > 0 || t.Summary
	if elapsed == "" && !running && !foldable {
		return
	}
	if compactOnly(t) {
		// The conversation already shows the compaction as its own line; a
		// status header over it would only repeat that.
		return
	}
	title := turnTitle(t, running)
	if t.Summary {
		title += " · 点击展开完整步骤"
	}
	// The work reads as a quiet aside, the way the reference client shows a
	// thought: one small muted line at the message's left edge, no chip.
	row := ui.Row(c).Gap(5).AlignItems(ui.Center).AlignSelf(ui.Start).
		Padding(1, 0).Tooltip(title)
	if foldable && row.Hovered() {
		row.Background(tint(tm.Text, 0.04))
	}
	row.Children(func() {
		switch {
		case running && len(t.Blocks) > 0 && t.Blocks[len(t.Blocks)-1].Kind == model.BlockWriterWait:
			wait := t.Blocks[len(t.Blocks)-1].Text
			if strings.HasPrefix(wait, "已加入 Codex 队列，") {
				ui.Text(c, "Codex 排队中…").FontSize(11.5).TextColor(tm.TextMuted)
			} else {
				ui.Text(c, wait).FontSize(11.5).TextColor(tm.Warning)
			}
		case running:
			ui.Spinner(c).Size(10, 10)
			ui.Text(c, "正在执行…").FontSize(11.5).TextColor(tm.TextMuted)
			if tool := runningTool(t); tool != nil {
				if text := toolText(tool); text != "" {
					ui.Text(c, "· "+oneLine(text, 50)).FontSize(11.5).
						TextColor(tm.TextMuted).SingleLine().Tooltip(text)
				}
			}
			if elapsed != "" {
				ui.Text(c, "用时 "+elapsed).FontSize(11.5).TextColor(tm.TextMuted)
			}
		case t.Summary:
			if elapsed != "" {
				ui.Text(c, "用时 "+elapsed).FontSize(11.5).TextColor(tm.TextMuted)
			}
			switch {
			case a.turnLoadError(v.detail, t) != "":
				ui.Text(c, summaryFoldLabel(t)).FontSize(11.5).TextColor(tm.TextMuted)
				label := "· 全文加载失败，点击重试"
				if t.Open {
					label = "· 步骤加载失败，点击重试"
				}
				ui.Text(c, label).FontSize(11.5).TextColor(tm.Danger)
			case a.turnLoading(v.detail, t):
				ui.Spinner(c).Size(10, 10)
				label := "正在加载全文…"
				if t.Open {
					label = "正在加载步骤…"
				}
				ui.Text(c, label).FontSize(11.5).TextColor(tm.TextMuted)
			default:
				ui.Text(c, summaryFoldLabel(t)).FontSize(11.5).TextColor(tm.TextMuted)
			}
		case elapsed != "":
			ui.Text(c, "用时 "+elapsed).FontSize(11.5).TextColor(tm.TextMuted)
			// A folded turn names what it holds, the way its summary row
			// did before it was opened: opening and folding a turn again
			// must not change how the folded line reads.
			if !t.Open {
				if label := foldCountLabel(hidden); label != "" {
					ui.Text(c, "· "+label).FontSize(11.5).TextColor(tm.TextMuted)
				}
			}
		default:
			ui.Text(c, "运行步骤").FontSize(11.5).TextColor(tm.TextMuted)
		}
		if foldable {
			arrow := chevronRightMark
			if t.Open {
				arrow = chevronDownMark
			}
			ui.Icon(c, arrow).Size(7, 7).TextColor(tm.TextMuted)
		}
	})
	if foldable && row.Clicked() {
		if t.Summary {
			// Retry a failed reply without expanding the tool trace.
			if a.turnLoadError(v.detail, t) == "" {
				t.Open = true
			}
			a.loadSummaryTurn(v.detail.Session.Key, t)
		} else {
			t.Open = !t.Open
		}
	}
	if foldable && t.Open && !t.Summary {
		a.expandedSteps(c, v, hidden, &t.Open)
	}
}

func (a *App) expandedSteps(c *ui.Context, v transcriptView, hidden []*model.Block, open *bool) {
	tm := c.Theme()
	ui.Column(c).FillWidth().Padding(2, 0, 4, 0).Clip().Children(func() {
		ui.Row(c).FillWidth().Padding(2, 2, 2, 2).Children(func() {
			ui.Text(c, stepsLabel(hidden)).FontSize(10.5).TextColor(tm.TextMuted).SingleLine()
		})
		ui.Scroll(c).MaxHeight(240).FillWidth().Padding(2, 2, 4, 2).Children(func() {
			ui.Column(c).FillWidth().Gap(1).Children(func() {
				for _, b := range hidden {
					a.stepRow(c, v, b)
				}
			})
		})
		ui.Divider(c)
		ui.Row(c).FillWidth().Padding(2, 8).Children(func() {
			btn := ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(2, 6).Radius(5).
				Tooltip("收起运行步骤")
			if btn.Hovered() {
				btn.Background(tm.SurfaceHover)
			}
			btn.Children(func() {
				ui.Icon(c, chevronUpMark).Size(8, 8).TextColor(tm.TextMuted)
				ui.Text(c, "收起").FontSize(10.5).TextColor(tm.TextMuted)
			})
			if btn.Clicked() {
				*open = false
			}
		})
	})
}

// stepsLabel names what the fold holds, the way the desktop clients do:
// "运行了命令、已搜索网页" rather than a count of opaque items.
// foldCountLabel counts what a folded turn holds from its blocks, in the
// same words the summary row used, so a turn that was opened and folded
// again reads exactly like the folded row it replaced.
func foldCountLabel(hidden []*model.Block) string {
	tools, thinking := 0, 0
	for _, b := range hidden {
		switch b.Kind {
		case model.BlockTool:
			if b.Tool != nil {
				tools++
			}
		case model.BlockThinking:
			thinking++
		}
	}
	var parts []string
	if tools > 0 {
		parts = append(parts, fmt.Sprintf("%d 个工具", tools))
	}
	if thinking > 0 {
		parts = append(parts, fmt.Sprintf("%d 段思考", thinking))
	}
	return strings.Join(parts, " · ")
}

func stepsLabel(hidden []*model.Block) string {
	var parts []string
	seen := map[string]bool{}
	tools := 0
	for _, b := range hidden {
		if b.Kind != model.BlockTool || b.Tool == nil {
			continue
		}
		tools++
		if seen[b.Tool.Kind] {
			continue
		}
		seen[b.Tool.Kind] = true
		parts = append(parts, stepKindLabel(b.Tool.Kind))
	}
	if tools == 0 {
		return fmt.Sprintf("中间步骤 · %d 项", len(hidden))
	}
	return strings.Join(parts, "、")
}

func stepKindLabel(kind string) string {
	switch kind {
	case model.ToolShell:
		return "运行了命令"
	case model.ToolRead:
		return "读取了文件"
	case model.ToolWrite:
		return "写入了文件"
	case model.ToolEdit:
		return "修改了文件"
	case model.ToolSearch:
		return "搜索了文件"
	case model.ToolWeb:
		return "已搜索网页"
	case model.ToolTask:
		return "运行了任务"
	default:
		return "调用了工具"
	}
}

// stepRow is one line of the activity log: what ran, and the command or path
// it ran on. Clicking the line shows its details under it.
func (a *App) stepRow(c *ui.Context, v transcriptView, b *model.Block) {
	tm := c.Theme()
	ui.Column(c).FillWidth().Children(func() {
		row := ui.Row(c).FillWidth().Gap(7).AlignItems(ui.Center).Padding(3, 6).Radius(6)
		if row.Hovered() {
			row.Background(tm.SurfaceHover)
		}
		row.Children(func() {
			mark, label, text, color := stepFace(tm, b)
			if mark != nil {
				ui.Icon(c, mark).Size(12, 12).TextColor(tm.TextMuted)
			}
			ui.Text(c, label).FontSize(11).TextColor(color).SingleLine()
			if text != "" {
				ui.Text(c, text).FontSize(11.5).TextColor(tm.TextMuted).SingleLine().
					Grow(1).Tooltip(text)
			}
		})
		if row.Clicked() {
			b.Open = !b.Open
		}
		if b.Open {
			a.stepDetails(c, v, b)
		}
	})
}

// stepFace is a log row's mark, its word, the line it shows, and the word's
// color. A failed step says so; a pending one is still running.
func stepFace(tm *ui.Theme, b *model.Block) (*ui.SVG, string, string, ui.Color) {
	switch b.Kind {
	case model.BlockTool:
		if b.Tool == nil {
			return dotMark, "工具", "", tm.TextMuted
		}
		mark, label := stepKindFace(b.Tool.Kind)
		switch b.Tool.Status {
		case "pending":
			return mark, "运行中…", toolText(b.Tool), tm.Warning
		case "failed":
			return mark, "失败", toolText(b.Tool), tm.Danger
		default:
			return mark, label, toolText(b.Tool), tm.TextMuted
		}
	case model.BlockThinking:
		label := "思考"
		if b.Streaming {
			label = "思考中…"
		}
		return dotMark, label, oneLine(b.Text, 80), tm.TextMuted
	case model.BlockAssistant:
		return dotMark, "回复", oneLine(b.Text, 80), tm.TextMuted
	case model.BlockNotice:
		return dotMark, "提示", oneLine(b.Text, 80), tm.TextMuted
	}
	return dotMark, "", "", tm.TextMuted
}

func stepKindFace(kind string) (*ui.SVG, string) {
	switch kind {
	case model.ToolShell:
		return terminalMark, "已运行"
	case model.ToolRead:
		return fileMark, "已读取"
	case model.ToolWrite:
		return pencilMark, "已写入"
	case model.ToolEdit:
		return pencilMark, "已编辑"
	case model.ToolSearch:
		return searchMark, "已搜索"
	case model.ToolWeb:
		return globeMark, "已搜索网页"
	case model.ToolTask:
		return listMark, "已运行任务"
	default:
		return dotMark, "已调用"
	}
}

// toolText is the one line a log row shows for a call.
func toolText(tool *model.Tool) string {
	for _, s := range []string{tool.Summary, tool.Command, tool.Path, tool.Pattern, tool.Name} {
		if strings.TrimSpace(s) != "" {
			return oneLine(s, 160)
		}
	}
	return ""
}

func (a *App) stepDetails(c *ui.Context, v transcriptView, b *model.Block) {
	tm := c.Theme()
	ui.Column(c).FillWidth().Padding(0, 6, 6, 26).Children(func() {
		switch b.Kind {
		case model.BlockTool:
			if b.Tool != nil {
				a.toolDetails(c, v, b.Tool)
			}
		case model.BlockAssistant:
			selected := a.markdownParts(c, v, b, b.Text, b.Parts, false)
			ui.Row(c).AlignSelf(ui.Start).Gap(3).Children(func() {
				a.messageAnnotations(c, annotationAnchor(v, b), selected, b.Text)
			})
		case model.BlockThinking, model.BlockNotice:
			ui.Text(c, b.Text).FontSize(11.5).TextColor(tm.TextMuted).FillWidth()
		}
	})
}

// conversationBlocks are the messages of a turn in the order they happened:
// the prompts the user sent, errors, and every assistant message. A turn with
// steers holds several of each, and every one of them shows; none are hoisted
// over a later message or swallowed by the work in between.
func conversationBlocks(t *model.Turn) []*model.Block {
	out := make([]*model.Block, 0, len(t.Blocks))
	for _, b := range t.Blocks {
		switch b.Kind {
		case model.BlockUser, model.BlockError, model.BlockAssistant, model.BlockCompact, model.BlockWatch:
			out = append(out, b)
		}
	}
	return out
}

// intermediateBlocks are the blocks a turn folds away: thinking, tools and
// notices, plus—once foldReplies says the turn has ended—every assistant
// reply except the final one. A running turn keeps its replies out because
// they are arriving; a finished turn keeps only its answer out.
func intermediateBlocks(t *model.Turn, foldReplies bool) []*model.Block {
	final := finalReply(t)
	var out []*model.Block
	for _, b := range t.Blocks {
		switch b.Kind {
		case model.BlockUser, model.BlockError, model.BlockCompact, model.BlockWatch, model.BlockWriterWait:
			continue
		case model.BlockNotice:
			// Codex queues record this status transition as an untyped notice.
			if b.Text == "Codex 已在原会话开始执行。" {
				continue
			}
		case model.BlockAssistant:
			if !foldReplies || b == final || turnview.ImageOnly(b) {
				continue
			}
		}
		out = append(out, b)
	}
	return out
}

// compactOnly reports whether a turn holds nothing but compactions, which show
// as their own line in the conversation.
func compactOnly(t *model.Turn) bool {
	if len(t.Blocks) == 0 {
		return false
	}
	for _, b := range t.Blocks {
		if b.Kind != model.BlockCompact {
			return false
		}
	}
	return true
}

// watchCard shows a session notification as the outcome it reports: which
// conversation finished, how it ended, and, when it failed, why. Clicking it
// opens that conversation.
func (a *App) watchCard(c *ui.Context, b *model.Block) {
	tm := c.Theme()
	w := b.Watch
	if w == nil {
		return
	}
	title, key, known := w.Session, w.Session, false
	if s, ok := a.watchSession(w.Session); ok {
		title, key, known = s.Title, s.Key, true
	}
	if strings.TrimSpace(title) == "" {
		title = w.Session
	}
	color := statusColor(tm, w.Status)
	card := ui.Column(c).FillWidth().Gap(4).Padding(8, 10).Radius(8).
		Background(tm.Surface).Border(1, tm.Border)
	if known && card.Hovered() {
		card.Background(tm.SurfaceHover)
	}
	var titleEl ui.Element
	card.Children(func() {
		ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, watchMark).Size(11, 11).TextColor(tm.TextMuted)
			ui.Text(c, "监听到").FontSize(10).FontWeight(600).TextColor(tm.TextMuted)
			titleEl = ui.Text(c, "《"+title+"》").FontSize(12).FontWeight(600).
				SingleLine().Grow(1).Tooltip(w.Session)
			badge(c, statusLabel(w.Status, ""), color, tint(color, 0.14))
			if known {
				ui.Icon(c, chevronRightMark).Size(8, 8).TextColor(tm.TextMuted)
			}
		})
		if w.Error != "" {
			ui.Text(c, oneLine(w.Error, 200)).FontSize(11).TextColor(tm.Danger).
				FillWidth().Tooltip(w.Error)
		}
	})
	if known && (card.Clicked() || titleEl.Clicked()) {
		a.openSession(key)
	}
}

// watchSession finds the session a notification names. The daemon writes the
// managed ID, which the window's key prefixes with "m:"; a session that only
// has a native ID is looked up as it was written.
func (a *App) watchSession(id string) (model.Session, bool) {
	for _, key := range []string{id, "m:" + id} {
		if s, ok := a.session(key); ok {
			return s, true
		}
	}
	return model.Session{}, false
}

// finalReply is the last assistant message a turn produced.
func finalReply(t *model.Turn) *model.Block {
	for i := len(t.Blocks) - 1; i >= 0; i-- {
		if t.Blocks[i].Kind == model.BlockAssistant {
			return t.Blocks[i]
		}
	}
	return nil
}

// turnStableKey names a turn for the running check: the transcript's key when
// it has one, then the engine's turn id.
func turnStableKey(t *model.Turn) string {
	if t == nil {
		return ""
	}
	if t.Key != "" {
		return t.Key
	}
	if t.ID != "" {
		return "id:" + t.ID
	}
	return ""
}

func runningTool(t *model.Turn) *model.Tool {
	for i := len(t.Blocks) - 1; i >= 0; i-- {
		b := t.Blocks[i]
		if b.Kind == model.BlockTool && b.Tool != nil && b.Tool.Status == "pending" {
			return b.Tool
		}
	}
	return nil
}

// messageMeta shows the time and the comment, copy and branch actions. It is always there,
// under the message, so hovering cannot move the conversation under the
// pointer as a row that comes and goes would.
func (a *App) messageMeta(c *ui.Context, v transcriptView, b *model.Block, draft string, alignEnd bool, text, selected string) {
	a.messageFooter(c, clock(b.Time), alignEnd, text, func() {
		a.messageAnnotations(c, annotationAnchor(v, b), selected, text)
	}, func() {
		if a.messageBranchable(v, b) {
			label := "分支到新聊天"
			if v.branches[b].Copy {
				label = "复制到新 " + engineLabel(v.detail.Session.Engine) + " 聊天"
			}
			a.branchAction(c, label, func() {
				a.openForkChat(v.detail.Session, v.branches[b], draft)
			})
		}
	})
}

func (a *App) messageFooter(c *ui.Context, stamp string, alignEnd bool, text string, before, after func()) {
	tm := c.Theme()
	row := ui.Row(c).Gap(2).AlignItems(ui.Center)
	if alignEnd {
		row.Justify(ui.End)
	} else {
		row.AlignSelf(ui.Start)
	}
	row.Children(func() {
		if stamp != "" {
			ui.Text(c, stamp).FontSize(11).TextColor(tm.TextMuted).Padding(0, 3, 0, 0)
		}
		if before != nil {
			before()
		}
		a.iconAction(c, copyMark, "复制", func() {
			c.WriteClipboard(text)
			// A toast fades by itself; the composer's receipt line would keep
			// "已复制" on screen until some later action cleared it.
			c.Toast("已复制")
		})
		if after != nil {
			after()
		}
	})
}

// Codex forks at a completed native turn, rather than at an arbitrary item
// inside it. Only its final reply is an honest message boundary: forking a
// commentary would also copy the work that happened after that commentary.
func (a *App) messageBranchable(v transcriptView, b *model.Block) bool {
	if v.detail == nil || b == nil || b.Streaming || completionOnly(v.detail.Session) {
		return false
	}
	action, ok := v.branches[b]
	return ok && (!action.CompletedOnly || v.turn != nil && !a.turnRunning(v.turn, v.detail))
}

func (a *App) branchAction(c *ui.Context, label string, run func()) {
	tm := c.Theme()
	btn := ui.ButtonBase(c).Role(ui.RoleButton).Label(label).
		Tooltip(label).Size(22, 20).Radius(4)
	color := tm.TextMuted
	if btn.Hovered() {
		btn.Background(tm.SurfaceHover)
		color = tm.Text
	}
	btn.Children(func() { ui.Icon(c, branchMark).Size(11, 11).TextColor(color) })
	if btn.Clicked() {
		run()
	}
}

// iconAction is a small icon button whose name is its tooltip, so the
// conversation stays text and the actions are still discoverable.
func (a *App) iconAction(c *ui.Context, mark *ui.SVG, tip string, run func()) {
	tm := c.Theme()
	el := ui.Row(c).AlignItems(ui.Center).Justify(ui.Center).
		Padding(2, 3).Radius(4).Tooltip(tip)
	if el.Hovered() {
		el.Background(tm.SurfaceHover)
	}
	el.Children(func() {
		color := tm.TextMuted
		if el.Hovered() {
			color = tm.Text
		}
		ui.Icon(c, mark).Size(10, 10).TextColor(color)
	})
	if el.Clicked() {
		run()
	}
}

// userPrompt is the first prompt a turn answers. A fork starts from that
// message, without the harness's note about the picture files.
func userPrompt(agent string, t *model.Turn) string {
	for _, b := range t.Blocks {
		if b.Kind != model.BlockUser {
			continue
		}
		if body := engine.Messages(agent).Decode(b.Text, false).Text; strings.TrimSpace(body) != "" {
			return body
		}
	}
	return ""
}

func (a *App) promptSurface(c *ui.Context, wide bool, content func()) {
	colors := a.colors(c)
	if a.theme == paperPalette {
		t := c.Theme()
		ui.Row(c).FillWidth().Justify(ui.Start).Children(func() {

			sheet := ui.Column(c).MaxWidthPercent(72).Background(ui.Transparent).
				Padding(13, 17, 12, 16).Radius(12).Gap(6)
			if wide {
				sheet.FillWidth().MaxWidthPercent(100).Padding(16, 17, 12, 14)
			}
			sheet.Children(func() {
				ui.Box(c).Absolute().Top(3).Left(4).Bottom(-3).Right(4).Radius(15).
					Background(colors.paperBack).Rotate(-1.8).ZIndex(-2).IgnoreInput(true)
				ui.Box(c).Absolute().Top(0).Left(0).Bottom(0).Right(0).Radius(15).
					Background(colors.bubble).Rotate(-0.8).Shadow(0, 5, 12, -4, colors.paperShadow).ZIndex(-1).IgnoreInput(true)
				ui.Text(c, "你的提问").FontSize(11).TextColor(t.TextMuted)
				content()
			})
		})
		return
	}
	ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
		sheet := ui.Column(c).MaxWidthPercent(72).Padding(9, 13).Radius(12).
			Background(colors.bubble).Gap(6)
		sheet.Children(content)
	})
}

func (a *App) replySurface(c *ui.Context) ui.Element {
	reply := ui.Column(c).FillWidth().Gap(5)
	if a.theme == paperPalette {
		colors := a.colors(c)
		reply.Padding(17, 21, 13).Radius(18).Background(colors.surface).Shadow(0, 6, 16, -6, colors.paperShadow)
	}
	return reply
}

func (a *App) block(c *ui.Context, v transcriptView, b *model.Block) {
	t := c.Theme()
	switch b.Kind {
	case model.BlockUser:
		defer userMarkdown(v.md)()
		// The prompt is a tinted bubble on the right. Pictures take the
		// place of the paths the CLI records for them, and the message's
		// actions sit under it.
		body, images, files, parts := engine.DecodePrompt(v.detail.Session.Engine, b.Text, b.Parts, b.Files)
		paper := a.theme == paperPalette
		col := ui.Column(c).FillWidth().Gap(3)
		a.revealReviewMessage(c, v, b, col)
		col.Children(func() {
			var selected string
			align := ui.End
			if paper {
				align = ui.Start
			}
			if paper {
				selected = a.paperUserBlock(c, v, b, body, images, files, parts)
			} else {
				a.promptSurface(c, v.paperPromptWidth, func() {
					a.renderPromptAttachments(c, v, b, images, files, len(b.Parts) == 0)
					selected = a.markdownParts(c, v, b, body, parts, false)
				})
			}
			if b.Streaming {
				ui.Row(c).FillWidth().Justify(align).Children(func() {
					ui.Text(c, b.SendState).FontSize(10).TextColor(t.TextMuted).Padding(0, 3, 0, 0)
				})
			} else {
				a.messageMeta(c, v, b, body, !paper, body, selected)
			}
		})

	case model.BlockAssistant:
		// The answer is plain text on the canvas, as in the reference client:
		// no bubble and no byline, so the writing itself is the reply.
		reply := a.replySurface(c)
		a.revealReviewMessage(c, v, b, reply)
		reply.Children(func() {
			if a.theme == paperPalette {
				ui.Text(c, engineLabel(v.detail.Session.Engine)).FontSize(11).TextColor(t.TextMuted)
			}
			selected := a.markdownParts(c, v, b, b.Text, b.Parts, b.Streaming)
			if b.Streaming {
				ui.Row(c).AlignSelf(ui.Start).Gap(4).Children(func() {
					ui.Text(c, "生成中…").FontSize(10).TextColor(t.TextMuted).Padding(2, 0)
					a.messageAnnotations(c, annotationAnchor(v, b), selected, b.Text)
				})
			} else if feed := a.conversationFeed; v.turn.Summary && feed != nil && feed.key == v.detail.Session.Key && feed.replyPreviews[v.turn.Key] != nil && b == finalReply(v.turn) {
				// Never offer copy or branch on a partial answer. The entry point
				// stays next to the cutoff even if its header is above the viewport.
				label := "加载完整回复"
				busy := feed.loadingTurns[v.turn.Key]
				if busy {
					label = "正在加载完整回复…"
				} else if feed.turnErrors[v.turn.Key] != "" {
					label = "重试加载完整回复"
				}
				if ui.Button(c, label).AlignSelf(ui.Start).Disabled(busy).FontSize(12).Clicked() {
					a.loadSummaryTurn(feed.key, v.turn)
				}
			} else {
				a.messageMeta(c, v, b, "", false, b.Text, selected)
			}
		})

	case model.BlockThinking:
		ui.Collapsible(c, "思考过程", &b.Open, func() {
			ui.Text(c, b.Text).FontSize(12).TextColor(t.TextMuted).FillWidth()
		}).MaxWidthPercent(84).AlignSelf(ui.Start)

	case model.BlockTool:
		a.toolBlock(c, v, b)

	case model.BlockNotice:
		ui.Row(c).FillWidth().Gap(8).Padding(6, 10).Radius(6).Background(t.Surface).Children(func() {
			ui.Text(c, "提示").FontSize(10).Bold().TextColor(t.TextMuted)
			ui.Text(c, b.Text).FontSize(12).TextColor(t.TextMuted).Grow(1)
		})

	case model.BlockCompact:
		// A compaction is not a message: it is one quiet line marking where
		// the context was cut and by how much.
		ui.Row(c).FillWidth().Justify(ui.Center).Padding(2, 0).Children(func() {
			ui.Text(c, compactLabel(b)).FontSize(10.5).TextColor(t.TextMuted).
				Padding(3, 9).Radius(9).Background(t.Surface)
		})

	case model.BlockWatch:
		a.watchCard(c, b)

	case model.BlockError:
		if writerConflict(b) {
			ui.Text(c, "未发送").FontSize(11.5).TextColor(t.Warning).AlignSelf(ui.Start).Tooltip(b.Text)
			return
		}
		ui.Column(c).FillWidth().Gap(4).Padding(8, 10).Radius(6).
			Border(1, t.Danger).Children(func() {
			ui.Text(c, "错误").FontSize(10).Bold().TextColor(t.Danger)
			ui.Text(c, b.Text).FontSize(12).TextColor(t.Danger).FillWidth()
		})
	}
}

func (a *App) toolBlock(c *ui.Context, v transcriptView, b *model.Block) {
	t := c.Theme()
	tool := b.Tool
	if tool == nil {
		return
	}

	ui.Column(c).MaxWidthPercent(84).AlignSelf(ui.Start).
		Border(1, t.Border).Radius(8).Background(t.Surface).Clip().
		Children(func() {
			head := ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Padding(7, 10)
			if head.Hovered() {
				head.Background(t.SurfaceHover)
			}
			head.Children(func() {
				ui.Text(c, toolKindLabel(tool.Kind)).FontSize(9).Bold().
					TextColor(toolKindColor(t, tool.Kind)).Width(48)
				ui.Text(c, tool.Summary).FontSize(12).SingleLine().Grow(1)
				switch tool.Status {
				case "pending":
					ui.Text(c, "运行中…").FontSize(10).TextColor(t.Warning)
				case "failed":
					ui.Text(c, "失败").FontSize(10).TextColor(t.Danger)
				}
				action := "展开"
				if tool.Open {
					action = "收起"
				}
				ui.Text(c, action).FontSize(10).TextColor(t.TextMuted).Width(28).TextAlign(ui.End)
			})
			if head.Clicked() {
				tool.Open = !tool.Open
			}
			if tool.Open {
				a.toolDetails(c, v, tool)
			}
		})
}

func (a *App) toolDetails(c *ui.Context, v transcriptView, tool *model.Tool) {
	t := c.Theme()
	ui.Divider(c)
	ui.Column(c).Padding(10).Gap(8).Children(func() {
		if tool.Command != "" {
			a.code(c, "$ "+tool.Command)
		}
		if tool.Path != "" {
			ui.Text(c, shortPath(tool.Path)).FontSize(11).TextColor(t.TextMuted).SingleLine()
		}
		if tool.Pattern != "" {
			ui.Text(c, "pattern  "+tool.Pattern).FontSize(11).TextColor(t.TextMuted).SingleLine()
		}

		if tool.HasDiff() {
			ui.Text(c, "变更").FontSize(10).Bold().TextColor(t.TextMuted)
			editor.DiffView(c, a.diffState(v.detail.Session.Key, tool)).FillWidth().Clip()
		} else if tool.Input != "" && tool.Command == "" {
			ui.Text(c, "参数").FontSize(10).Bold().TextColor(t.TextMuted)
			a.code(c, tool.Input)
		}

		switch {
		case len(tool.OutputParts) > 0:
			ui.Text(c, "输出").FontSize(10).Bold().TextColor(t.TextMuted)
			localImages := localMessageImages(v.detail.Session, tool.Output, tool.OutputParts)
			for i, part := range tool.OutputParts {
				if part.Type == "image" {
					a.messagePartImage(c, v, part, localImages[i])
				} else if part.Type == "text" {
					a.code(c, clipLines(part.Text, 80))
				}
			}
		case tool.Output != "":
			ui.Text(c, "输出").FontSize(10).Bold().TextColor(t.TextMuted)
			a.code(c, clipLines(tool.Output, 80))
			if tool.OutputBytes > len(tool.Output) {
				ui.Text(c, fmt.Sprintf("共 %d 字节，已截断", tool.OutputBytes)).
					FontSize(10).TextColor(t.TextMuted)
			}
		case tool.Status == "pending":
			ui.Text(c, "等待输出…").FontSize(11).TextColor(t.TextMuted)
		}
	})
}

// code shows a command, JSON input or tool output in the monospace face.
func (a *App) code(c *ui.Context, text string) {
	t := c.Theme()
	ui.Column(c).FillWidth().Padding(8).Radius(6).Background(t.Background).
		Border(1, t.Border).Children(func() {
		ui.Text(c, text).Font("SF Mono, Menlo, monospace").FontSize(11).
			TextColor(t.Text).FillWidth()
	})
}

func (a *App) diffState(sessionKey string, tool *model.Tool) *editor.DiffState {
	key := sessionKey + "|" + tool.CallID + "|" + tool.Path
	if d, ok := a.diffs[key]; ok {
		return d
	}
	oldBuf := editor.NewBuffer(tool.OldText)
	newBuf := editor.NewBuffer(tool.NewText)
	if lang := editor.LanguageFor(tool.Path); lang != nil {
		oldBuf.SetLanguage(lang)
		newBuf.SetLanguage(lang)
	}
	d := &editor.DiffState{
		Old:          oldBuf,
		New:          newBuf,
		Layout:       editor.DiffUnified,
		ContextLines: 3,
		FitContent:   true,
	}
	a.diffs[key] = d
	return d
}
