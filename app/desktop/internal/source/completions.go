package source

import (
	"context"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

// TurnCompletion is the daemon's metadata for a completed or failed turn.
type TurnCompletion = store.TurnCompletion

// TurnCompletionPage is the daemon's page of turn completions and its cursor.
type TurnCompletionPage = store.TurnCompletionPage

func (s *Sessions) TurnCompletions(ctx context.Context, after int64, limit int) (TurnCompletionPage, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return s.conversations.TurnCompletions(ctx, after, limit)
}

// UnreadCompletions survives restarts independently of the session read
// timestamp. A newer queued turn can finish while an older one is on screen.
func (s *Sessions) UnreadCompletions() []TurnCompletion {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return slices.Clone(s.prefs.UnreadCompletions)
}

func (s *Sessions) SetUnreadCompletions(items []TurnCompletion) error {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	var c changes
	c.unread(s.prefs.UnreadCompletions, items)
	if err := s.save(c); err != nil {
		return err
	}
	s.prefs.UnreadCompletions = slices.Clone(items)
	return nil
}

// NotificationsEnabled reports whether completed turns use OS notifications.
// The preference is on until the user turns it off.
func (s *Sessions) NotificationsEnabled() bool {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return s.prefs.Notifications == nil || *s.prefs.Notifications
}

func (s *Sessions) SetNotificationsEnabled(enabled bool) error {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	if err := s.saveOne("notifications", "", enabled); err != nil {
		return err
	}
	s.prefs.Notifications = &enabled
	return nil
}
