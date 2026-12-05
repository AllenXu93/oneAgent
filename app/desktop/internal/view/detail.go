package view

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/resources"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/turnview"
	"github.com/egoist/mygo/ui"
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
			a.sessionWorkspaceLine(c, s)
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
			ui.Text(c, fmt.Sprintf("%d 轮", count)).FontSize(11).TextColor(t.TextMuted).SingleLine()
		})
	})
}

func (a *App) sessionActions(c *ui.Context) {
	ui.Row(c).Padding(10, 28).AlignItems(ui.Center).Gap(8).Children(func() {
		ui.Spacer(c)
		a.paperBookmarkButton(c)
		if a.theme == paperPalette {
			if ui.Button(c, "专注阅读").Padding(4, 9).FontSize(11.5).Clicked() {
				a.readingSession = a.selected
			}
		}
		if sessionID := sessionCopyID(a.detail.Session); sessionID != "" {
			if ui.Button(c, "复制会话 ID").Padding(4, 9).FontSize(11.5).Tooltip(sessionID).Clicked() {
				copyText(sessionID)
			}
		}
		files := ui.Button(c, "文件").Padding(4, 9).FontSize(11.5).Tooltip("展开或收起文件栏")
		if a.filePane != nil && !a.filePane.listCollapsed {
			files.Background(c.Theme().Selection)
		}
		if files.Clicked() {
			a.toggleFileList()
		}
		term := ui.Button(c, "终端").Padding(4, 9).FontSize(11.5).Tooltip("打开或关闭会话下方的终端")
		if a.terminals[a.selected] != nil {
			term.Background(c.Theme().Selection)
		}
		if term.Clicked() {
			a.toggleTerminal()
		}
	})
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
	if a.filePane != nil || a.resultReviewOpen() {
		return 12
	}
	if a.theme == paperPalette {
		return 24
	}
	return 44
}

func (a *App) conversationList(c *ui.Context, feedKey string, count int, key func(int) any, row func(int)) {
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
	if a.theme == paperPalette {
		colors := a.colors(c)
		transcript.LinearGradient(ui.LinearGradient{Angle: 158, Stops: []ui.GradientStop{
			{Color: colors.deskTop, At: 0}, {Color: colors.deskMiddle, At: 0.48}, {Color: colors.deskBottom, At: 1},
		}})
	}
	transcript.Children(func() {
		a.beginPaperList(c, count, key, feedKey)
		list := ui.List(c, &a.chat, count, func(i int) {
			a.paper.row = paperRow(key(i))
			row(i)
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
		}).Grow(1).Padding(22, a.conversationSidePadding()).Gap(26)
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
		// button appears exactly when there is somewhere to go back to.
		if !a.chat.AtEnd() && !a.scrollToLast {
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
		a.turnNavigator(c, count)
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
	ui.Column(c).Absolute().Right(8).Top(0).Bottom(0).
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
