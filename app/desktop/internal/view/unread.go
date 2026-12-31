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
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

// setSessions applies fresh source rows without reviving a read mark from an
// older snapshot that was already in flight on a background goroutine.
func (a *App) setSessions(rows []model.Session) {
	a.sessions = a.withShells(rows)
	a.applyReadMarks()
	present.SortSessions(a.sessions)
	a.updateRecent(time.Now())
	a.pruneLiveTurns()
	a.sessionsRev++
	a.pruneTabs()
	a.syncIsland()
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
	// The live transcript can advance behind the board. Wait for the
	// conversation itself to be visible before acknowledging that version.
	if a.board != nil {
		if key == a.selected && (key != a.deferredReadKey || at.After(a.deferredReadAt)) {
			a.deferredReadKey, a.deferredReadAt = key, at
		}
		return
	}
	a.markSessionsRead(map[string]time.Time{key: at})
}

// BTW is a user conversation even though it also has a parent. Keep the
// actual read state intact for transcript refresh and explicit navigation.
func childAgent(s *model.Session) bool {
	return s.ParentThreadID != "" && !s.BTW
}

func showUnread(s *model.Session) bool {
	return s.Unread && !childAgent(s)
}

// Completion notifications can precede the session catalog. With a machine
// filter, leave unknown destinations unread until their scope can be resolved.
func (a *App) unreadCompletionMatches(e source.TurnCompletion) bool {
	if s, ok := a.listedSession(e.Session); ok {
		return !childAgent(&s) && a.homeMachineMatch(s)
	}
	if a.homeMachine == "" {
		return true
	}
	if e.Machine == "" {
		return false
	}
	if a.homeMachine != homeLocal {
		return a.homeMachine == e.Machine
	}
	for _, m := range a.machines {
		if m.Local && m.Name == e.Machine {
			return true
		}
	}
	return false
}

func (a *App) markAllUnread() {
	marks := make(map[string]time.Time)
	now := time.Now()
	for _, s := range a.sessions {
		if showUnread(&s) && !s.Archived && a.homeMachineMatch(s) {
			at := s.Updated
			if at.IsZero() {
				at = now
			}
			marks[s.Key] = at
		}
	}
	if items := a.completions.unread; len(items) > 0 {
		kept := items[:0]
		for _, e := range items {
			if !a.unreadCompletionMatches(e) {
				kept = append(kept, e)
				continue
			}
			if s, ok := a.session(e.Session); ok && s.Updated.After(marks[e.Session]) {
				marks[e.Session] = s.Updated
			}
			if e.FinishedAt.After(marks[e.Session]) {
				marks[e.Session] = e.FinishedAt
			}
		}
		if len(kept) != len(items) {
			clear(items[len(kept):])
			a.completions.unread = kept
			a.saveUnreadCompletions()
		}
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
	a.syncIsland()
	go func() {
		err := a.src.MarkRead(context.Background(), marks)
		a.onMain(func() {
			before := a.uiErr
			a.sidebarResult("保存已读状态", err)
			if before != a.uiErr {
				a.invalidate()
			}
		})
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
		// A restored or early completion may predate the session metadata.
		if !a.unreadCompletionMatches(e) {
			continue
		}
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
		if !a.homeMachineMatch(s) || !showUnread(&s) {
			continue
		}
		group := s.Machine + "\x00" + s.Engine + "\x00" + s.CWD + "\x00" + s.Title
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

	// At minimum height a full inbox can leave room for only one session.
	_, height := c.Size()
	compact := height < 640
	open := !compact
	if pref := a.display.Workspace.UnreadPanel; pref != "" {
		open = pref == "open"
	}
	ui.Column(c).Padding(0, 12, 10, 12).Children(func() {
		ui.Column(c).FillWidth().Padding(10, 12, 9, 12).Gap(3).Radius(12).
			Background(t.Surface).Border(1, t.Border).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Padding(0, 2, 4, 2).Children(func() {
				mark := chevronRightMark
				if open {
					mark = chevronDownMark
				}
				toggle := ui.ButtonBase(c).Role(ui.RoleButton).Label("展开或收起未读会话").Height(22).AlignItems(ui.Center).Gap(5)
				toggle.Children(func() {
					ui.Icon(c, mark).Size(10, 10).TextColor(t.TextMuted)
					ui.Text(c, "未读").FontSize(11.5).FontWeight(600)
				})
				if toggle.Clicked() {
					open = !open
					a.display.Workspace.UnreadPanel = "closed"
					if open {
						a.display.Workspace.UnreadPanel = "open"
					}
					a.saveDisplay()
				}
				badge(c, fmt.Sprintf("%d", len(unread)), t.TextMuted, tint(t.Text, 0.06))
				ui.Spacer(c)
				allRead := ui.Button(c, "全部标为已读").FontSize(10.5).TextColor(t.TextMuted).
					Padding(2, 5).Tooltip("将" + a.homeMachineLabel() + "的未读会话全部标为已读")
				if allRead.Clicked() {
					a.markAllUnread()
				}
			})
			if !open {
				return
			}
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
						title := tree.AgentLabel(s)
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
			if compact || len(unread) > 5 {
				limit := float32(144)
				if compact {
					limit = 72
				}
				ui.Scroll(c).FillWidth().MaxHeight(limit).Children(func() {
					ui.Column(c).FillWidth().Children(rows)
				})
			} else {
				rows()
			}
		})
	})
}
