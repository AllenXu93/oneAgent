//go:build darwin || linux

package session

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// List returns managed sessions, oldest first, keeping those that match opts. An empty
// opts returns all of them, archived ones included; unlike ListMerged there are no
// collected rows to merge, so it never guesses. Like Get, it recovers any session whose
// worker has died.
func (m *Manager) List(ctx context.Context, opts ListOptions) ([]Session, error) {
	sessions, err := m.list()
	if err != nil {
		return nil, err
	}
	sessions = slices.DeleteFunc(sessions, func(s Session) bool {
		return (opts.Active && !s.active()) ||
			(opts.Archived && !s.Archived) ||
			(opts.Engine != "" && s.Engine != opts.Engine) ||
			(opts.CWD != "" && !store.UnderDir(s.CWD, opts.CWD)) ||
			(opts.Workspace != "" && s.Workspace != opts.Workspace) ||
			!hasLabels(s.Labels, opts.Labels)
	})
	if opts.Limit > 0 && len(sessions) > opts.Limit {
		sessions = sessions[:opts.Limit]
	}
	return sessions, nil
}

// active reports whether a session is running or waiting for an answer, the same rule
// the merged list uses for collected rows.
func (s Session) active() bool {
	return s.Status == StatusInProgress || s.Status == StatusHeld ||
		s.Status == StatusIncomplete && s.IncompleteReason == store.ReasonInputRequired
}

func (m *Manager) list() ([]Session, error) {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return nil, err
	}
	sessions := []Session{}
	present := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if !validID.MatchString(entry.Name()) {
			continue
		}
		present[entry.Name()] = struct{}{}
		if session, ok := m.cachedSession(entry.Name()); ok {
			sessions = append(sessions, session)
			continue
		}
		session, err := m.inspect(entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read session %s: %w", entry.Name(), err)
		}
		m.rememberSession(session)
		sessions = append(sessions, session)
	}
	m.forgetMissing(present)
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].Created.Before(sessions[j].Created) })
	return sessions, nil
}

// forgetMissing drops cached metadata for sessions that no longer have a
// directory, so a deleted session does not stay in memory for the life of the
// daemon.
func (m *Manager) forgetMissing(present map[string]struct{}) {
	m.metaMu.Lock()
	defer m.metaMu.Unlock()
	for id := range m.metaCache {
		if _, ok := present[id]; !ok {
			delete(m.metaCache, id)
		}
	}
}

// cachedSession returns a finished session whose metadata file has not changed
// since it was parsed. An active session or one with a queue is never returned:
// inspect may need to recover its worker, which only running that check can tell.
func (m *Manager) cachedSession(id string) (Session, bool) {
	info, err := os.Stat(filepath.Join(m.root, id, "metadata.json"))
	if err != nil {
		return Session{}, false
	}
	m.metaMu.Lock()
	defer m.metaMu.Unlock()
	stamp, ok := m.metaCache[id]
	if !ok || !stamp.modified.Equal(info.ModTime()) || stamp.size != info.Size() {
		return Session{}, false
	}
	if stamp.session.Status == StatusInProgress || stamp.session.Status == StatusHeld || len(stamp.session.Queue) > 0 {
		return Session{}, false
	}
	return stamp.session, true
}

// rememberSession caches what inspect read, keyed by the metadata file's stat.
func (m *Manager) rememberSession(s Session) {
	if s.ID == "" || s.Status == StatusInProgress || s.Status == StatusHeld || len(s.Queue) > 0 {
		m.metaMu.Lock()
		delete(m.metaCache, s.ID)
		m.metaMu.Unlock()
		return
	}
	info, err := os.Stat(filepath.Join(m.root, s.ID, "metadata.json"))
	if err != nil {
		return
	}
	m.metaMu.Lock()
	if m.metaCache == nil {
		m.metaCache = map[string]metaStamp{}
	}
	m.metaCache[s.ID] = metaStamp{session: s, modified: info.ModTime(), size: info.Size()}
	m.metaMu.Unlock()
}

// Get returns one session.
func (m *Manager) Get(ctx context.Context, id string) (Session, error) { return m.inspect(id) }

// Read returns a page of the session's transcript and the cursor to continue from.
func (m *Manager) Read(ctx context.Context, p ReadParams) (store.Transcript, error) {
	if p.After > 0 && p.Tail > 0 {
		return store.Transcript{}, fail(ErrInvalid, "a tail cannot be combined with a cursor")
	}
	session, err := m.inspect(p.ID)
	if err != nil {
		return store.Transcript{}, err
	}
	dir, err := sessionDir(m.root, p.ID)
	if err != nil {
		return store.Transcript{}, err
	}
	events, next, err := readEvents(filepath.Join(dir, "events.jsonl"), p.After, 0)
	if err != nil {
		return store.Transcript{}, err
	}
	var pending []engine.Event
	if !p.Raw {
		events, pending = ProjectWith(events, p.View, p.Pending)
	}
	if p.Tail > 0 && len(events) > p.Tail {
		events = events[len(events)-p.Tail:]
	}
	return store.Transcript{Session: p.ID, Status: session.Status, TurnID: session.TurnID, Events: events, Next: next, Pending: pending}, nil
}
