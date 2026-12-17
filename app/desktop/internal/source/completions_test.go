package source

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

func TestTurnCompletionsUsesConfiguredDaemon(t *testing.T) {
	event := store.TurnCompletion{
		ID: 73, Session: "r:mac:codex:123", TurnID: "turn_45", Status: "failed",
		Title: "编译", Machine: "mac", FinishedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	d := &fakeDaemon{completions: store.TurnCompletionPage{Items: []store.TurnCompletion{event}, Next: 73}}
	s := &Sessions{conversations: d}
	page, err := s.TurnCompletions(t.Context(), 72, 8)
	if err != nil || page.Next != 73 || !slices.Equal(page.Items, []TurnCompletion{event}) {
		t.Fatalf("page = %+v, err = %v", page, err)
	}
	if d.completionAfter != 72 || d.completionLimit != 8 {
		t.Fatalf("daemon received after=%d limit=%d", d.completionAfter, d.completionLimit)
	}
	d.err = errors.New("daemon unavailable")
	if _, err := s.TurnCompletions(t.Context(), 73, 8); !errors.Is(err, d.err) {
		t.Fatalf("expected daemon error, got %v", err)
	}
}

func TestUnreadCompletionsSurviveRestart(t *testing.T) {
	db := testState(t)
	s := &Sessions{state: db}
	items := []TurnCompletion{{Session: "remote", TurnID: "turn", Status: "completed"}}
	if err := s.SetUnreadCompletions(items); err != nil {
		t.Fatal(err)
	}
	reopened := &Sessions{state: db, prefs: savedPrefs(t, db)}
	if !slices.Equal(reopened.UnreadCompletions(), items) {
		t.Fatal("unread turn lost across restart")
	}
	if err := reopened.SetUnreadCompletions(nil); err != nil {
		t.Fatal(err)
	}
	if len(savedPrefs(t, db).UnreadCompletions) != 0 {
		t.Fatal("acknowledged turn returned after restart")
	}
}

func TestConcurrentUnreadCompletionSaves(t *testing.T) {
	db := testState(t)

	// Each desktop instance has its own prefsMu but shares the daemon database.
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			s := &Sessions{state: db}
			items := []TurnCompletion{{ID: int64(i + 1), Session: "remote", TurnID: fmt.Sprint(i)}}
			<-start
			if err := s.SetUnreadCompletions(items); err != nil {
				t.Errorf("save unread completions: %v", err)
			}
		})
	}
	close(start)
	wg.Wait()
	if got := savedPrefs(t, db).UnreadCompletions; len(got) != 16 {
		t.Fatalf("unread completions after concurrent saves = %+v", got)
	}
}

func TestNotificationPreferenceSurvivesRestart(t *testing.T) {
	db := testState(t)
	s := &Sessions{state: db}
	if !s.NotificationsEnabled() {
		t.Fatal("notifications should default on")
	}
	if err := s.SetNotificationsEnabled(false); err != nil {
		t.Fatal(err)
	}
	reopened := &Sessions{state: db, prefs: savedPrefs(t, db)}
	if reopened.NotificationsEnabled() {
		t.Fatal("disabled preference lost across restart")
	}
}

func TestCompletionCanReadBeforeSidebarRoute(t *testing.T) {
	d := &fakeDaemon{}
	s := &Sessions{conversations: d}
	key := "r:other:codex:123"
	if _, err := s.Events(t.Context(), key); err != nil || d.readKey != key {
		t.Fatalf("fleet read key %q, err %v", d.readKey, err)
	}
}
