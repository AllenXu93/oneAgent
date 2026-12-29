package view

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
)

func TestUnreadPanelIgnoresStaleFeedAfterOpening(t *testing.T) {
	app := New(newFakeSource(t))
	other := app.selected
	row := app.sessions[1]
	row.Status, row.Active, row.Unread = "completed", false, true
	app.applyFeed(context.Background(), source.SessionsUpdate{Rows: []model.Session{app.sessions[0], row}})
	app.openSession(row.Key)
	app.openSession(other)
	if unread := app.unreadSessions(); len(unread) != 0 {
		t.Fatalf("opened session should clear from the panel, got %d", len(unread))
	}

	app.applyFeed(context.Background(), source.SessionsUpdate{Rows: []model.Session{app.sessions[0], row}})
	if unread := app.unreadSessions(); len(unread) != 0 {
		t.Fatalf("old feed brought the read session back, got %d", len(unread))
	}
	row.Updated = row.Updated.Add(time.Minute)
	app.applyFeed(context.Background(), source.SessionsUpdate{Rows: []model.Session{app.sessions[0], row}})
	if unread := app.unreadSessions(); len(unread) != 1 || unread[0].Session.Key != row.Key {
		t.Fatal("a newer update should appear in the unread panel")
	}
}

func TestOpeningCachedSessionLoadsNewReply(t *testing.T) {
	for name, markAll := range map[string]bool{"unread": false, "marked read in bulk": true} {
		t.Run(name, func(t *testing.T) {
			f := newFakeSource(t)
			app := New(f)
			key := app.selected
			app.openSession(app.sessions[1].Key)

			rows := slices.Clone(app.sessions)
			for i, row := range rows {
				if row.Key == key {
					rows[i].Unread = true
					rows[i].Active = false
					rows[i].Updated = row.Updated.Add(time.Minute)
					f.events[key] = append(f.events[key], engine.Event{
						Type: engine.TypeAssistant, Text: "new unread reply", Time: rows[i].Updated, Turn: 1,
					})
				}
			}
			app.applyFeed(context.Background(), source.SessionsUpdate{Rows: rows, Changed: []string{key}})
			if markAll {
				app.markAllUnread()
			}
			app.openSession(key)
			for _, turn := range app.detail.Turns {
				for _, block := range turn.Blocks {
					if block.Text == "new unread reply" {
						return
					}
				}
			}
			t.Fatal("reopening the cached transcript did not show the latest reply")
		})
	}
}

func TestMarkAllUnreadClearsGroupedAndOffscreenRows(t *testing.T) {
	app := New(newFakeSource(t))
	now := time.Now().Add(time.Minute)
	rows := []model.Session{
		{Key: "1", Title: "same", Unread: true, Updated: now},
		{Key: "2", Title: "same", Unread: true, Updated: now},
		{Key: "3", Unread: true, Updated: now},
		{Key: "4", Unread: true, Updated: now},
		{Key: "5", Unread: true, Updated: now},
		{Key: "6", Unread: true, Updated: now},
		{Key: "7", Unread: true, Updated: now},
		{Key: "archived", Archived: true, Unread: true, Updated: now},
	}
	app.setSessions(slices.Clone(rows))
	if len(app.unreadSessions()) != 6 {
		t.Fatal("fixture should include one group beyond the five visible rows")
	}
	app.markAllUnread()
	app.setSessions(rows)
	if len(app.unreadSessions()) != 0 {
		t.Fatal("the unread panel should stay empty when an old snapshot arrives")
	}
	for _, row := range app.sessions {
		if row.Unread != row.Archived {
			t.Fatalf("unexpected unread state after using the panel action: %+v", row)
		}
	}
}

func TestUnreadSkipsChildAgentsButKeepsQuestionsAndBTW(t *testing.T) {
	a := New(newFakeSource(t))
	now := time.Now().Add(time.Minute)
	rows := []model.Session{
		{Key: "main", NativeID: "root", Title: "shared", Status: "completed", Updated: now, Unread: true},
		{Key: "child", ParentThreadID: "root", Title: "shared", Status: "completed", Updated: now, Unread: true},
		{Key: "question", ParentThreadID: "root", Status: "waiting", Updated: now, Unread: true},
		{Key: "branch", ParentThreadID: "root", BTW: true, Title: "side chat", Status: "completed", Updated: now, Unread: true},
	}
	// A restored turn can arrive before its session has synced. Keep unknown
	// turns visible and recheck their ancestry when the catalog catches up.
	a.completions.unread = []source.TurnCompletion{
		{Session: "late", TurnID: "t1", FinishedAt: now},
		{Session: "remote", TurnID: "t2", FinishedAt: now},
	}
	a.setSessions(rows)
	if got := len(a.unreadSessions()); got != 4 {
		t.Fatalf("expected parent, side chat and two unsynced turns, got %d", got)
	}
	rows = append(rows, model.Session{Key: "late", ParentThreadID: "missing", Status: "completed", Updated: now, Unread: true})
	a.setSessions(rows)
	unread := a.unreadSessions()
	if len(unread) != 3 {
		t.Fatalf("got %d unread after sync", len(unread))
	}
	for _, g := range unread {
		if g.Count != 1 || (g.Session.Key != "main" && g.Session.Key != "remote" && g.Session.Key != "branch") {
			t.Fatalf("unexpected unread %q ×%d", g.Session.Key, g.Count)
		}
	}
	island := islandSessions(a.sessions, now, true)
	if island.counts != [3]int{1, 0, 2} || island.items[0].key != "question" {
		t.Fatalf("island should retain waiting child only: %+v", island)
	}
	a.markAllUnread()
	if len(a.unreadSessions()) != 0 || len(a.completions.unread) != 1 || a.completions.unread[0].Session != "late" {
		t.Fatal("mark all should clear only visible unread items")
	}
	for _, key := range []string{"child", "question", "late"} {
		if s, ok := a.session(key); !ok || !s.Unread || !a.readAt[key].IsZero() {
			t.Fatalf("hidden child %q was marked read", key)
		}
	}
}
