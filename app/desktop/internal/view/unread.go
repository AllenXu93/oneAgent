package view

import (
	"cmp"
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/egoist/mygo/ui"
)

// setSessions applies fresh source rows without reviving a read mark from an
// older snapshot that was already in flight on a background goroutine.
func (a *App) setSessions(rows []model.Session) {
	a.sessions = a.withShells(rows)
	a.applyReadMarks()
	present.SortSessions(a.sessions)
	a.pruneLiveTurns()
	a.sessionsRev++
	if p := a.reviews.timeline; p != nil {
		if s, ok := a.session(p.key); ok && s.ReviewRevision != p.revision {
			a.loadReviewTimeline(s)
		}
	}
	a.openSyncedHandoff()
}

// pruneLiveTurns forgets the running-turn memory of sessions the list no
// longer holds, so a window that followed many sessions does not keep them.
func (a *App) pruneLiveTurns() {
	if len(a.liveTurns) == 0 {
		return
	}
	live := make(map[string]bool, len(a.sessions))
	for _, s := range a.sessions {
		live[s.Key] = true
	}
	for key := range a.liveTurns {
		if !live[key] {
			delete(a.liveTurns, key)
		}
	}
}

func (a *App) applyReadMarks() {
	for i := range a.sessions {
		s := &a.sessions[i]
		if at, seen := a.readAt[s.Key]; s.Unread && seen && !s.Updated.After(at) {
			s.Unread = false
		}
	}
}

// markRead records the version of the session that has been seen.
func (a *App) markRead(key string, at time.Time) {
	if key == "" || at.IsZero() || !at.After(a.readAt[key]) {
		return
	}
	a.markSessionsRead(map[string]time.Time{key: at})
}

func (a *App) markAllUnread() {
	marks := make(map[string]time.Time)
	now := time.Now()
	for _, s := range a.sessions {
		if s.Unread && !s.Archived {
			at := s.Updated
			if at.IsZero() {
				at = now
			}
			marks[s.Key] = at
		}
	}
	if len(a.completions.unread) > 0 {
		for _, e := range a.completions.unread {
			if s, ok := a.session(e.Session); ok && s.Updated.After(marks[e.Session]) {
				marks[e.Session] = s.Updated
			}
			if e.FinishedAt.After(marks[e.Session]) {
				marks[e.Session] = e.FinishedAt
			}
		}
		a.completions.unread = nil
		a.saveUnreadCompletions()
	}
	a.markSessionsRead(marks)
}

func (a *App) markSessionsRead(marks map[string]time.Time) {
	if len(marks) == 0 {
		return
	}
	for key, at := range marks {
		if at.After(a.readAt[key]) {
			a.readAt[key] = at
		}
	}
	a.applyReadMarks()
	// The list changed in place, so the cached sidebar rows must be rebuilt.
	a.sessionsRev++
	go func() {
		if err := a.src.MarkRead(context.Background(), marks); err != nil {
			a.onMain(func() {
				a.uiErr = "保存已读状态失败: " + err.Error()
				if a.win != nil {
					a.win.Invalidate()
				}
			})
		}
	}()
}

// unreadGroup is one conversation's unread work: the newest unread session and
// how many sessions are part of it. A Codex fork records the whole history
// again under a new file with the same title, so one conversation can be
// several sessions; the panel counts it once.
type unreadGroup struct {
	Session    model.Session
	Count      int
	Completion *source.TurnCompletion
}

// unreadSessions lists what the window has not read yet, one entry per
// conversation, newest first. It ignores the activity window: an unread session
// is worth seeing even if it fell out of the chosen time range.
func (a *App) unreadSessions() []unreadGroup {
	index := map[string]int{}
	out := make([]unreadGroup, 0, len(a.sessions))
	completed := map[string]bool{}
	for _, e := range a.completions.unread {
		completed[e.Session] = true
		s := model.Session{Key: e.Session, Title: cmp.Or(e.Title, "未命名会话"), Machine: e.Machine, Updated: e.FinishedAt}
		out = append(out, unreadGroup{Session: s, Count: 1, Completion: &e})
	}
	for _, s := range a.sessions {
		if completed[s.Key] {
			continue
		}
		if s.Archived {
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

	// A quiet card, not another divider: this panel is the one part of the
	// sidebar that asks to be looked at, and it asks in ink rather than in
	// another accent color.
	ui.Column(c).Padding(0, 12, 10, 12).Children(func() {
		ui.Column(c).FillWidth().Padding(10, 12, 9, 12).Gap(3).Radius(12).
			Background(t.Surface).Border(1, t.Border).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Padding(0, 2, 4, 2).Children(func() {
				ui.Text(c, "未读").FontSize(10.5).FontWeight(650).TextColor(t.Text)
				badge(c, fmt.Sprintf("%d", len(unread)), t.TextMuted, tint(t.Text, 0.06))
				ui.Spacer(c)
				allRead := ui.Button(c, "全部标为已读").FontSize(10.5).TextColor(t.TextMuted).
					Padding(2, 5).Tooltip("将这个面板中的会话全部标为已读")
				if allRead.Clicked() {
					a.markAllUnread()
				}
			})
			rows := func() {
				for _, g := range unread {
					s := g.Session
					row := ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).
						Padding(5, 6).Radius(8)
					if row.Hovered() {
						row.Background(tint(t.Text, 0.05))
					}
					row.Children(func() {
						ui.Row(c).Width(5).Height(5).Radius(2.5).Background(t.Text)
						title := s.Title
						if e := g.Completion; e != nil {
							title = completionLabel(*e) + " · " + title
						}
						ui.Text(c, title).FontSize(11.5).SingleLine().Grow(1).Tooltip(title)
						if g.Count > 1 {
							ui.Text(c, fmt.Sprintf("×%d", g.Count)).FontSize(9.5).
								TextColor(t.TextMuted).Tooltip("同一次对话的多个 session（例如 fork）")
						}
						ui.Text(c, clock(s.Updated)).FontSize(9.5).TextColor(t.TextMuted)
					})
					if row.Clicked() {
						if g.Completion != nil {
							a.openCompletion(*g.Completion)
						} else {
							a.openSession(s.Key)
						}
					}
				}
			}
			if len(unread) > 5 {
				ui.Scroll(c).FillWidth().MaxHeight(144).Children(func() {
					ui.Column(c).FillWidth().Children(rows)
				})
			} else {
				rows()
			}
		})
	})
}
