package view

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

type asideSource interface {
	AnswerAside(context.Context, model.Session, string) (string, error)
}

type btwQuestion struct {
	key, question, answer, failure string
	busy, collapsed                bool
	cancel                         context.CancelFunc
	scroll                         ui.ScrollState
	renderer                       markdown.Options
}

func (a *App) closeBTW() {
	if p := a.btw; p != nil {
		p.cancel()
		a.btw = nil
	}
}

func (a *App) askBTW(question string) {
	question = strings.TrimSpace(question)
	if a.detail == nil {
		return
	}
	if question == "" {
		a.draft = "/btw "
		a.slashCaret = len(a.draft)
		a.invalidate()
		return
	}
	s := a.detail.Session
	src, ok := a.src.(asideSource)
	if s.Remote || !ok || a.btw != nil && a.btw.busy {
		a.draft = "/btw " + question
		a.sendErr = "临时提问仅支持本机会话"
		if a.btw != nil && a.btw.busy {
			a.sendErr = "临时提问正在回答中，关闭后可重新提问"
		}
		a.invalidate()
		return
	}
	a.closeBTW()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	p := &btwQuestion{key: s.Key, question: question, cancel: cancel, busy: true}
	a.btw = p
	a.sendErr = ""
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		defer cancel()
		answer, err := src.AnswerAside(ctx, s, question)
		a.onMain(func() {
			if a.btw != p || a.selected != p.key {
				return
			}
			p.busy = false
			if err != nil {
				p.failure = err.Error()
			} else {
				p.answer = answer
			}
			a.invalidate()
		})
	}()
	a.invalidate()
}

func (a *App) btwView(c *ui.Context) {
	p := a.btw
	if p == nil || p.key != a.selected {
		return
	}
	t := c.Theme()
	ui.Column(c).FillWidth().MaxWidth(conversationWidth).AlignSelf(ui.Center).Padding(8, 12).Margin(0, 0, 8, 0).
		Radius(12).Background(t.Surface).Border(1, t.Border).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(7).Children(func() {
			ui.Text(c, "/btw").FontSize(12).Bold().TextColor(contextUsageColor(0))
			ui.Text(c, p.question).FontSize(12).Grow(1).MinWidth(0).SingleLine().Tooltip(p.question)
			if p.busy {
				ui.Spinner(c).Size(13, 13).Label("正在临时提问")
			}
			if p.answer != "" && fileButton(c, "复制", "复制临时回答").Clicked() {
				c.WriteClipboard(p.answer)
				c.Toast("已复制临时回答")
			}
			icon := chevronUpMark
			if p.collapsed {
				icon = chevronDownMark
			}
			if a.headerGlyph(c, icon, "展开或收起临时回答", t.TextMuted, false).Clicked() {
				p.collapsed = !p.collapsed
			}
			if fileButton(c, "×", "关闭临时提问").Tooltip("关闭并取消临时提问").Clicked() {
				a.closeBTW()
			}
		})
		if a.btw != p || p.collapsed || p.busy {
			return
		}
		switch {
		case p.failure != "":
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Text(c, p.failure).FontSize(11).TextColor(t.Warning).Grow(1).MinWidth(0).MaxLines(2).Tooltip(p.failure)
				if fileButton(c, "重试", "重试临时提问").Clicked() {
					a.askBTW(p.question)
				}
			})
		default:
			_, h := c.Size()
			p.renderer.Theme = a.md.Theme
			p.renderer.ShareSelection = true
			p.renderer.LoadImage = func(string) (ui.ImageSource, error) { return nil, os.ErrNotExist }
			ui.Scroll(c).FillWidth().MaxHeight(min(210, h*.24)).TrackScroll(&p.scroll).Children(func() {
				markdown.View(c, p.answer, &p.renderer).FillWidth()
			})
		}
	})
}
