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
