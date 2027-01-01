//go:build darwin || linux

package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

// Terminal reports whether a status is the end of a turn: it never changes again.
func Terminal(status string) bool {
	switch status {
	case StatusCompleted, StatusFailed, StatusIncomplete, StatusCancelled:
		return true
	}
	return false
}

// A worker takes its lock before binding the socket. Retry the connection
// during that gap, never the exchange once a control message has been sent.
func (m *Manager) controlRequest(ctx context.Context, id string, msg message) (reply, error) {
	dir, err := sessionDir(m.root, id)
	if err != nil {
		return reply{}, err
	}
	until := time.Now().Add(time.Second)
	for {
		if err := ctx.Err(); err != nil {
			return reply{}, err
		}
		conn, err := connect(m.root, id)
		if err == nil {
			defer conn.Close()
			return exchange(conn, msg)
		}
		if (!errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED)) || time.Now().After(until) || !workerLive(dir) {
			return reply{}, err
		}
		select {
		case <-ctx.Done():
			return reply{}, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Stop ends the session's running turn and its CLI. A session at a terminal state with
// nothing left to run is returned unchanged: cancel is a request, and an ended turn stays
// ended. A failed session can still hold a live CLI, since a worker that fails leaves
// Active for the next one to adopt, so that one is stopped like any other.
func (m *Manager) Stop(ctx context.Context, id string) (Session, error) {
	session, err := readSession(m.root, id)
	if err != nil {
		return Session{}, err
	}
	if Terminal(session.Status) && session.Active == nil && len(session.Queue) == 0 {
		return session, nil
	}
	resp, err := m.controlRequest(ctx, id, message{Type: "stop"})
	if err == nil && resp.Session != nil && Terminal(resp.Session.Status) {
		return *resp.Session, nil
	}
	if ctx.Err() != nil {
		return Session{}, ctx.Err()
	}
	dir, dirErr := sessionDir(m.root, id)
	if dirErr != nil {
		return Session{}, dirErr
	}
	if workerLive(dir) {
		if err == nil {
			err = errors.New("the worker returned no status")
		}
		return Session{}, fmt.Errorf("cannot reach the running worker: %w", err)
	}
	// No worker is alive, but its CLI may be.
	if session, err = readSession(m.root, id); err != nil {
		return Session{}, err
	}
	if Terminal(session.Status) && session.Active == nil && len(session.Queue) == 0 {
		return session, nil
	}
	var cancelled *ActiveTurn
	if session.Active != nil {
		session.Active.Proc.Kill()
		if session.Active.ID != "" {
			active := *session.Active
			cancelled = &active
		}
	}
	// A held turn published its result before its worker died; stopping after that does
	// not rewrite what the turn did.
	if cancelled != nil && !hasTurnResult(m.root, id, cancelled.ID) {
		// The turn's process is gone, and no worker is left to report it.
		_ = appendTurnResult(m.root, id, TurnResult{
			ID: cancelled.ID, N: cancelled.N, Status: StatusCancelled,
			Started: cancelled.Started, Finished: time.Now().UTC(),
		})
	}
	return update(m.root, id, func(s *Session) error {
		// Written before the status is saved: a reader that sees the session cancelled
		// and then reads the transcript must find this.
		if dropped := len(s.Queue); dropped > 0 {
			appendNotice(m.root, id, droppedNotice(dropped))
		}
		s.cancel()
		return nil
	})
}

// Cancel ends one turn and leaves the session usable: turns queued behind it still run,
// and a later message continues the same conversation. The turn's result is saved, so it
// can be read after a restart too. A turn that has already finished is returned as it
// ended; a turn that never existed is ErrNotFound.
func (m *Manager) Cancel(ctx context.Context, id, turnID string) (TurnResult, error) {
	if turnID == "" {
		return TurnResult{}, fail(ErrInvalid, "a turn ID is required")
	}
	if resp, err := m.controlRequest(ctx, id, message{Type: "cancel", TurnID: turnID}); err == nil {
		if resp.Turn != nil {
			return *resp.Turn, nil
		}
		return TurnResult{}, errors.New("the worker returned no turn result")
	} else {
		if ctx.Err() != nil {
			return TurnResult{}, ctx.Err()
		}
		dir, dirErr := sessionDir(m.root, id)
		if dirErr != nil {
			return TurnResult{}, dirErr
		}
		if workerLive(dir) {
			return TurnResult{}, fmt.Errorf("cannot reach the running worker: %w", err)
		}
	}
	// No worker is alive, but the turn's CLI may be, and a queued turn is still queued.
	session, err := readSession(m.root, id)
	if err != nil {
		return TurnResult{}, err
	}
	if session.Active != nil && session.Active.ID == turnID {
		if saved, ok := savedTurnResult(m.root, id, turnID); ok {
			// A held turn published its result before its worker died; the turn is over
			// even though the CLI may not be.
			session.Active.Proc.Kill()
			return saved, nil
		}
		session.Active.Proc.Kill()
		result := TurnResult{
			ID: turnID, N: session.Active.N, Status: StatusCancelled,
			Started: session.Active.Started, Finished: time.Now().UTC(),
		}
		if err = appendTurnResult(m.root, id, result); err != nil {
			return TurnResult{}, err
		}
		status := StatusCompleted
		if len(session.Queue) > 0 {
			status = StatusInProgress
		}
		if _, err = update(m.root, id, func(s *Session) error {
			s.Active, s.Phase = nil, ""
			if s.Status != StatusCancelled {
				s.Status, s.Error = status, ""
			}
			return nil
		}); err != nil {
			return TurnResult{}, err
		}
		if status == StatusInProgress {
			if err = m.spawnWorker(id); err != nil {
				return TurnResult{}, err
			}
		}
		return result, nil
	}
	for i, job := range session.Queue {
		if job.TurnID != turnID {
			continue
		}
		result := TurnResult{ID: turnID, Status: StatusCancelled, Finished: time.Now().UTC(), Labels: job.Labels}
		if err = appendTurnResult(m.root, id, result); err != nil {
			return TurnResult{}, err
		}
		_, err = update(m.root, id, func(s *Session) error {
			s.Queue = append(s.Queue[:i], s.Queue[i+1:]...)
			if s.Status == StatusInProgress && s.Active == nil && len(s.Queue) == 0 {
				s.Status = StatusCompleted
			}
			return nil
		})
		return result, err
	}
	return TurnResult{}, fail(ErrNotFound, "session %s has no turn %s", id, turnID)
}
