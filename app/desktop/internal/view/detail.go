package view

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/resources"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
)

// mark is the app's face on the empty pane.
func (a *App) mark(c *ui.Context) {
	ui.Image(c, resources.AppIcon).Size(58, 58)
}

func (a *App) header(c *ui.Context) {
	t := c.Theme()
	d := a.detail
	s := d.Session

	ui.Column(c).Padding(22, 32, 16, 32).Gap(10).Children(func() {
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			engineAvatar(c, s.Engine, 28)
			ui.Text(c, s.Title).FontSize(20).FontWeight(700).LetterSpacing(-0.3).
				SingleLine().Grow(1)
			color := engineColor(t, s.Engine)
			badge(c, engineLabel(s.Engine), color, tint(color, 0.14))
			if s.Status != "" {
				color := statusColor(t, s.Status)
				// The header says how it ended; a conversation abandoned days
				// ago is history, not something still asking for attention.
				if abandoned(s.Status, s.IncompleteReason, s.Updated, time.Now()) {
					color = t.TextMuted
				}
				badge(c, statusLabel(s.Status, s.IncompleteReason), color, tint(color, 0.14))
			}
		})

		a.agentFamily(c, s)

		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			ui.Text(c, s.CWD).FontSize(11.5).TextColor(t.TextMuted).SingleLine().Grow(1)
			if s.Workspace != "" {
				ui.Text(c, s.Workspace).FontSize(11.5).TextColor(t.TextMuted)
			}
			if s.Machine != "" {
				ui.Text(c, s.Machine).FontSize(11.5).TextColor(t.TextMuted)
			}
			ui.Text(c, "更新于 "+relative(s.Updated)).FontSize(11.5).TextColor(t.TextMuted)
		})

		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			// The estimate exists only because this session was opened in
			// this run; before that the row had no price. While older pages
			// are still being read the number is a lower bound, and saying
			// "起" is what keeps it from looking like it changed by itself.
			price := estimate(d.Cost)
			if d.CostPartial && d.Cost.CostUSD > 0 {
				price += " 起"
			}
			text := ui.Text(c, price).FontSize(14).Bold()
			if d.CostPartial {
				text.Tooltip("更早的对话还在读取；读完后显示整个会话的价格，只会更高")
			}
			tokens := ui.Text(c, tokenLine(d.Cost)).FontSize(11.5).TextColor(t.TextMuted)
			if _, ok := cacheHitRate(d.Cost); ok {
				tokens.Tooltip("缓存命中率 = 缓存读 / (输入 + 缓存读 + 缓存写)")
			}
			if len(d.Cost.Unpriced) > 0 {
				ui.Text(c, "未定价: "+strings.Join(d.Cost.Unpriced, ", ")).
					FontSize(11.5).TextColor(t.Warning)
			}
			if s.Model != "" {
				ui.Text(c, s.Model).FontSize(11.5).TextColor(t.TextMuted)
				if rate := rateLabel(s.Model); rate != "" {
					ui.Text(c, rate).FontSize(10.5).TextColor(t.TextMuted).
						Tooltip("每百万 token 的标价；估算按实际用量（含缓存读写）和计价档计算")
				}
			}
			ui.Spacer(c)
			count := len(d.Turns)
			if d.TotalTurns > count {
				count = d.TotalTurns
			}
			turns := fmt.Sprintf("%d turns", count)
			if count == 1 {
				turns = "1 turn"
			}
			ui.Text(c, turns).FontSize(11).TextColor(t.TextMuted)
		})
	})
}

func (a *App) sessionActions(c *ui.Context) {
	ui.Row(c).Padding(10, 28).AlignItems(ui.Center).Gap(8).Children(func() {
		ui.Spacer(c)
		files := ui.Button(c, "文件").Padding(4, 9).FontSize(11.5).Tooltip("展开或收起文件栏")
		if a.filePane != nil && !a.filePane.listCollapsed {
			files.Background(c.Theme().Selection)
		}
		if files.Clicked() {
			a.toggleFileList()
		}
		a.terminalButton(c)
	})
}

// terminalButton hands the session to its own CLI in a new terminal window. It
// sits at the tab bar's right edge, where the raw and activity views used to
// be: the way to keep working on a conversation outside the window.
func (a *App) terminalButton(c *ui.Context) {
	if a.detail == nil {
		return
	}
	t := c.Theme()
	btn := ui.Row(c).Gap(5).AlignItems(ui.Center).Padding(3, 9).Radius(6).
		Tooltip("在终端里接管这个对话")
	if btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		color := t.TextMuted
		if btn.Hovered() {
			color = t.Text
		}
		ui.Icon(c, terminalMark).Size(12, 12).TextColor(color)
		ui.Text(c, "终端").FontSize(11.5).TextColor(color)
	})
	if btn.Clicked() {
		a.openTerminal()
	}
}

// openTerminal asks the source to hand the open session to its own CLI in a new
// terminal window. It runs off the UI thread: finding the CLI's arguments and
// opening the terminal can each take a moment.
func (a *App) openTerminal() {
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
	a.quoteText = ""
	d := a.detail
	if a.completions.rendered != d && len(a.completions.unread) > 0 {
		// The new transcript has no visible range until this frame is laid out.
		c.AnimationFrame()
	}
	a.readVisibleCompletions()
	a.completions.rendered = d
	if target := a.completions.target; target.Session == d.Session.Key {
		for i, turn := range d.Turns {
			if turn.ID == target.TurnID {
				a.chat.FollowEnd = false
				a.chat.ScrollTo(i, ui.End)
				a.scrollToLast = false
				a.completions.target = source.TurnCompletion{}
				break
			}
		}
		if a.completions.target.TurnID != "" {
			ui.Text(c, "正在等待目标轮次同步…").FontSize(11).TextColor(c.Theme().TextMuted)
		}
	}
	turns := a.conversationTurns(d)
	v := transcriptView{detail: d, md: &a.md, branches: forkPoints(d)}
	a.conversationList(c, d.Session.Key, len(turns), func(i int) any {
		return turnKey(turns[i], i)
	}, func(i int) {
		a.turn(c, v, turns[i])
	})
	a.autoloadEarlier(len(turns))
}

func (a *App) conversationTurns(d *model.Detail) []*model.Turn {
	// A message sent from here joins the list before the transcript has it.
	turns := d.Turns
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

func (a *App) conversationList(c *ui.Context, feedKey string, count int, key func(int) any, row func(int)) {
	a.quoteText = ""
	a.chat.Key = key
	a.chat.FollowAnimation = &ui.Smooth
	if a.scrollToLast {
		// Opening a session starts at its newest message, not at the top of
		// its last turn: a long reply should show its end.
		a.chat.FollowEnd = true
		a.chat.ScrollToEnd()
		a.scrollToLast = false
	}

	transcript := ui.Column(c).Grow(1)
	transcript.Children(func() {
		list := ui.List(c, &a.chat, count, row).Grow(1).Padding(22, 44).Gap(26)
		if count == 0 {
			list.Children(func() {
				ui.Text(c, "这个 session 还没有事件").FontSize(12).TextColor(c.Theme().TextMuted)
			})
		}
		// Reading up to the top of the pane loads the next page by itself. The
		// note floats over the first rows instead of taking their place: a page
		// loading in must not move the rows being read.
		if feed := a.conversationFeed; feed != nil && feed.key == feedKey {
			switch {
			case (feed.loading || feed.paging) && feed.hasEarlier:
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
						if feed.previous > 0 {
							a.loadEarlier(a.src.(windowFollower), feed)
						} else {
							a.startConversationFeed(a.src.(windowFollower), feed.key, feed.tail)
						}
					}
				})
			}
		}
		// Scrolling up leaves the list at the line the user is reading; this
		// brings it back to the newest one without hunting for the end.
		if !a.chat.FollowEnd {
			ui.Row(c).FillWidth().Justify(ui.End).Padding(0, 44, 6, 44).Children(func() {
				btn := ui.Text(c, "↓ 回到底部").FontSize(10).TextColor(c.Theme().Text).
					Padding(3, 8).Radius(6).Background(tint(c.Theme().Text, 0.06))
				if btn.Hovered() {
					btn.Background(tint(c.Theme().Text, 0.1))
				}
				if btn.Clicked() {
					a.chat.FollowEnd = true
					a.chat.ScrollToEnd()
				}
			})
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
	return &model.Turn{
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
func forkPoints(d *model.Detail) map[*model.Block]string {
	out := make(map[*model.Block]string)
	last := ""
	for _, t := range d.Turns {
		for _, b := range t.Blocks {
			switch b.Kind {
			case model.BlockUser:
				out[b] = last
			case model.BlockAssistant:
				if b.NativeID != "" {
					out[b] = b.NativeID
				}
			}
			if b.NativeID != "" {
				last = b.NativeID
			}
		}
	}
	return out
}

type transcriptView struct {
	detail   *model.Detail
	md       *markdown.Options
	branches map[*model.Block]string
}

const conversationWidth = 840

func (a *App) turn(c *ui.Context, v transcriptView, t *model.Turn) {
	// A turn is folded by default, running or not: the prompts and every
	// message the agent wrote are the conversation; the thinking and tools
	// between them are on demand. A turn left unfinished before a restart can
	// be folded too, because its state no longer decides whether the fold
	// exists.
	running := a.turnRunning(t, v.detail)
	// While a turn runs, every reply streams in and stays visible. Once it
	// ends, only the final answer stays out: the replies that came before it
	// fold away with the work, so a steered turn does not read as one long
	// wall of text.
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

	column := ui.Column(c).FillWidth().MaxWidth(conversationWidth).AlignSelf(ui.Center).Gap(11)
	column.Children(func() {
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

// trace is one disclosure: the status line is its header, and expanding it
// shows the work under the header, before the answer. The header, the list
// and the bottom-left collapse button all change the same state, so a turn
// cannot have half of its working open.
func (a *App) trace(c *ui.Context, v transcriptView, t *model.Turn, running bool, hidden []*model.Block) {
	tm := c.Theme()
	elapsed := turnElapsed(t, running)
	foldable := len(hidden) > 0
	if elapsed == "" && !running && !foldable {
		return
	}
	if compactOnly(t) {
		// The conversation already shows the compaction as its own line; a
		// status header over it would only repeat that.
		return
	}
	// The work reads as a quiet aside, the way the reference client shows a
	// thought: one small muted line at the message's left edge, no chip.
	row := ui.Row(c).Gap(5).AlignItems(ui.Center).AlignSelf(ui.Start).
		Padding(1, 0).Tooltip(turnTitle(t, running))
	if foldable && row.Hovered() {
		row.Background(tint(tm.Text, 0.04))
	}
	row.Children(func() {
		switch {
		case running && len(t.Blocks) > 0 && t.Blocks[len(t.Blocks)-1].Kind == model.BlockWriterWait:
			ui.Text(c, t.Blocks[len(t.Blocks)-1].Text).FontSize(11.5).TextColor(tm.Warning)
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
		case elapsed != "":
			ui.Text(c, "用时 "+elapsed).FontSize(11.5).TextColor(tm.TextMuted)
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
		t.Open = !t.Open
	}
	if !foldable || !t.Open {
		return
	}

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
				t.Open = false
			}
		})
	})
}

// stepsLabel names what the fold holds, the way the desktop clients do:
// "运行了命令、已搜索网页" rather than a count of opaque items.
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
	case model.BlockNotice, model.BlockWriterWait:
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
				a.toolDetails(c, v.detail.Session.Key, b.Tool)
			}
		case model.BlockAssistant:
			a.markdownParts(c, v, b.Text, b.Parts, false)
		case model.BlockThinking, model.BlockNotice, model.BlockWriterWait:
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
		case model.BlockUser, model.BlockError, model.BlockCompact, model.BlockWatch:
			// A compaction and a watch notification keep their own line in the
			// conversation instead of folding away with the work around them.
			continue
		case model.BlockAssistant:
			if !foldReplies || b == final {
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

func runningTool(t *model.Turn) *model.Tool {
	for i := len(t.Blocks) - 1; i >= 0; i-- {
		b := t.Blocks[i]
		if b.Kind == model.BlockTool && b.Tool != nil && b.Tool.Status == "pending" {
			return b.Tool
		}
	}
	return nil
}

// messageMeta shows the time and the quote, copy and branch actions. It is always there,
// under the message, so hovering cannot move the conversation under the
// pointer as a row that comes and goes would.
func (a *App) messageMeta(c *ui.Context, v transcriptView, b *model.Block, draft string, alignEnd bool, text string) {
	tm := c.Theme()
	row := ui.Row(c).Gap(2).AlignItems(ui.Center)
	if alignEnd {
		row.Justify(ui.End)
	} else {
		row.AlignSelf(ui.Start)
	}
	row.Children(func() {
		ui.Text(c, clock(b.Time)).FontSize(9.5).TextColor(tm.TextMuted).Padding(0, 3, 0, 0)
		if strings.TrimSpace(text) != "" {
			quote := ui.Text(c, "引用").FontSize(9.5).TextColor(tm.TextMuted).
				Padding(2, 3).Radius(4).Tooltip("引用整条消息")
			if quote.Hovered() {
				quote.Background(tm.SurfaceHover).TextColor(tm.Text)
			}
			if quote.Clicked() {
				a.pinQuote(text)
			}
		}
		a.iconAction(c, copyMark, "复制", func() {
			c.WriteClipboard(text)
			a.receipt = "已复制"
		})
		s, branchAt := v.detail.Session, v.branches[b]
		if !completionOnly(s) && branchable(s.Engine, b.Kind, branchAt) {
			a.iconAction(c, branchMark, "从这里分支", func() {
				a.openForkChat(s, branchAt, draft)
			})
		}
	})
}

// branchable reports whether a message can start a branch. An agent reply
// needs a native message to keep, so only an engine that can fork at one
// offers it. A prompt opens the branch window with its text to edit; an engine
// that can only fork at the end still branches there.
func branchable(engineID, kind, at string) bool {
	driver, err := engine.Lookup(engineID)
	if err != nil {
		return false
	}
	caps := driver.Capabilities()
	if kind == model.BlockAssistant {
		return caps.ForkAt && at != ""
	}
	return caps.Fork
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
func userPrompt(t *model.Turn) string {
	for _, b := range t.Blocks {
		if b.Kind != model.BlockUser {
			continue
		}
		if body := promptText(b.Text); strings.TrimSpace(body) != "" {
			return body
		}
	}
	return ""
}

// promptText is a user message as typed: the harness's notes about attached
// pictures and files are metadata, not part of the prompt.
func promptText(text string) string {
	body, _ := splitImageFiles(text)
	body, _ = splitFileAttachments(body)
	return body
}

// splitImageFiles separates the harness's picture note from what the user
// typed: a "Local image files, to read with the Read tool:" line and the
// paths under it are metadata, and the pictures are shown instead.
func splitImageFiles(text string) (string, []string) {
	return splitPathNote(text, "Local image files, to read with the Read tool:")
}

// messageImages shows the pictures a message came with, as thumbnails. A file
// that is gone by now falls back to its name, so the message still says what
// was attached.
func (a *App) messageImages(c *ui.Context, s model.Session, paths []string) {
	a.messageImagesFrom(c, s, paths, false)
}

func (a *App) messageImagesFrom(c *ui.Context, s model.Session, paths []string, draft bool) {
	if len(paths) == 0 {
		return
	}
	tm := c.Theme()
	// A message rarely carries more than a few pictures; more would run past
	// the bubble, so the rest are counted.
	const maxShown = 3
	shown := paths
	if len(shown) > maxShown {
		shown = shown[:maxShown]
	}
	ui.Row(c).Wrap().Gap(6).AlignItems(ui.Center).Children(func() {
		for _, path := range shown {
			var src ui.ImageSource
			if draft || !s.Remote {
				src = a.loadImage(path)
			}
			if src == nil {
				chip := ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(4, 8).Radius(6).
					Background(tm.SurfaceHover).Tooltip(path).Children(func() {
					ui.Icon(c, fileMark).Size(11, 11).TextColor(tm.TextMuted)
					ui.Text(c, filepath.Base(path)).FontSize(10).
						TextColor(tm.TextMuted).SingleLine()
				})
				if chip.Clicked() {
					a.openMessageImage(s, path, draft)
				}
				continue
			}
			w, h := ui.ImageSize(src)
			const maxW, maxH = 200, 140
			scale := float32(1)
			if w > maxW {
				scale = maxW / w
			}
			if h*scale > maxH {
				scale = maxH / h
			}
			width, height := w*scale, h*scale
			thumb := ui.Column(c).Width(width).Height(height).Radius(7).Clip().
				Background(tm.SurfaceHover).Tooltip(filepath.Base(path)).Children(func() {
				ui.Image(c, src).Width(width).Height(height).Fit(ui.Contain)
			})
			if thumb.Clicked() {
				a.openMessageImage(s, path, draft)
			}
		}
		if rest := len(paths) - len(shown); rest > 0 {
			more := ui.Row(c).Padding(4, 8).Radius(6).Background(tm.SurfaceHover).
				Tooltip(strings.Join(paths[maxShown:], "\n")).Children(func() {
				ui.Text(c, fmt.Sprintf("+%d", rest)).FontSize(11).
					TextColor(tm.TextMuted)
			})
			if more.Clicked() {
				a.showConversationFiles(s)
			}
		}
	})
}

func (a *App) openMessageImage(s model.Session, path string, draft bool) {
	if draft {
		a.openTarget(path)
	} else {
		a.openSessionFile(s, path)
	}
}

// loadImage decodes a picture once and keeps it; a transcript is rebuilt on
// every refresh, and decoding on each build would be felt.
func (a *App) loadImage(path string) ui.ImageSource {
	if src, ok := a.images[path]; ok {
		return src
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	src, err := ui.DecodeImage(data)
	if err != nil {
		return nil
	}
	a.images[path] = src
	return src
}

func (a *App) block(c *ui.Context, v transcriptView, b *model.Block) {
	t := c.Theme()
	colors := a.colors(c)
	switch b.Kind {
	case model.BlockUser:
		// The prompt is a light-gray bubble on the right. Pictures take the
		// place of the paths the CLI records for them, and the message's
		// actions sit under it.
		body, images := splitImageFiles(b.Text)
		body, files := splitFileAttachments(body)
		parts := b.Parts
		if len(parts) > 0 && len(files) > 0 {
			parts = append([]engine.MessagePart(nil), parts...)
			for i := range parts {
				if parts[i].Type == "text" {
					parts[i].Text, _ = splitFileAttachments(parts[i].Text)
				}
			}
		}
		col := ui.Column(c).FillWidth().Gap(3)
		col.Children(func() {
			ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
				ui.Column(c).MaxWidthPercent(72).Padding(9, 13).Radius(12).
					Background(colors.bubble).Gap(6).Children(func() {
					if len(b.Parts) == 0 {
						a.messageImagesFrom(c, v.detail.Session, images, b.Streaming)
					}
					for _, path := range files {
						file := ui.Text(c, filepath.Base(path)).FontSize(12).
							TextColor(t.Text).Padding(3, 8).Radius(6).
							Background(t.SurfaceHover).Tooltip(path)
						if file.Clicked() {
							a.openSessionFile(v.detail.Session, path)
						}
					}
					a.markdownParts(c, v, body, parts, false)
				})
			})
			if b.Streaming {
				ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
					ui.Text(c, b.SendState).FontSize(10).TextColor(t.TextMuted).Padding(0, 3, 0, 0)
				})
			} else {
				a.messageMeta(c, v, b, body, true, body)
			}
		})

	case model.BlockAssistant:
		// The answer is plain text on the canvas, as in the reference client:
		// no bubble and no byline, so the writing itself is the reply.
		ui.Column(c).FillWidth().Gap(5).Children(func() {
			a.markdownParts(c, v, b.Text, b.Parts, b.Streaming)
			if b.Streaming {
				ui.Text(c, "生成中…").FontSize(10).TextColor(t.TextMuted).Padding(2, 0)
			}
			if !b.Streaming {
				a.messageMeta(c, v, b, "", false, b.Text)
			}
		})

	case model.BlockThinking:
		ui.Collapsible(c, "思考过程", &b.Open, func() {
			ui.Text(c, b.Text).FontSize(12).TextColor(t.TextMuted).FillWidth()
		}).MaxWidthPercent(84).AlignSelf(ui.Start)

	case model.BlockTool:
		a.toolBlock(c, v.detail.Session.Key, b)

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
		// A writer conflict is a send that did not start, not a broken turn: show
		// it as a warning so the session still reads as usable.
		color, label := t.Danger, "错误"
		if engine.IsWriterConflict(b.Text) {
			color, label = t.Warning, "未发送"
		}
		ui.Column(c).FillWidth().Gap(4).Padding(8, 10).Radius(6).
			Border(1, color).Children(func() {
			ui.Text(c, label).FontSize(10).Bold().TextColor(color)
			ui.Text(c, b.Text).FontSize(12).TextColor(color).FillWidth()
			if hint := errorHint(b.Text); hint != "" {
				ui.Text(c, hint).FontSize(11).TextColor(t.TextMuted).FillWidth()
			}
		})
	}
}

func (a *App) toolBlock(c *ui.Context, key string, b *model.Block) {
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
				a.toolDetails(c, key, tool)
			}
		})
}

func (a *App) toolDetails(c *ui.Context, key string, tool *model.Tool) {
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
			editor.DiffView(c, a.diffState(key, tool)).FillWidth().Clip()
		} else if tool.Input != "" && tool.Command == "" {
			ui.Text(c, "参数").FontSize(10).Bold().TextColor(t.TextMuted)
			a.code(c, tool.Input)
		}

		switch {
		case len(tool.OutputParts) > 0:
			ui.Text(c, "输出").FontSize(10).Bold().TextColor(t.TextMuted)
			for _, part := range tool.OutputParts {
				if part.Type == "image" {
					a.transcriptImage(c, key, part.AttachmentID, part.Status)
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

// composerPanel is the floating card both composers are drawn in — the one in
// a conversation and the one on the new-chat page — so starting a conversation
// and continuing one look like the same input.
func composerPanel(c *ui.Context, maxWidth float32) ui.Element {
	t := c.Theme()
	return ui.Column(c).FillWidth().MaxWidth(maxWidth).AlignSelf(ui.Center).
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

	pad := float32(44)
	narrow := false
	if a.filePane != nil {
		pad = 12
		width, _ := c.Size()
		if width-a.sidebarWidth >= 680 {
			width -= a.sidebarWidth
		}
		narrow = width*a.fileSplit/100 < 570
	}
	ui.Column(c).Padding(12, pad, 20, pad).Children(func() {
		a.agentActions(c)
		// One floating card holds the text and its actions, as the desktop
		// clients do: the input has no look of its own, and the border is the
		// card's. Its fill is the pane's own white, so the card reads by its
		// edge and its lift rather than by a tint.
		// The composer is as wide as the transcript column it answers, and
		// centered on it, so the eye stays on one measure instead of
		// spanning the whole pane.
		panel := composerPanel(c, 840)
		panel.Children(func() {
			preparing := a.reviews.key == s.Key
			for _, p := range a.pendings(s.Key) {
				a.queuedRow(c, p)
			}
			a.reviewForm(c, s)
			if !preparing {
				a.quoteBar(c)
				a.quoteCards(c)
			}
			if len(a.attachments) > 0 {
				a.attachmentRow(c)
			}
			if a.sendErr != "" {
				ui.Text(c, a.sendErr).FontSize(10).TextColor(t.Danger).SingleLine().
					Tooltip(a.sendErr)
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
						if command, args, ok := slashCommandAt(commands, k.Text()); ok {
							k.SetText("")
							a.draft = ""
							a.slash = slashState{}
							a.invalidate()
							command.run(args)
							return true
						}
						// The command may follow ordinary text, which stays in
						// the draft as the message it applies to.
						if command, args, rest, ok := embeddedSlashCommand(commands, k.Text()); ok {
							k.SetText(rest)
							a.draft = rest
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
			}

			hasDraft := strings.TrimSpace(a.draft) != "" || !preparing && (len(a.quotes) > 0 || len(a.attachments) > 0)
			canSend := !inflight && hasDraft && (!preparing || (a.reviews.form != nil && !a.reviews.busy))
			running := sending || s.Active
			// With nothing typed, the round button stops the running turn
			// instead of sending: there is nothing to send, and stopping is the
			// action that means something then.
			stopping := !preparing && !hasDraft && !inflight && running
			location := func() {
				a.attachButton(c)
				a.pasteImageButton(c)
				a.composerWorkspaceLine(c, s)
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
				} else {
					a.sendButton(c, canSend)
				}
			}
			row := func() ui.Element { return ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Height(30) }
			if narrow {
				row().Children(location)
				row().Children(func() {
					ui.Spacer(c)
					controls()
				})
			} else {
				row().Children(func() {
					location()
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

// stopButton ends the running turn. It takes the send button's place while
// the composer is empty: with nothing to send, stopping is the useful action.
func (a *App) stopButton(c *ui.Context, key string) {
	t := c.Theme()
	busy := a.stopping[key]
	btn := ui.Row(c).Width(30).Height(30).Radius(15).
		Justify(ui.Center).AlignItems(ui.Center).Background(t.SurfaceHover).
		Tooltip("停止当前 turn；排队的消息会继续发送")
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
		text = p.Quotes[0]
	}
	label := oneLine(text, 60)
	if label == "" {
		label = fmt.Sprintf("附件 · %d", len(p.Attachments))
	}
	ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Padding(6, 10).Radius(7).
		Background(t.Surface).Children(func() {
		ui.Text(c, "已排队").FontSize(10).FontWeight(600).TextColor(t.TextMuted)
		ui.Text(c, label).FontSize(11).SingleLine().Grow(1).Tooltip(text)
		if p.TurnID == "" {
			return
		}
		if a.steering == p.TurnID || a.pendingBusy == p.TurnID {
			ui.Text(c, "处理中…").FontSize(10).TextColor(t.TextMuted)
			return
		}
		if !p.Uneditable {
			a.queueIcon(c, pencilMark, "编辑", t.TextMuted, func() { a.editPending(p) })
		}
		a.queueIcon(c, trashMark, "删除", t.Danger, func() { a.deletePending(p) })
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
