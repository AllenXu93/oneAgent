package view

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/egoist/mygo/ui"
)

type reviewTimeline struct {
	key, revision, failure string
	events                 []daemonapi.ReviewEvent
	scroll                 ui.ScrollState
}

func (a *App) loadReviewTimeline(s model.Session) {
	src, ok := a.src.(reviewSource)
	if !ok || s.ReviewRevision == "" {
		a.reviews.timeline = nil
		return
	}
	p := &reviewTimeline{key: s.Key, revision: s.ReviewRevision}
	if prev := a.reviews.timeline; prev != nil && prev.key == s.Key {
		p.events, p.scroll = prev.events, prev.scroll
	}
	a.reviews.timeline = p
	a.background(func() {
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		result, err := src.Review(ctx, daemonapi.ReviewAction{Action: "loop-status", Key: s.Key})
		a.onMain(func() {
			if a.reviews.timeline != p {
				return
			}
			if err != nil {
				p.failure = err.Error()
			} else if len(result.Timeline) == 0 {
				p.failure = "暂无评审记录"
			} else {
				if p.scroll.Y >= p.scroll.MaxY {
					p.scroll.Y = math.MaxFloat32
				}
				p.events = result.Timeline
			}
			a.invalidate()
		})
	})
}

func (a *App) reviewProgress(c *ui.Context, s model.Session) {
	t := c.Theme()
	p := a.reviews.timeline
	if s.ReviewRevision == "" {
		if s.ReviewStatus != "" {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Text(c, s.ReviewStatus).FontSize(11.5).TextColor(t.TextMuted).Grow(1).MinWidth(0).SingleLine().Tooltip(s.ReviewStatus)
				if p != nil && p.key != s.Key && !s.Remote {
					for _, e := range p.events {
						if e.ManagedID == s.ManagedID {
							if iconAction(c, backMark, "返回评审过程", "返回评审过程").Clicked() {
								a.openSession(p.key)
							}
							break
						}
					}
				}
			})
		}
		return
	}
	expanded := p != nil && p.key == s.Key
	panel := ui.Column(c).FillWidth().MaxWidth(a.chatWidth()).AlignSelf(ui.Center).Radius(10).Margin(0, 0, 5, 0)
	if expanded {
		panel.Background(t.Surface).Border(1, t.Border).Padding(3)
	}
	panel.Children(func() {
		head := ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(7).Radius(7).Padding(4, 7)
		if head.Hovered() {
			head.Background(t.SurfaceHover)
		}
		head.Children(func() {
			icon, label := chevronRightMark, "展开过程"
			if expanded {
				icon, label = chevronDownMark, "收起过程"
			}
			ui.Icon(c, icon).Size(8, 8).TextColor(t.TextMuted)
			ui.Text(c, s.ReviewStatus).FontSize(12).Grow(1).MinWidth(0).SingleLine().Tooltip(s.ReviewStatus + " · /review status · /review stop · /review resume")
			ui.Text(c, label).FontSize(11.5).TextColor(t.TextMuted)
		})
		if head.Clicked() {
			if expanded {
				a.reviews.timeline = nil
			} else {
				a.loadReviewTimeline(s)
			}
			return
		}
		if !expanded {
			return
		}
		if p.failure != "" {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Text(c, p.failure).FontSize(11).TextColor(t.Warning).Grow(1).MinWidth(0).SingleLine().Tooltip(p.failure)
				if fileButton(c, "重试", "重新读取评审过程").Clicked() {
					a.loadReviewTimeline(s)
				}
			})
			return
		}
		if p.events == nil {
			ui.Text(c, "正在读取评审过程…").FontSize(11).TextColor(t.TextMuted)
			return
		}
		_, h := c.Size()
		ui.Scroll(c).FillWidth().MaxHeight(min(210, h*.24)).TrackScroll(&p.scroll).Children(func() {
			ui.Column(c).FillWidth().Children(func() {
				round := 0
				for _, e := range p.events {
					if e.Kind == "fix" {
						round++
					}
					a.reviewEventRow(c, e, round)
				}
			})
		})
	})
}

func reviewEventTitle(kind string, round int) string {
	switch kind {
	case "review":
		return "开始评审"
	case "changes":
		return "提出修改意见"
	case "fix":
		return "开始修复"
	case "ready":
		return "修复完成"
	case "recheck":
		return "开始复验"
	case "pass":
		if round > 0 {
			return "复验通过"
		}
		return "评审通过"
	case "paused":
		return "评审暂停"
	case "stopped":
		return "评审停止"
	case "resume":
		return "恢复评审"
	}
	return kind
}

func (a *App) reviewEventRow(c *ui.Context, e daemonapi.ReviewEvent, round int) {
	t := c.Theme()
	var target model.Session
	for _, s := range a.sessions {
		if !s.Remote && s.ManagedID != "" && s.ManagedID == e.ManagedID {
			target = s
			break
		}
	}
	row := ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(9).Radius(6).Padding(4, 8)
	if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Text(c, e.At.Local().Format("15:04:05")).FontSize(11).TextColor(t.TextMuted)
		if target.Key != "" {
			ui.Text(c, engineLabel(target.Engine)).FontSize(11.5).Width(52).TextColor(t.TextMuted)
		}
		ui.Text(c, reviewEventTitle(e.Kind, round)).FontSize(12)
		if round > 0 && (e.Kind == "fix" || e.Kind == "ready" || e.Kind == "recheck") {
			ui.Text(c, fmt.Sprintf("第 %d 轮", round)).FontSize(11).TextColor(t.TextMuted)
		}
		ui.Text(c, e.Reason).Grow(1).MinWidth(0).SingleLine().FontSize(11).TextColor(t.TextMuted).Tooltip(e.Reason)
		if target.Key != "" && e.TurnID != "" {
			ui.Icon(c, chevronRightMark).Size(8, 8).TextColor(t.TextMuted)
		}
	})
	if row.Clicked() {
		if target.Key == "" || e.TurnID == "" {
			c.Toast("对应的会话或消息暂不可用")
			return
		}
		a.openCompletion(source.TurnCompletion{Session: target.Key, TurnID: e.TurnID})
		a.reviews.jump = &reviewJump{ReviewEvent: e}
	}
}

type reviewJump struct {
	daemonapi.ReviewEvent
	revealed bool
}

// A completion notification can arrive before its transcript. For a historical
// review, stop paging once the idle session's entire history is loaded.
func (a *App) reviewHistoryLoaded(s model.Session) bool {
	if s.Active || a.detailLoading {
		return false
	}
	f := a.conversationFeed
	return f == nil || (f.key == s.Key && !f.loading && !f.paging && !f.summaryPending && !f.earlierAvailable())
}

// The list first materializes the turn. Align the individual message even
// when the final answer is much taller than the viewport.
func (a *App) revealReviewMessage(c *ui.Context, v transcriptView, b *model.Block, el ui.Element) {
	e := a.reviews.jump
	if e == nil || v.detail.Session.ManagedID != e.ManagedID || v.turn.ID != e.TurnID {
		return
	}
	if (e.Reply && b != finalReply(v.turn)) || (!e.Reply && b.Kind != model.BlockUser) {
		return
	}
	el.Radius(10).Border(1, c.Theme().Accent)
	if e.revealed {
		return
	}
	el.ScrollIntoView(ui.ScrollIntoViewOptions{Block: ui.ScrollStart})
	e.revealed = true
	if a.win != nil {
		time.AfterFunc(2*time.Second, func() {
			a.onMain(func() {
				if a.reviews.jump == e {
					a.reviews.jump = nil
					a.invalidate()
				}
			})
		})
	}
}
