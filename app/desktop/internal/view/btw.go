package view

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

type asideSource interface {
	AsideTurn(context.Context, model.Session, string, string, func(engine.Event)) (string, string, error)
}

type btwTurn struct {
	question, answer, failure string
}

type btwQuestion struct {
	key, branch, draft     string
	turns                  []btwTurn
	busy, collapsed, focus bool
	cancel                 context.CancelFunc
	list                   ui.ListState
	renderer               markdown.Options
	ratio                  float32
}

func (a *App) closeBTW() {
	if p := a.btw; p != nil {
		if p.cancel != nil {
			p.cancel()
		}
		a.btw = nil
		a.invalidate()
	}
}

func (a *App) btwVisible() bool {
	p := a.btw
	return p != nil && !p.collapsed && p.key == a.selected && a.detail != nil && a.detail.Session.Key == p.key &&
		a.newChat == nil && a.settings == nil && a.assistant == nil && a.recap == nil && a.board == nil && a.reviews.overview.NativeID == "" && !a.isReadingPaper()
}

func (a *App) askBTW(question string) {
	question = strings.TrimSpace(question)
	if a.detail == nil {
		return
	}
	s := a.detail.Session
	_, ok := a.src.(asideSource)
	if s.Remote || !ok || s.Key != a.selected {
		if question != "" {
			a.draft = "/btw " + question
		}
		a.sendErr = "临时提问仅支持本机会话"
		a.invalidate()
		return
	}
	p := a.btw
	if p == nil || p.key != s.Key {
		a.closeBTW()
		p = &btwQuestion{key: s.Key, ratio: .57}
		a.btw = p
	}
	p.collapsed, p.focus = false, true
	a.sendErr = ""
	if question != "" && !a.submitBTW(p, question, false) {
		a.draft = "/btw " + question
		a.sendErr = "侧聊正在回答，请稍后再发送"
	}
	a.invalidate()
}

// Each side input targets the verified managed fork. Do not route it through
// sendWith, even for slash commands or while the parent is busy.
func (a *App) submitBTW(p *btwQuestion, text string, retry bool) bool {
	src, ok := a.src.(asideSource)
	text = strings.TrimSpace(text)
	if !ok || text == "" || a.btw != p || p.busy || a.selected != p.key || a.detail == nil || a.detail.Session.Key != p.key || a.detail.Session.Remote {
		return false
	}
	s, branch := a.detail.Session, p.branch
	if retry {
		p.turns[len(p.turns)-1] = btwTurn{question: text}
	} else {
		p.turns = append(p.turns, btwTurn{question: text})
	}
	turn := &p.turns[len(p.turns)-1]
	p.busy = true
	p.list.FollowEnd = true
	p.list.ScrollToEnd()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	p.cancel = cancel
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		// Coalesce token bursts before updating Markdown and remeasuring the row.
		var mu sync.Mutex
		var blocks []engine.Event
		var scheduled bool
		update := func(e engine.Event) {
			mu.Lock()
			defer mu.Unlock()
			blocks = turnview.MergeWindowEvent(blocks, e)
			if scheduled {
				return
			}
			scheduled = true
			time.AfterFunc(deltaFrame, func() {
				mu.Lock()
				var buf strings.Builder
				for _, block := range blocks {
					if buf.Len() > 0 {
						buf.WriteString("\n\n")
					}
					buf.WriteString(block.Text)
				}
				scheduled = false
				mu.Unlock()
				a.onMain(func() {
					if ctx.Err() != nil || a.btw != p || a.selected != p.key || !p.busy {
						return
					}
					turn.answer = buf.String()
					if !p.collapsed {
						if p.list.FollowEnd {
							p.list.ScrollToEnd()
						}
						a.invalidate()
					}
				})
			})
		}
		id, answer, err := src.AsideTurn(ctx, s, branch, text, update)
		stopped := ctx.Err() == context.Canceled
		cancel()
		a.onMain(func() {
			if a.btw != p || a.selected != p.key {
				return
			}
			p.busy = false
			p.cancel = nil
			switch {
			case stopped && err != nil:
				turn.failure = "已停止"
			case err != nil:
				turn.failure = err.Error()
			case id == "" || (branch != "" && id != branch):
				turn.failure = "无法确认侧聊分支，请重新打开侧聊"
			default:
				p.branch = id
				turn.answer = answer
			}
			if p.list.FollowEnd {
				p.list.ScrollToEnd()
			}
			a.invalidate()
		})
	}()
	a.invalidate()
	return true
}

func (a *App) btwCollapsed(c *ui.Context) {
	p := a.btw
	if p == nil || !p.collapsed || p.key != a.selected {
		return
	}
	t := c.Theme()
	ui.Row(c).FillWidth().MaxWidth(a.chatWidth()).AlignSelf(ui.Center).Gap(7).AlignItems(ui.Center).Padding(0, 6, 6, 6).Children(func() {
		ui.Text(c, "/btw").FontSize(12).FontWeight(600).TextColor(a.colors(c).action)
		label := "临时侧聊"
		if len(p.turns) > 0 {
			label = p.turns[len(p.turns)-1].question
		}
		ui.Text(c, label).FontSize(12).SingleLine().MinWidth(0).Grow(1).TextColor(t.TextMuted)
		if p.busy {
			ui.Spinner(c).Size(12, 12)
		}
		if iconAction(c, splitAgentMark, "展开或收起临时回答", "展开侧聊").Clicked() {
			p.collapsed = false
			p.focus = true
			a.invalidate()
		}
		if iconAction(c, xMark, "关闭临时提问", "关闭侧聊并取消当前请求").Clicked() {
			a.closeBTW()
		}
	})
}

func (a *App) btwPane(c *ui.Context, p *btwQuestion) {
	t := c.Theme()
	s := a.detail.Session
	c.Key(p.key)
	ui.Column(c).Fill().Clip().Background(t.Background).Children(func() {
		ui.Row(c).FillWidth().Height(50).Gap(8).Padding(0, 12, 0, 16).AlignItems(ui.Center).DragWindow().Children(func() {
			engineAvatar(c, s.Engine, 18)
			ui.Text(c, "侧聊").FontSize(14).FontWeight(600)
			ui.Text(c, "/btw").FontSize(12).TextColor(t.TextMuted)
			ui.Spacer(c)
			if iconAction(c, chevronDownMark, "展开或收起临时回答", "收起侧聊，保留草稿").Clicked() {
				p.collapsed = true
				a.invalidate()
			}
			if iconAction(c, xMark, "关闭临时提问", "关闭侧聊并取消当前请求").Clicked() {
				a.closeBTW()
			}
		})
		ui.Divider(c)
		if len(p.turns) == 0 {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(9).Padding(18).Children(func() {
				ui.Icon(c, splitAgentMark).Size(22, 22).TextColor(t.TextMuted)
				ui.Text(c, "从当前对话分叉提问").FontSize(15).FontWeight(600)
				ui.Text(c, "后续追问留在同一分支，主对话继续运行。").FontSize(12).TextColor(t.TextMuted).TextAlign(ui.Center)
			})
		} else {
			if p.renderer.LinkMenu == nil {
				a.bindMessageLinks(c, &p.renderer, s)
			}
			p.renderer.Theme = a.md.Theme
			p.renderer.ShareSelection = true
			p.renderer.LoadImage = func(string) (ui.ImageSource, error) { return nil, os.ErrNotExist }
			ui.List(c, &p.list, len(p.turns), func(i int) {
				turn := p.turns[i]
				ui.Column(c).FillWidth().Gap(12).Padding(12, 0).Children(func() {
					ui.Column(c).AlignSelf(ui.End).MaxWidthPercent(88).Background(a.colors(c).bubble).Radius(12).Padding(9, 12).Children(func() {
						defer userMarkdown(&p.renderer)()
						markdown.View(c, turn.question, &p.renderer).FillWidth()
					})
					if turn.answer != "" {
						markdown.View(c, turn.answer, &p.renderer).FillWidth()
					}
					switch {
					case turn.failure != "":
						ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
							ui.Text(c, turn.failure).FontSize(12).TextColor(t.Warning).Grow(1).MinWidth(0).MaxLines(3).Tooltip(turn.failure)
							if i == len(p.turns)-1 && iconAction(c, refreshMark, "重试临时提问", "重试这条提问").Clicked() {
								a.submitBTW(p, turn.question, true)
							}
						})
					case p.busy && i == len(p.turns)-1:
						ui.Spinner(c).Size(14, 14).Label("正在临时提问")
					case turn.answer != "":
						if iconAction(c, copyMark, "复制临时回答", "复制回答").Clicked() {
							c.WriteClipboard(turn.answer)
							c.Toast("已复制临时回答")
						}
					}
				})
			}).Grow(1).MinHeight(0).FillWidth().Padding(6, 18, 12, 18)
		}
		ui.Column(c).FillWidth().Padding(8, 14, 18, 14).Children(func() {
			composerPanel(c).FillWidth().Padding(9, 10).Children(func() {
				input := a.composerInput(c, &p.draft, s.Engine).Lines(1, 4).Label("侧聊输入框").Placeholder("在侧聊中提问…")
				if p.focus {
					input.Focus()
					p.focus = false
				}
				input.OnTextKey(func(k ui.TextKey) bool {
					if k.Key == ui.KeyEnter && (k.Mods == 0 || k.Mods == ui.Ctrl) {
						if a.submitBTW(p, k.Text(), false) {
							k.SetText("")
							p.draft = ""
						}
						return true
					}
					return false
				})
				markdownButton := a.markdownTools(c, input, &p.draft)
				ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
					markdownButton()
					ui.Icon(c, branchMark).Size(13, 13).TextColor(t.TextMuted)
					ui.Text(c, "独立分支").FontSize(11.5).TextColor(t.TextMuted)
					ui.Spacer(c)
					if p.busy {
						if iconAction(c, stopMark, "停止侧聊", "只停止当前侧聊回复").Clicked() && p.cancel != nil {
							p.cancel()
						}
					} else {
						a.composerSend(c, "发送到侧聊", strings.TrimSpace(p.draft) != "", func() {
							if a.submitBTW(p, p.draft, false) {
								p.draft = ""
								p.focus = true
							}
						})
					}
				})
			})
		})
	})
}
