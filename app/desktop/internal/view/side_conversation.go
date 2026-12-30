package view

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// The peer has its own tail, scroll and cancellation. It never goes through
// applyEvents, which also mutates pending sends, draft echoes and read marks.
type sideConversation struct {
	session    model.Session
	cancel     context.CancelFunc
	list       ui.ListState
	events     []engine.Event
	history    *conversationFeed
	ctx        context.Context
	detail     *model.Detail
	notice     string
	revoked    bool
	matchShown bool
	anchor     string
	md         markdown.Options
}

func (t *sessionTabs) stopPreview() {
	if p := t.preview; p != nil {
		p.cancel()
		t.preview = nil
	}
}

func (a *App) startSideConversation(s model.Session) {
	ctx, cancel := context.WithCancel(context.Background())
	p := &sideConversation{session: s, cancel: cancel, ctx: ctx}
	a.tabs.preview = p
	src, live := a.src.(windowFollower)
	if !live {
		a.background(func() {
			events, err := a.src.Events(ctx, s.Key)
			a.onMain(func() {
				if a.tabs.preview != p {
					return
				}
				if err != nil {
					p.notice = "读取失败，请切换到主区重试"
					return
				}
				p.apply(source.ConversationWindow{Events: events, Reset: true})
			})
		})
		return
	}
	// Keep live updates separate from older pages loaded by the reader.
	var mu sync.Mutex
	var pending []source.ConversationWindow
	push := func(page source.ConversationWindow) {
		mu.Lock()
		defer mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		if len(pending) == 0 {
			time.AfterFunc(2*deltaFrame, func() {
				a.onMain(func() {
					mu.Lock()
					pages := pending
					pending = nil
					mu.Unlock()
					if a.tabs.preview != p {
						return
					}
					for _, frame := range pages {
						p.apply(frame)
					}
					if p.revoked {
						delete(a.details, s.Key)
						delete(a.costs, s.Key)
					}
				})
			})
		}
		pending = append(pending, page)
	}
	go func() {
		for ctx.Err() == nil {
			err := src.FollowWindow(ctx, s.Key, firstConversationPage, push)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				a.onMain(func() {
					if a.tabs.preview == p && !p.revoked {
						p.notice = "连接中断，正在重连…"
					}
				})
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}()
}

func (p *sideConversation) apply(page source.ConversationWindow) {
	if p.revoked {
		return
	}
	if page.Revoked {
		p.cancel()
		p.revoked = true
		p.events = nil
		p.history = nil
		p.detail = nil
		p.list = ui.ListState{}
		p.notice = "会话已删除或无权读取"
		return
	}
	if page.Events == nil && !page.Reset && len(page.Delta) == 0 {
		return
	}
	p.notice = ""
	if page.Cached {
		p.notice = "离线缓存"
	}
	rebuild := page.Events != nil || page.Reset || p.detail == nil
	if page.Events != nil || page.Reset {
		if page.Reset || p.history == nil || page.Previous != p.history.base {
			p.matchShown = false
			p.history = &conversationFeed{key: p.session.Key, base: page.Previous, previous: page.Previous, hasEarlier: page.HasEarlier}
		}
		p.events = slices.Clone(page.Events)
	}
	for _, e := range page.Delta {
		p.events = mergeRecent(p.events, e)
		if !rebuild && !present.ApplyDelta(p.detail, e) {
			rebuild = true
		}
	}
	if rebuild {
		if p.detail == nil || page.Reset {
			p.list.FollowEnd = true
			p.list.ScrollToEnd()
		}
		p.rebuild()
	}
}

func (p *sideConversation) rebuild() {
	events := p.events
	if h := p.history; h != nil && len(h.earlier) > 0 {
		events = engine.TranscriptWindow(slices.Concat(h.earlier, events))
	}
	p.detail = present.Detail(p.session, events)
}

// Search and assistant references share this reader. A new window or a
// revocation replaces the cursor owner, invalidating any outstanding page.
func (a *App) pagePreview(c *ui.Context, p *sideConversation) {
	h := p.history
	if h == nil || !h.hasEarlier || p.revoked {
		return
	}
	reader, ok := a.src.(earlierReader)
	if !ok || h.previous == 0 {
		ui.Text(c, "可在主区查看更早的消息").FontSize(12).TextColor(c.Theme().TextMuted).Padding(6, 12)
		return
	}
	if h.paging {
		ui.Text(c, "正在加载更早的消息…").FontSize(12).TextColor(c.Theme().TextMuted).Padding(6, 12)
		return
	}
	label := "加载更早的消息"
	if h.loadError != "" {
		label = "读取失败，点击重试"
	}
	clicked := ui.Button(c, label).AlignSelf(ui.Center).FontSize(12).Clicked()
	first, last := p.list.Visible()
	seek := p.anchor != "" && !p.matchShown
	if !clicked && (h.loadError != "" || !seek && (last < first || !h.pageAbove(first, last, len(p.detail.Turns)))) {
		return
	}
	a.loadPreviewHistory(p, reader)
}

func (a *App) loadPreviewHistory(p *sideConversation, reader earlierReader) {
	h := p.history
	before := h.previous
	h.paging = true
	a.background(func() {
		ctx, cancel := context.WithTimeout(p.ctx, 20*time.Second)
		defer cancel()
		page, err := readEarlierTurns(ctx, reader, h.key, before, firstConversationTurns)
		a.onMain(func() {
			if a.tabs.preview != p || p.revoked || p.history != h {
				return
			}
			defer a.invalidate()
			h.paging = false
			if err != nil || page.HasEarlier && (page.Previous == before || page.Previous == 0) {
				h.loadError = "读取失败"
				return
			}
			h.loadError = ""
			first := firstTurnKey(p.detail)
			h.previous, h.hasEarlier = page.Previous, page.HasEarlier
			h.earlier = slices.Concat(page.Events, h.earlier)
			p.rebuild()
			h.settle = firstTurnKey(p.detail) != first
			h.chain = len(page.Events) > 0
		})
	})
}

func (a *App) sideConversationView(c *ui.Context, p *sideConversation) {
	t := c.Theme()
	s := p.session
	title := tree.AgentLabel(s)
	if title == "" {
		title = "未命名会话"
	}
	ui.Column(c).Fill().Clip().Background(t.Background).Children(func() {
		ui.Row(c).FillWidth().Height(49).Gap(8).Padding(0, 12, 0, 18).AlignItems(ui.Center).Children(func() {
			engineAvatar(c, s.Engine, 19)
			ui.Text(c, title).Grow(1).MinWidth(0).Shrink(1).SingleLine().FontSize(14).FontWeight(600).Tooltip(title)
			if label := agentStateLabel(s); label != "" {
				color := statusColor(t, s.Status)
				if runningStatus(s.Status) {
					color = a.colors(c).action
				}
				badge(c, label, color, tint(color, .12))
			}
			if a.headerGlyph(c, xMark, "退出分屏", t.TextMuted, false).Tooltip("退出分屏，保留标签页").Clicked() {
				if a.assistant != nil {
					a.assistant.peerKey = ""
					a.tabs.stopPreview()
				} else {
					a.exitPair()
				}
			}
		})
		ui.Divider(c)
		h := a.tabs.searchHit
		if st := a.assistant; st != nil {
			h = nil
			if st.peerKey == s.Key && st.peerTurn != "" {
				h = &messageHit{key: s.Key, turn: st.peerTurn}
			}
		} else if p.revoked {
			a.tabs.searchHit = nil
			h = nil
		}
		if h != nil && h.key == s.Key && p.detail != nil {
			if p.anchor != h.turn {
				p.anchor = h.turn
				p.matchShown = false
			}
			if !p.matchShown {
				// The live side pane has a bounded tail. Anchor once so subsequent
				// deltas don't move the reader. Older hits keep their excerpt.
				if i := slices.IndexFunc(p.detail.Turns, func(turn *model.Turn) bool { return h.turn != "" && turn.ID == h.turn }); i >= 0 {
					p.list.FollowEnd = false
					p.list.ScrollTo(i, ui.Start)
					p.matchShown = true
				} else if a.assistant == nil {
					ui.Column(c).FillWidth().Padding(10, 16).Gap(4).Background(t.SurfaceHover).Children(func() {
						ui.Text(c, "匹配消息").FontSize(11).TextColor(t.TextMuted)
						messageExcerpt(c, *h, a.colors(c).action)
					})
				}
			}
		} else {
			p.anchor = ""
			p.matchShown = false
		}
		a.previewMessages(c, p)
		ui.Divider(c)
		ui.Row(c).Height(56).FillWidth().AlignItems(ui.Center).Gap(7).Padding(0, 16).Children(func() {
			ui.Icon(c, splitAgentMark).Size(14, 14).TextColor(t.TextMuted)
			ui.Text(c, "只读预览").FontSize(12).TextColor(t.TextMuted).Tooltip("上滑查看更早的消息，切换到主区可查看图片和工具调用")
			ui.Spacer(c)
			if ui.Button(c, "切换到主区").Background(a.colors(c).action).TextColor(t.Background).FontWeight(600).FontSize(12).Padding(6, 12).Disabled(p.revoked).Clicked() && a.tabs.preview == p {
				if a.assistant != nil {
					a.promoteAssistantSource(s.Key)
				} else {
					a.openSession(s.Key)
				}
			}
		})
	})
}

func (a *App) previewMessages(c *ui.Context, p *sideConversation) {
	t, s := c.Theme(), p.session
	if p.notice != "" {
		ui.Text(c, p.notice).FontSize(12).TextColor(t.Warning).Padding(8, 16)
	}
	if p.detail != nil {
		a.pagePreview(c, p)
	}
	if p.detail == nil || len(p.detail.Turns) == 0 {
		ui.Column(c).Grow(1).FillWidth().Center().Children(func() {
			if p.notice == "" {
				if p.detail == nil {
					ui.Spinner(c)
				} else {
					ui.Text(c, "暂无消息").TextColor(t.TextMuted)
				}
			}
		})
	} else {
		turns := p.detail.Turns
		if p.md.LinkMenu == nil {
			a.bindMessageLinks(c, &p.md, s)
		}
		p.md.Theme = a.md.Theme
		p.list.Key = func(i int) any { return turns[i].ID }
		ui.List(c, &p.list, len(turns), func(i int) {
			turn := turns[i]
			ui.Column(c).FillWidth().Gap(10).Padding(12, 0).Children(func() {
				for _, b := range conversationBlocks(turn) {
					switch b.Kind {
					case model.BlockUser:
						msg := engine.Messages(s.Engine).Decode(b.Text, false).Text
						if msg == "" {
							msg = "附件消息"
						}
						ui.Column(c).AlignSelf(ui.End).MaxWidthPercent(83).Background(a.colors(c).bubble).Radius(12).Padding(9, 12).Children(func() {
							label := ui.Text(c, msg).FontSize(13).Selectable()
							if a.display.Appearance.FontSize != 0 {
								label.FontSize(p.md.Theme.FontSize)
							}
							if a.display.Appearance.Monospace {
								label.Font("monospace")
							}
						})
					case model.BlockAssistant:
						if b.Text != "" {
							ui.Row(c).AlignItems(ui.Center).Gap(6).Padding(5, 0, 0, 0).Children(func() {
								engineAvatar(c, s.Engine, 14)
								ui.Text(c, engineLabel(s.Engine)).FontSize(11.5).FontWeight(600).TextColor(t.TextMuted)
								ui.Text(c, clock(b.Time)).FontSize(11).TextColor(t.TextMuted)
							})
							markdown.View(c, b.Text, &p.md).FillWidth()
						}
					case model.BlockError:
						ui.Text(c, b.Text).TextColor(t.Danger).FontSize(12)
					}
				}
			})
		}).FillWidth().Grow(1).MinHeight(0).Padding(10, 20, 18, 20)
	}
}
