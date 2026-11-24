package source

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/daemon"
)

func TestTurnCompletionsUsesConfiguredDaemon(t *testing.T) {
	event := daemon.TurnCompletion{
		ID: 73, Session: "r:mac:codex:123", TurnID: "turn_45", Status: "failed",
		Title: "编译", Machine: "mac", FinishedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	d := &fakeDaemon{completions: daemon.TurnCompletionPage{Items: []daemon.TurnCompletion{event}, Next: 73}}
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
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	s := &Sessions{}
	items := []TurnCompletion{{Session: "remote", TurnID: "turn", Status: "completed"}}
	if err := s.SetUnreadCompletions(items); err != nil {
		t.Fatal(err)
	}
	reopened := &Sessions{prefs: loadPrefs()}
	if !slices.Equal(reopened.UnreadCompletions(), items) {
		t.Fatal("unread turn lost across restart")
	}
	if err := reopened.SetUnreadCompletions(nil); err != nil {
		t.Fatal(err)
	}
	if len(loadPrefs().UnreadCompletions) != 0 {
		t.Fatal("acknowledged turn returned after restart")
	}
}

func TestNotificationPreferenceSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	s := &Sessions{}
	if !s.NotificationsEnabled() {
		t.Fatal("notifications should default on")
	}
	if err := s.SetNotificationsEnabled(false); err != nil {
		t.Fatal(err)
	}
	reopened := &Sessions{prefs: loadPrefs()}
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
