//go:build darwin || linux

package session

import (
	"context"
	"fmt"
	"time"
)

// compactDeadline is how long a compaction that started for a hold ending at holdUntil
// may take. It gets the rest of the TTL, or at least the fixed bound, so a compaction
// that started just before the TTL ran out is not cut off at once.
func compactDeadline(holdUntil time.Time, limit time.Duration) time.Duration {
	if remaining := time.Until(holdUntil); remaining > limit {
		return remaining
	}
	return limit
}

// cancelTurn ends one turn: the running one, or one still in the queue. The session
// keeps running, and the turns after it still run. It answers with the saved result.
func (w *worker) cancelTurn(turnID string) reply {
	if turnID == "" {
		return reply{Error: "a turn ID is required"}
	}
	w.mu.Lock()
	if w.closing {
		w.mu.Unlock()
		return reply{Retry: true}
	}
	// A held turn already has its result; cancelling it ends the hold, not the result.
	if h := w.held; h != nil && h.turnID == turnID {
		w.mu.Unlock()
		w.dropHold(h)
		select {
		case <-h.done:
		case <-time.After(stopWait):
		}
		return reply{Turn: w.savedTurn(turnID)}
	}
	running := w.activeID == turnID && w.turnDone != nil
	cancel, done := w.turnCancel, w.turnDone
	if running {
		w.cancelled = turnID
	}
	w.mu.Unlock()
	if running {
		if cancel != nil {
			cancel()
		}
		select {
		case <-done:
		case <-time.After(stopWait):
			return reply{Error: "the turn has not stopped yet; read it later"}
		}
		return reply{Turn: w.savedTurn(turnID)}
	}
	// Not running: it may still be waiting in the queue.
	var removed bool
	var result TurnResult
	session, err := update(w.root, w.id, func(s *Session) error {
		for i, job := range s.Queue {
			if job.TurnID == turnID {
				s.Queue = append(s.Queue[:i], s.Queue[i+1:]...)
				removed = true
				result = TurnResult{ID: turnID, Status: StatusCancelled, Finished: time.Now().UTC(), Labels: job.Labels}
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return reply{Error: err.Error()}
	}
	if !removed {
		// It may have finished just before this arrived; cancelling it twice is not an
		// error if its result is there.
		if result := w.savedTurn(turnID); result != nil {
			return reply{Turn: result}
		}
		return reply{Error: "no running or queued turn " + turnID}
	}
	if err := appendTurnResult(w.root, w.id, result); err != nil {
		return reply{Error: err.Error()}
	}
	return reply{Turn: &result, Session: &session}
}

// waitHold keeps the CLI alive for the host's finalizer, then ends it. Whoever gets
// here first decides the outcome: a handler that compacted or released marks hostDone;
// a TTL or a takeover that gave up marks the turn expired.
func (w *worker) waitHold(ctx context.Context, h *heldTurn, d time.Duration) {
	// A message that arrived just before the hold was set has no handler to drop the
	// hold for it: take the session on instead of waiting out the TTL.
	if session, err := readSession(w.root, w.id); err == nil && len(session.Queue) > 0 {
		w.dropHold(h)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-h.release:
	case <-ctx.Done():
	case <-timer.C:
		w.mu.Lock()
		compacting, end := h.compacting, h.compactEnd
		w.mu.Unlock()
		if compacting {
			// A compaction already owns the connection; let it finish.
			<-end
		}
	}
	expired := false
	w.mu.Lock()
	if !h.hostDone && !h.expired {
		h.expired, expired = true, true
	}
	w.mu.Unlock()
	if expired {
		w.expireTurnResult(h.turnID)
	}
	h.cli.Close()
	w.save("end the hold", func(s *Session) {
		if s.Status == StatusHeld {
			s.Status = StatusInProgress
		}
		if s.Active != nil {
			s.Active.Held = false
		}
	})
	w.mu.Lock()
	w.held = nil
	w.mu.Unlock()
	close(h.done)
}

// expireTurnResult records that the CLI went before the host ran the finalizer, so the
// next reconciliation pass sees it and can compact as a new turn.
func (w *worker) expireTurnResult(turnID string) {
	if err := updateTurnResult(w.root, w.id, turnID, func(r *TurnResult) {
		if r.Finalizer != nil {
			r.Finalizer.State = FinalizerStateExpired
		}
	}); err != nil {
		fmt.Fprintln(w.stderr, "save expired finalizer:", err)
	}
}

// dropHold ends a hold the host did not finish: a message took the session on, or the
// turn was cancelled. A compaction in progress finishes first.
func (w *worker) dropHold(h *heldTurn) {
	w.mu.Lock()
	if h.compacting {
		end := h.compactEnd
		w.mu.Unlock()
		<-end
		return
	}
	if h.hostDone || h.expired {
		w.mu.Unlock()
		h.signalRelease()
		return
	}
	h.expired = true
	w.mu.Unlock()
	w.expireTurnResult(h.turnID)
	h.signalRelease()
}

// heldTurn returns the turn whose CLI is held, or nil.
func (w *worker) heldTurn() *heldTurn {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.held
}

// notHeld answers a finalizer request for a turn that is no longer held: finishing a
// finalizer twice is not an error, so it returns the saved record. A turn that is still
// running is different: its CLI is not held yet.
func (w *worker) notHeld(turnID string) reply {
	w.mu.Lock()
	running := w.activeID == turnID
	w.mu.Unlock()
	if running {
		return reply{Error: "the turn is not held"}
	}
	if result := w.savedTurn(turnID); result != nil {
		if result.Finalizer != nil && result.Finalizer.State == FinalizerStateHeld {
			// The result is out but this worker has not taken the turn over yet, so
			// its CLI is not held here. The host reconciles again in a moment.
			return reply{Error: "the turn is not held yet"}
		}
		session, _ := readSession(w.root, w.id)
		return reply{Mode: "done", Turn: result, Session: &session}
	}
	return reply{Error: "the turn is not held"}
}

// boundaryTurn answers what a held turn's CLI knows about its own state.
func (w *worker) boundaryTurn(turnID string) reply {
	h := w.heldTurn()
	if h == nil || h.turnID != turnID {
		return reply{Error: "the turn is not held"}
	}
	// The engine fills the boundary even when it reports an error, marking it Busy.
	boundary, _ := h.cli.Boundary(context.Background())
	return reply{Boundary: &boundary}
}

// compactTurn compacts on the held connection and records the outcome with the turn.
// The hold ends when the CLI confirms the compaction or fails. A compaction that runs
// too long is cut off and recorded as expired, so a CLI that hangs cannot keep the turn
// held forever and the host can retry later. A second request waits for the first.
func (w *worker) compactTurn(turnID string) reply {
	for {
		w.mu.Lock()
		h := w.held
		if h == nil || h.turnID != turnID || h.hostDone || h.expired {
			w.mu.Unlock()
			return w.notHeld(turnID)
		}
		if h.compacting {
			end := h.compactEnd
			w.mu.Unlock()
			<-end
			continue
		}
		h.compacting = true
		h.compactEnd = make(chan struct{})
		end := h.compactEnd
		limit := compactDeadline(h.holdUntil, compactLimit)
		w.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), limit)
		outcome := h.cli.Compact(ctx, func() error { return nil })
		timedOut := ctx.Err() != nil
		cancel()
		if timedOut && outcome.Failure == "" {
			outcome.Failure = "the compaction did not finish in time"
		}
		record := compactRecordOf(outcome)
		state := FinalizerStateDone
		if timedOut {
			// The CLI did not confirm, so the host finishes the turn later, as a new
			// compaction turn.
			state = FinalizerStateExpired
		}
		if err := updateTurnResult(w.root, w.id, turnID, func(r *TurnResult) {
			r.Compact = &record
			if r.Finalizer != nil {
				r.Finalizer.State = state
			}
		}); err != nil {
			fmt.Fprintln(w.stderr, "save compaction:", err)
		}
		w.mu.Lock()
		h.compacting = false
		h.hostDone = !timedOut
		h.expired = timedOut
		w.mu.Unlock()
		close(end)
		h.signalRelease()
		select {
		case <-h.done:
		case <-time.After(stopWait):
		}
		if timedOut {
			return reply{Error: outcome.Failure}
		}
		session, _ := readSession(w.root, w.id)
		return reply{Compact: &outcome, Session: &session, Turn: w.savedTurn(turnID)}
	}
}

// releaseTurn lets the held CLI exit and answers once it is gone. A second request, or
// one after the finalizer expired, returns the saved record.
func (w *worker) releaseTurn(turnID string) reply {
	for {
		w.mu.Lock()
		h := w.held
		if h == nil || h.turnID != turnID || h.hostDone || h.expired {
			w.mu.Unlock()
			return w.notHeld(turnID)
		}
		if h.compacting {
			end := h.compactEnd
			w.mu.Unlock()
			<-end
			continue
		}
		h.hostDone = true
		w.mu.Unlock()
		if err := updateTurnResult(w.root, w.id, turnID, func(r *TurnResult) {
			if r.Finalizer != nil {
				r.Finalizer.State = FinalizerStateDone
			}
		}); err != nil {
			fmt.Fprintln(w.stderr, "save finalizer:", err)
		}
		h.signalRelease()
		select {
		case <-h.done:
		case <-time.After(stopWait):
		}
		session, _ := readSession(w.root, w.id)
		return reply{Session: &session, Turn: w.savedTurn(turnID)}
	}
}

// savedTurn reads back a result that was just written.
func (w *worker) savedTurn(turnID string) *TurnResult {
	results, err := readTurnResults(w.root, w.id)
	if err != nil {
		return nil
	}
	for i := len(results) - 1; i >= 0; i-- {
		if results[i].ID == turnID {
			return &results[i]
		}
	}
	return nil
}
