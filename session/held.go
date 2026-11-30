//go:build darwin || linux

package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/testwait"
)

// HeldTurn is one turn whose result is out while its CLI waits for the host's
// finalizer. Pending returns these, now or after a restart; Compact and Release finish
// the wait. Finishing twice is not an error: the worker keeps the first outcome and
// hands back the saved record.
type HeldTurn struct {
	m      *Manager
	id     string
	turnID string
	result TurnResult
}

// Result is the turn that ended, as it was when Pending returned it. Turn reads the
// saved record again, including the finalizer's outcome.
func (h *HeldTurn) Result() TurnResult { return h.result }

// TurnID names the held turn.
func (h *HeldTurn) TurnID() string { return h.turnID }

// Session reads the session as it is now, including the turn's queue.
func (h *HeldTurn) Session() (Session, error) { return readSession(h.m.root, h.id) }

// PendingOptions selects the turns Pending returns. An empty value returns every turn
// waiting for its finalizer.
type PendingOptions struct {
	// Finalizer matches the name the host gave when it sent the turn.
	Finalizer string
	// Labels must all be on the turn, the same way ListOptions.Labels works on a
	// session. A host puts its dispatch ID here.
	Labels map[string]string
	// IncludeExpired also returns turns whose finalizer expired before the host ran it.
	// Their CLI is gone, so Compact runs the compaction as a new turn of the session;
	// Release only records that the host did not need one. Either way the turn is
	// finished, so the same reconciliation loop handles both kinds.
	IncludeExpired bool
}

// Pending lists the turns whose result is out and whose finalizer has not run. It is
// the source of truth for reconciliation: a host that restarted, missed a notification
// or runs beside another host finds the same turns here, and finishing one is
// idempotent, so first come is fine.
func (m *Manager) Pending(ctx context.Context, opts PendingOptions) ([]*HeldTurn, error) {
	// list inspects each session, so a turn whose worker died is taken over first and
	// can be held again. The caller's context does not stop file work.
	sessions, err := m.list()
	if err != nil {
		return nil, err
	}
	pending := []*HeldTurn{}
	for _, session := range sessions {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// A held turn is on the session's Active, because its worker is still waiting.
		if session.Active != nil && session.Active.Held && session.Active.Finalizer != "" &&
			(opts.Finalizer == "" || session.Active.Finalizer == opts.Finalizer) &&
			hasLabels(session.Active.Labels, opts.Labels) {
			result, ok := savedTurnResult(m.root, session.ID, session.Active.ID)
			if ok && result.Finalizer != nil && result.Finalizer.State == FinalizerStateHeld {
				pending = append(pending, &HeldTurn{m: m, id: session.ID, turnID: session.Active.ID, result: result})
			}
		}
		// An expired turn is only in its saved result: the worker let its CLI go and the
		// turn ended.
		if !opts.IncludeExpired {
			continue
		}
		results, err := readTurnResults(m.root, session.ID)
		if err != nil {
			continue
		}
		for _, result := range results {
			if result.Finalizer == nil {
				continue
			}
			// A compaction another host scheduled is pending too: this host waits for
			// the same turn instead of scheduling one.
			if result.Finalizer.State != FinalizerStateExpired && result.Finalizer.State != FinalizerStateCompacting {
				continue
			}
			if opts.Finalizer != "" && result.Finalizer.Name != opts.Finalizer {
				continue
			}
			if !hasLabels(result.Labels, opts.Labels) {
				continue
			}
			pending = append(pending, &HeldTurn{m: m, id: session.ID, turnID: result.ID, result: result})
		}
	}
	return pending, nil
}

// Notify returns a channel that receives when the set of pending turns may have
// changed, so a reconciliation loop can wait instead of polling. It is only an
// accelerator: a missed signal costs a later pass over Pending, never a turn. The
// watcher runs until ctx is done, so a Manager that is no longer used stops reading the
// session files; calling Notify again afterwards starts a new watcher. A host that
// restarted should call Pending once before waiting on this.
func (m *Manager) Notify(ctx context.Context) <-chan struct{} {
	m.notifyMu.Lock()
	defer m.notifyMu.Unlock()
	if m.notifyCh == nil {
		m.notifyCh = make(chan struct{}, 1)
	}
	if !m.notifyRunning && ctx.Err() == nil {
		m.notifyRunning = true
		every := m.notifyEvery
		if every == 0 {
			every = 500 * time.Millisecond
		}
		every = testwait.Period(every)
		go m.watchPending(ctx, every)
	}
	return m.notifyCh
}

// watchPending signals Notify when the set of held turns changes. It reads the session
// files without inspecting them, so it never starts a worker by itself. It stops when
// ctx ends.
func (m *Manager) watchPending(ctx context.Context, every time.Duration) {
	defer func() {
		m.notifyMu.Lock()
		m.notifyRunning = false
		m.notifyMu.Unlock()
	}()
	last := ""
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		now, err := m.pendingSignature()
		if err == nil && now != last {
			last = now
			select {
			case m.notifyCh <- struct{}{}:
			default:
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

func (m *Manager) pendingSignature() (string, error) {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return "", err
	}
	held := []string{}
	for _, entry := range entries {
		if !validID.MatchString(entry.Name()) {
			continue
		}
		session, err := readSession(m.root, entry.Name())
		if err != nil {
			continue
		}
		if session.Active != nil && session.Active.Held {
			held = append(held, session.ID+":"+session.Active.ID)
		}
	}
	sort.Strings(held)
	return strings.Join(held, ","), nil
}

// Boundary reads the CLI's end state: how full its context is, whether work is still
// running in it, and whether the turn took messages after it started. It only answers
// while the CLI is held.
func (h *HeldTurn) Boundary(ctx context.Context) (engine.Boundary, error) {
	resp, err := requestCtx(ctx, h.m.root, h.id, message{Type: "boundary", TurnID: h.turnID})
	if err != nil {
		return engine.Boundary{}, err
	}
	if resp.Boundary == nil {
		return engine.Boundary{}, errors.New("the worker returned no boundary")
	}
	return *resp.Boundary, nil
}

// Compact asks the CLI to compact the conversation on the connection the held turn kept
// open. It returns when the CLI has confirmed it or has failed, after which the hold
// ends; the record is saved with the turn. A turn whose finalizer expired has no CLI
// left, so its compaction runs as a new turn of the session and is recorded the same
// way. A second call returns the saved record. A non-nil error means the turn was not
// compacted.
func (h *HeldTurn) Compact(ctx context.Context) (CompactRecord, error) {
	if result, ok := savedTurnResult(h.m.root, h.id, h.turnID); ok && result.Finalizer != nil {
		switch result.Finalizer.State {
		case FinalizerStateDone:
			// Another host finished it, by compacting or by releasing.
			if result.Compact != nil {
				return *result.Compact, nil
			}
			return CompactRecord{}, nil
		case FinalizerStateExpired, FinalizerStateCompacting:
			return h.compactAsTurn(ctx)
		}
	}
	resp, err := requestCtx(ctx, h.m.root, h.id, message{Type: "compact", TurnID: h.turnID})
	if err != nil {
		return CompactRecord{}, err
	}
	if resp.Compact != nil {
		return compactRecordOf(*resp.Compact), nil
	}
	// The turn was already finished; answer with what was saved.
	if resp.Turn != nil && resp.Turn.Compact != nil {
		return *resp.Turn.Compact, nil
	}
	return CompactRecord{}, nil
}

// compactAsTurn compacts a turn whose CLI is gone. The session compacts as a new turn,
// the same as Manager.Compact, and the outcome is saved on the turn that expired, so a
// host that restarts does not compact it again.
//
// Scheduling the compaction is claimed under the turn-results lock: the turn records
// which compaction turn runs for it, and that ID is what every host waits for. The turn
// is queued after the lock is released, since queueing may wait on a worker's socket.
// A host that finds a `compacting` turn whose ID is in neither the queue nor the
// results queues that same ID, and both enqueue and the worker recognise a turn they
// already have, so the compaction still runs once.
func (h *HeldTurn) compactAsTurn(ctx context.Context) (CompactRecord, error) {
	var (
		record      CompactRecord
		done        bool
		compactTurn string
	)
	if err := updateTurnResult(h.m.root, h.id, h.turnID, func(r *TurnResult) {
		if r.Finalizer == nil {
			return
		}
		switch r.Finalizer.State {
		case FinalizerStateDone:
			done = true
			if r.Compact != nil {
				record = *r.Compact
			}
			return
		case FinalizerStateExpired:
			r.Finalizer.State = FinalizerStateCompacting
			if r.Finalizer.CompactTurn == "" {
				r.Finalizer.CompactTurn = newTurnID()
			}
		case FinalizerStateCompacting:
			// A host that claimed the turn and stopped before queueing it leaves this
			// state; the ID it wrote is the one to queue.
			if r.Finalizer.CompactTurn == "" {
				r.Finalizer.CompactTurn = newTurnID()
			}
		}
		compactTurn = r.Finalizer.CompactTurn
	}); err != nil {
		return CompactRecord{}, err
	}
	if done {
		return record, nil
	}
	if compactTurn == "" {
		// The record is no longer the one Pending returned.
		if result, ok := savedTurnResult(h.m.root, h.id, h.turnID); ok && result.Compact != nil {
			return *result.Compact, nil
		}
		return CompactRecord{}, nil
	}
	if _, err := h.m.compact(ctx, h.id, compactTurn, ""); err != nil {
		// The claim stays, so the next pass queues the same turn instead of a new one.
		return CompactRecord{}, err
	}
	turn, err := h.m.WaitTurn(ctx, h.id, compactTurn)
	if err != nil {
		// The compaction turn is still recorded, so this is not scheduled again.
		return CompactRecord{}, err
	}
	record = CompactRecord{
		Failure: turn.Error, Status: turn.Status,
		Started: turn.Started, Finished: turn.Finished,
	}
	if err := updateTurnResult(h.m.root, h.id, h.turnID, func(r *TurnResult) {
		r.Compact = &record
		if r.Finalizer != nil {
			r.Finalizer.State = FinalizerStateDone
		}
	}); err != nil {
		return CompactRecord{}, err
	}
	return record, nil
}

// Release lets the CLI exit without compacting and returns when it is gone. A second
// call does nothing. On a turn whose finalizer expired only the record changes: the CLI
// is already gone.
func (h *HeldTurn) Release(ctx context.Context) error {
	if result, ok := savedTurnResult(h.m.root, h.id, h.turnID); ok && result.Finalizer != nil {
		switch result.Finalizer.State {
		case FinalizerStateDone:
			return nil
		case FinalizerStateExpired, FinalizerStateCompacting:
			return updateTurnResult(h.m.root, h.id, h.turnID, func(r *TurnResult) {
				if r.Finalizer != nil {
					r.Finalizer.State = FinalizerStateDone
				}
			})
		}
	}
	_, err := requestCtx(ctx, h.m.root, h.id, message{Type: "release", TurnID: h.turnID})
	return err
}

// requestCtx is request with the caller's deadline, or a generous one: a compaction can
// take minutes, and the usual twenty seconds would cut it off.
func requestCtx(ctx context.Context, root, id string, req message) (reply, error) {
	conn, err := connect(root, id)
	if err != nil {
		return reply{}, err
	}
	defer conn.Close()
	deadline := time.Now().Add(30 * time.Minute)
	if d, ok := ctx.Deadline(); ok {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		if ctx.Err() != nil {
			return reply{}, ctx.Err()
		}
		return reply{}, err
	}
	resp, err := decodeReply(json.NewDecoder(conn))
	if err != nil && ctx.Err() != nil {
		return reply{}, ctx.Err()
	}
	return resp, err
}

func decodeReply(dec *json.Decoder) (reply, error) {
	var resp reply
	if err := dec.Decode(&resp); err != nil {
		return reply{}, err
	}
	if resp.Error != "" {
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}
