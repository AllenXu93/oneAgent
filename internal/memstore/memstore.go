// Package memstore is a store.Store in memory, for tests that have no Postgres. It
// follows store/postgres in what a caller can see: events are deduplicated by file
// position, cursors are event IDs, and a claimed command is never claimed again.
package memstore

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

type event struct {
	id     int64
	ref    store.Ref
	offset int64
	index  int
	event  engine.Event
}

type command struct {
	machine, output, failure string
	payload                  []byte
	claimed, done            bool
}

// Store is safe for concurrent use.
type Store struct {
	mu       sync.Mutex
	seen     map[string]time.Time
	sessions map[store.Ref]store.Session
	events   []event
	commands []*command
}

// New returns an empty store.
func New() *Store {
	return &Store{seen: map[string]time.Time{}, sessions: map[store.Ref]store.Session{}}
}

func (s *Store) Close() {}

func (s *Store) Heartbeat(_ context.Context, machine string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen[machine] = time.Now()
	return nil
}

func (s *Store) Online(_ context.Context, machine string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.seen[machine]
	return ok && time.Since(at) < store.OfflineAfter, nil
}

func (s *Store) WriteBatch(_ context.Context, row store.Session, events []store.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	row.Address = row.Ref.String()
	if old, ok := s.sessions[row.Ref]; ok {
		if old.Title != "" {
			row.Title = old.Title
		}
		if old.Started != nil {
			row.Started = old.Started
		}
		if old.Updated.After(row.Updated) {
			row.Updated = old.Updated
		}
		row.ManagedID, row.Status = old.ManagedID, old.Status
	}
	s.sessions[row.Ref] = row
	for _, e := range events {
		duplicate := slices.ContainsFunc(s.events, func(have event) bool {
			return have.ref == row.Ref && have.offset == e.Offset && have.index == e.Index
		})
		if !duplicate {
			s.events = append(s.events, event{id: int64(len(s.events) + 1), ref: row.Ref, offset: e.Offset, index: e.Index, event: e.Event})
		}
	}
	return nil
}

func (s *Store) DeleteSession(_ context.Context, ref store.Ref) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, ref)
	for i := range s.events {
		if s.events[i].ref == ref {
			s.events[i].ref = store.Ref{}
		}
	}
	return nil
}

func (s *Store) SetManaged(_ context.Context, ref store.Ref, managedID, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if row, ok := s.sessions[ref]; ok {
		row.ManagedID, row.Status = managedID, status
		s.sessions[ref] = row
	}
	return nil
}

// withStatus fills the status of a session nobody manages, like the Postgres query.
func withStatus(row store.Session) store.Session {
	if row.Status == "" {
		row.Status = "quiet"
		if time.Since(row.Updated) < 10*time.Minute {
			row.Status = "active"
		}
	}
	return row
}

func (s *Store) ListSessions(_ context.Context, machine string, limit int) ([]store.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []store.Session{}
	for _, row := range s.sessions {
		if machine == "" || row.Machine == machine {
			out = append(out, withStatus(row))
		}
	}
	slices.SortFunc(out, func(a, b store.Session) int { return b.Updated.Compare(a.Updated) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) GetSession(_ context.Context, ref store.Ref) (store.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.sessions[ref]
	if !ok {
		return row, fmt.Errorf("数据库里没有 Session %s", ref)
	}
	return withStatus(row), nil
}

func (s *Store) ReadEvents(_ context.Context, ref store.Ref, after int64, tail int) ([]engine.Event, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	events := []engine.Event{}
	next := after
	for _, e := range s.events {
		if e.ref == ref && e.id > after {
			events = append(events, e.event)
			next = max(next, e.id)
		}
	}
	if tail > 0 && len(events) > tail {
		events = events[len(events)-tail:]
	}
	return events, next, nil
}

func (s *Store) Enqueue(_ context.Context, machine string, payload any) (int64, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commands = append(s.commands, &command{machine: machine, payload: data})
	return int64(len(s.commands)), nil
}

func (s *Store) Claim(_ context.Context, machine string) (int64, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, c := range s.commands {
		if c.machine == machine && !c.claimed {
			c.claimed = true
			return int64(i + 1), c.payload, nil
		}
	}
	return 0, nil, nil
}

func (s *Store) Finish(_ context.Context, id int64, output, failure string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.commands[id-1]
	c.output, c.failure, c.done = output, failure, true
	return nil
}

func (s *Store) Result(_ context.Context, id int64) (string, string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.commands[id-1]
	return c.output, c.failure, c.done, nil
}
