package view

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui"
)

// markRead tells the source the window has seen a session up to at, and clears
// the dot in this frame instead of waiting for the next list read. A session
// the user started in the app is marked read when its turn finishes, even if
// another session is open by then.
func (a *App) markRead(key string, at time.Time) {
	if key == "" || at.IsZero() {
		return
	}
	for i := range a.sessions {
		if a.sessions[i].Key == key && !a.sessions[i].Updated.After(at) {
			a.sessions[i].Unread = false
		}
	}
	go func() {
		_ = a.src.MarkRead(context.Background(), key, at)
	}()
}

// unreadGroup is one conversation's unread work: the newest unread session and
// how many sessions are part of it. A Codex fork records the whole history
// again under a new file with the same title, so one conversation can be
// several sessions; the panel counts it once.
type unreadGroup struct {
	Session model.Session
	Count   int
}

// unreadSessions lists what the window has not read yet, one entry per
// conversation, newest first. It ignores the activity window: an unread session
// is worth seeing even if it fell out of the chosen time range.
func (a *App) unreadSessions() []unreadGroup {
	index := map[string]int{}
	out := make([]unreadGroup, 0, len(a.sessions))
	for _, s := range a.sessions {
		if s.Archived && !a.showArchived {
			continue
		}
		if !s.Unread {
			continue
		}
		group := s.Engine + "\x00" + s.CWD + "\x00" + s.Title
		if s.Title == "" {
			group = s.Key // nothing to recognize it by; leave it on its own.
		}
		if i, ok := index[group]; ok {
			out[i].Count++
			if s.Updated.After(out[i].Session.Updated) {
				out[i].Session = s
			}
			continue
		}
		index[group] = len(out)
		out = append(out, unreadGroup{Session: s, Count: 1})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Session.Updated.After(out[j].Session.Updated)
	})
	return out
}

// unreadPanel is the unread list at the bottom of the activity sidebar. It is
// where a session that ran while another one was open stays visible.
func (a *App) unreadPanel(c *ui.Context) {
	unread := a.unreadSessions()
	if len(unread) == 0 {
		return
	}
	t := c.Theme()
	shown := unread
	if len(shown) > 5 {
		shown = shown[:5]
	}
	// A quiet card, not another divider: this panel is the one part of the
	// sidebar that asks to be looked at, and it asks in ink rather than in
	// another accent color.
	ui.Column(c).Padding(0, 12, 10, 12).Children(func() {
		ui.Column(c).FillWidth().Padding(10, 12, 9, 12).Gap(3).Radius(12).
			Background(t.Surface).Border(1, t.Border).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Padding(0, 2, 4, 2).Children(func() {
				ui.Text(c, "未读").FontSize(10.5).FontWeight(650).TextColor(t.Text)
				badge(c, fmt.Sprintf("%d", len(unread)), t.TextMuted, tint(t.Text, 0.06))
			})
			for _, g := range shown {
				s := g.Session
				row := ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).
					Padding(5, 6).Radius(8)
				if row.Hovered() {
					row.Background(tint(t.Text, 0.05))
				}
				row.Children(func() {
					ui.Row(c).Width(5).Height(5).Radius(2.5).Background(t.Text)
					ui.Text(c, s.Title).FontSize(11.5).SingleLine().Grow(1).Tooltip(s.Title)
					if g.Count > 1 {
						ui.Text(c, fmt.Sprintf("×%d", g.Count)).FontSize(9.5).
							TextColor(t.TextMuted).Tooltip("同一次对话的多个 session（例如 fork）")
					}
					ui.Text(c, clock(s.Updated)).FontSize(9.5).TextColor(t.TextMuted)
				})
				if row.Clicked() {
					a.openSession(s.Key)
				}
			}
			if rest := len(unread) - len(shown); rest > 0 {
				ui.Text(c, fmt.Sprintf("还有 %d 个未读", rest)).FontSize(9).
					TextColor(t.TextMuted).Padding(2, 5)
			}
		})
	})
}
