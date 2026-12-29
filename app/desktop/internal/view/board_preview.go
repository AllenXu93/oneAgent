package view

import (
	"context"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

func (b *agentBoard) stopPreview() {
	if b.preview != nil {
		b.preview.cancel()
		b.preview = nil
	}
}

func (a *App) closeBoard() {
	if a.board == nil {
		return
	}
	a.board.stopPreview()
	a.board = nil
	if a.pickOpen == "board-workspace" || a.pickOpen == "board-time" {
		a.pickOpen = ""
	}
}

func (a *App) backFromBoard() {
	if a.board != nil && a.board.preview != nil {
		a.board.stopPreview()
	} else {
		a.closeBoard()
	}
	a.invalidate()
}

// Read a bounded snapshot on demand. A preview never joins the main feed,
// changes the active recipient, or touches the transcript and read caches.
func (a *App) previewBoardSession(b *agentBoard, s model.Session) {
	if b != a.board {
		return
	}
	b.stopPreview()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	p := &sideConversation{session: s, cancel: cancel}
	b.preview = p
	a.invalidate()
	a.background(func() {
		defer cancel()
		var page source.ConversationWindow
		var err error
		if reader, ok := a.src.(windowReader); ok {
			page, err = reader.ReadWindow(ctx, s.Key, firstConversationPage)
		} else {
			page.Events, err = a.src.Events(ctx, s.Key)
		}
		page.Reset = true
		a.onMain(func() {
			if a.board != b || b.preview != p {
				return
			}
			if err != nil && !page.Revoked {
				p.notice = "暂时无法读取最近消息"
			} else {
				p.apply(page)
			}
			a.invalidate()
		})
	})
}

func (a *App) boardPreviewView(c *ui.Context, b *agentBoard, p *sideConversation) {
	t, s := c.Theme(), p.session
	c.Key(s.Key)
	ui.Column(c).Grow(1).Basis(0).MinWidth(0).MinHeight(0).Clip().Background(t.Background).Children(func() {
		ui.Row(c).FillWidth().Height(46).Padding(0, 16).Gap(8).AlignItems(ui.Center).DragWindow().Children(func() {
			if iconAction(c, backMark, "返回看板", "返回看板（Esc）").Clicked() {
				a.backFromBoard()
			}
			ui.Spacer(c)
			ui.Text(c, "最近消息 · 只读").FontSize(11.5).TextColor(t.TextMuted)
			if iconAction(c, refreshMark, "刷新预览", "重新读取最近消息").Clicked() {
				a.previewBoardSession(b, s)
			}
		})
		ui.Column(c).FillWidth().Padding(4, 17, 14, 17).Gap(7).Children(func() {
			ui.Text(c, boardTitle(s)).FontSize(16).FontWeight(650).FillWidth().MaxLines(2)
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
				engineAvatar(c, s.Engine, 15)
				ui.Text(c, engineLabel(s.Engine)).FontSize(12).FontWeight(550)
				ui.Text(c, boardLocation(s, false)).FontSize(12).TextColor(t.TextMuted).SingleLine().MinWidth(0).Grow(1)
				ui.Text(c, agentStateLabel(s)).FontSize(12).TextColor(statusColor(t, s.Status))
			})
		})
		ui.Divider(c)
		a.previewMessages(c, p)
		ui.Divider(c)
		ui.Row(c).Height(60).Padding(0, 16).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, relative(s.Updated)+"更新").FontSize(11.5).TextColor(t.TextMuted).SingleLine().Shrink(1)
			ui.Spacer(c)
			if ref, ok := b.membership[s.Key]; ok && !p.revoked {
				if ui.Button(c, "任务总览").FontSize(12).Clicked() {
					a.openReviewGroup(ref, b.groups[ref])
				}
			}
			if ui.PrimaryButton(c, "进入对话").FontSize(13).Padding(7, 16).Disabled(p.revoked).Clicked() && a.board == b && b.preview == p {
				a.openBoardSession(s.Key)
			}
		})
	})
}

func boardTitle(s model.Session) string {
	if title := tree.AgentLabel(s); title != "" {
		return title
	}
	return "未命名会话"
}

func boardLocation(s model.Session, scoped bool) string {
	location := s.Workspace
	if !scoped && !s.IsWorktree && location == "" {
		location = sessionPrefix(s)
	}
	if scoped {
		location = ""
	}
	if s.Remote && s.Machine != "" {
		if location == "" {
			return s.Machine
		}
		return s.Machine + " · " + location
	}
	if location == "" {
		return "本机"
	}
	return location
}
