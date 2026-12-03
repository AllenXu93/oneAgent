//go:build darwin || linux

package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/testwait"
)

// Turn statuses that a turn result can report besides the session's own. A turn that
// has not started is queued; one that is running is in_progress. The rest are the
// finished states, named as the session names them.
const (
	TurnQueued     = "queued"
	TurnInProgress = "in_progress"
)

// Error kinds a host acts on. Anything else is a plain failure.
const (
	// ErrorKindSessionInvalid means the CLI rejected the native session ID it was
	// asked to resume; the host should not keep using that ID.
	ErrorKindSessionInvalid = engine.ErrorKindSessionInvalid
	// ErrorKindInterrupted means the turn was interrupted rather than failing.
	ErrorKindInterrupted = engine.ErrorKindInterrupted
	// ErrorKindTimeout means the turn reached the deadline it was given. The session
	// stays usable.
	ErrorKindTimeout = "timeout"
	// ErrorKindBusy means another process holds the conversation's writer, so the turn
	// could not start. The session stays usable; the send can be retried later.
	ErrorKindBusy = engine.ErrorKindBusy
)

// maxTurnResults is how many finished turns are kept for a session. Older ones are
// dropped when the file is rewritten; the transcript still has their events.
const maxTurnResults = 200

// TurnResult is one turn's terminal value, saved when the turn ends so a host that sent
// the message can read it back after a restart. Output is the CLI's final reply, the
// same text the transcript records as this turn's last assistant event.
type TurnResult struct {
	ID     string `json:"id"`
	N      int    `json:"n"`
	Status string `json:"status"`
	Output string `json:"output,omitempty"`
	// NativeID, Model and Effort are what the turn ran with, as the CLI reported them.
	NativeID string `json:"native_id,omitempty"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
	Error    string `json:"error,omitempty"`
	// ErrorKind names the errors a host can act on; see the ErrorKind constants.
	ErrorKind string    `json:"error_kind,omitempty"`
	Started   time.Time `json:"started_at,omitzero"`
	Finished  time.Time `json:"finished_at,omitzero"`
	// Labels are the turn's own, as the host set them when it sent the message.
	Labels map[string]string `json:"labels,omitempty"`
	// Finalizer is this turn's finalizer and whether it still waits for the host.
	Finalizer *FinalizerRecord `json:"finalizer,omitempty"`
	// Compact is the compaction a host ran on the held turn, once it has finished.
	Compact *CompactRecord `json:"compact,omitempty"`
}

// Finalizer states. A host reconciles with Pending and finishes with Compact or
// Release; the worker records which happened.
const (
	// FinalizerStateHeld means the result is out and the CLI is still waiting.
	FinalizerStateHeld = "held"
	// FinalizerStateDone means the host ran the finalizer.
	FinalizerStateDone = "done"
	// FinalizerStateExpired means the CLI went before the host ran it: its TTL ran out,
	// a new message took the session, or the CLI could not be kept. The host can still
	// compact it as a new turn.
	FinalizerStateExpired = "expired"
	// FinalizerStateCompacting means a host scheduled that compaction. CompactTurn names
	// the turn to wait for, so a second host or a restarted one waits for the same
	// compaction instead of scheduling another.
	FinalizerStateCompacting = "compacting"
)

// FinalizerRecord says what the turn was waiting for and how it ended. Name is the
// host's, such as "senate/compact"; oneAgent only knows it must not reap the CLI until
// the host says it is done.
type FinalizerRecord struct {
	Name  string `json:"name"`
	State string `json:"state"`
	// CompactTurn is the session turn that compacts it, once a host has scheduled one
	// for a finalizer that expired.
	CompactTurn string `json:"compact_turn,omitempty"`
}

// CompactRecord is one compaction of a held turn, saved with the turn so a host that
// restarted can reconcile what happened. Failure is empty when the CLI confirmed it.
type CompactRecord struct {
	Failure  string    `json:"failure,omitempty"`
	CLITurn  string    `json:"cli_turn,omitempty"`
	ItemID   string    `json:"item_id,omitempty"`
	Status   string    `json:"status,omitempty"`
	Started  time.Time `json:"started_at,omitzero"`
	Finished time.Time `json:"finished_at,omitzero"`
}

func compactRecordOf(outcome engine.CompactOutcome) CompactRecord {
	started, finished := outcome.ItemStartedAt, outcome.ItemCompletedAt
	if started.IsZero() {
		started = outcome.TurnStartedAt
	}
	if finished.IsZero() {
		finished = outcome.TurnCompletedAt
	}
	return CompactRecord{
		Failure: outcome.Failure, CLITurn: outcome.TurnID, ItemID: outcome.ItemID,
		Status: outcome.TurnStatus, Started: started, Finished: finished,
	}
}

func turnResultsPath(root, id string) (string, error) {
	dir, err := sessionDir(root, id)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "turns.jsonl"), nil
}

// readTurnResults returns the saved results oldest first. A line without its newline is
// an append still in progress; it is ignored, as is a line that does not parse.
func readTurnResults(root, id string) ([]TurnResult, error) {
	path, err := turnResultsPath(root, id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	end := bytes.LastIndexByte(data, '\n') + 1
	results := []TurnResult{}
	for _, line := range bytes.Split(data[:end], []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var result TurnResult
		if err = json.Unmarshal(line, &result); err != nil {
			continue
		}
		results = append(results, result)
	}
	return results, nil
}

// appendTurnResult saves a finished turn. A turn with the same ID is replaced, not
// repeated: a held turn is updated with its finalizer's outcome. The file keeps the
// most recent maxTurnResults.
func appendTurnResult(root, id string, result TurnResult) error {
	return appendWorkerResult(root, id, result, nil)
}

func appendWorkerResult(root, id string, result TurnResult, receipt *CompletionReceipt) error {
	var receiptErr error
	err := changeTurnResults(root, id, func(results []TurnResult) ([]TurnResult, error) {
		replaced := false
		for i := range results {
			if results[i].ID == result.ID {
				if receipt != nil {
					// The durable result won before the worker was replayed.
					return results, nil
				}
				results[i], replaced = result, true
				break
			}
		}
		if !replaced {
			if receipt != nil {
				// Turn ordinals are assigned serially by this run. A stale turn
				// can be older than the bounded result file, even after restart.
				if result.N > 0 {
					for _, saved := range results {
						if saved.N >= result.N {
							return results, nil
						}
					}
					// Queued cancellations have no ordinal. They can prune every
					// numbered result while the managed session still has its turn.
					run, err := readSession(root, id)
					if err == nil && (run.Active == nil || run.Active.N != result.N || run.Active.ID != result.ID) {
						return results, nil
					}
				}
				// An unavailable notification spool must not discard the CLI result.
				receiptErr = prepareReceipt(root, *receipt)
			}
			results = append(results, result)
		}
		if extra := len(results) - maxTurnResults; extra > 0 {
			results = results[extra:]
		}
		return results, nil
	})
	return errors.Join(err, receiptErr)
}

// updateTurnResult changes a saved turn, such as recording the finalizer's outcome on a
// held turn. The turn must already be there.
func updateTurnResult(root, id, turnID string, change func(*TurnResult)) error {
	return changeTurnResults(root, id, func(results []TurnResult) ([]TurnResult, error) {
		for i := range results {
			if results[i].ID == turnID {
				change(&results[i])
				return results, nil
			}
		}
		return results, fail(ErrNotFound, "session %s has no turn %s", id, turnID)
	})
}

// changeTurnResults reads, changes and replaces the saved turns under a lock. A worker
// and a manager can both write while the worker is alive, for example when a stop marks
// a turn cancelled as the worker records the finalizer, so a read-modify-write without
// the lock would lose one of the updates. The rename keeps a reader from seeing a
// half-written file.
//
// The change function must stay short and must not wait on a worker: a control request
// to a worker can take seconds, and a worker that later takes this lock while answering
// would deadlock with it. Record what to do here, and do it after the lock is released.
func changeTurnResults(root, id string, change func([]TurnResult) ([]TurnResult, error)) error {
	dir, err := sessionDir(root, id)
	if err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "turns.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	results, err := readTurnResults(root, id)
	if err != nil {
		return err
	}
	recoveryErr := settleReceipt(root, id, results)
	if change == nil {
		return recoveryErr
	}
	if results, err = change(results); err != nil {
		return err
	}
	if err = writeTurnResults(root, id, results); err != nil {
		return err
	}
	return errors.Join(recoveryErr, settleReceipt(root, id, results))
}

// savedTurnResult returns a finished turn's saved result.
func savedTurnResult(root, id, turnID string) (TurnResult, bool) {
	results, err := readTurnResults(root, id)
	if err != nil {
		return TurnResult{}, false
	}
	for _, result := range results {
		if result.ID == turnID {
			return result, true
		}
	}
	return TurnResult{}, false
}

// hasTurnResult reports whether this turn already has a saved result.
func hasTurnResult(root, id, turnID string) bool {
	_, ok := savedTurnResult(root, id, turnID)
	return ok
}

// writeTurnResults replaces the file atomically.
func writeTurnResults(root, id string, results []TurnResult) error {
	path, err := turnResultsPath(root, id)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	for _, r := range results {
		data, err := json.Marshal(r)
		if err != nil {
			return err
		}
		buf.Write(append(data, '\n'))
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".turns-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err = temp.Write(buf.Bytes()); err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}

// Turn returns a turn of a session: its saved result once it has finished, or its
// current state while it waits or runs. A turn that never existed is ErrNotFound.
func (m *Manager) Turn(ctx context.Context, id, turnID string) (TurnResult, error) {
	if turnID == "" {
		return TurnResult{}, fail(ErrInvalid, "a turn ID is required")
	}
	results, err := readTurnResults(m.root, id)
	if err != nil {
		return TurnResult{}, err
	}
	for _, result := range results {
		if result.ID == turnID {
			return result, nil
		}
	}
	session, err := readSession(m.root, id)
	if err != nil {
		return TurnResult{}, err
	}
	if session.Active != nil && session.Active.ID == turnID {
		return TurnResult{ID: turnID, N: session.Active.N, Status: TurnInProgress, Started: session.Active.Started, Labels: session.Active.Labels}, nil
	}
	for _, job := range session.Queue {
		if job.TurnID == turnID {
			return TurnResult{ID: turnID, Status: TurnQueued, Labels: job.Labels}, nil
		}
	}
	return TurnResult{}, fail(ErrNotFound, "session %s has no turn %s", id, turnID)
}

// WaitTurn waits for a turn to finish and returns its saved result. While it waits it
// checks the session, so a change that only a new worker can make (a takeover after a
// kill) happens without the caller polling. The context ending stops the wait; the
// turn keeps running.
func (m *Manager) WaitTurn(ctx context.Context, id, turnID string) (TurnResult, error) {
	for {
		result, err := m.Turn(ctx, id, turnID)
		if err != nil {
			return TurnResult{}, err
		}
		switch result.Status {
		case StatusCompleted, StatusFailed, StatusIncomplete, StatusCancelled:
			return result, nil
		}
		// Inspect recovers a session whose worker died; a turn waiting on one would
		// otherwise never finish.
		if _, err = m.Get(ctx, id); err != nil {
			return TurnResult{}, err
		}
		select {
		case <-ctx.Done():
			return TurnResult{}, ctx.Err()
		case <-time.After(testwait.Period(100 * time.Millisecond)):
		}
	}
}

// turnResultOf builds the saved result of a finished turn.
func turnResultOf(active ActiveTurn, result engine.Result, status, kind string, finalizer *FinalizerRecord) TurnResult {
	saved := TurnResult{
		ID: active.ID, N: active.N, Status: status,
		NativeID: result.NativeID, Model: result.Model, Effort: result.Effort,
		ErrorKind: kind, Started: active.Started, Finished: time.Now().UTC(),
		Labels: active.Labels, Finalizer: finalizer,
	}
	switch {
	case kind == ErrorKindTimeout:
		saved.Error = "the turn reached its deadline"
	case result.Err != nil && status != StatusCancelled:
		saved.Error = result.Err.Error()
	}
	if status == StatusCompleted || status == StatusIncomplete {
		saved.Output = result.Output
	}
	return saved
}

// turnStatus says how a finished turn should be reported, and the error kind a host
// acts on. A stopped or cancelled turn is cancelled whatever the CLI reported; a turn
// that reached its deadline is incomplete, not failed.
func turnStatus(active ActiveTurn, result engine.Result, cancelled, timedOut, stopping bool) (status, kind string) {
	switch {
	case cancelled || stopping:
		return StatusCancelled, ""
	case timedOut:
		return StatusIncomplete, ErrorKindTimeout
	case result.Err == nil:
		return StatusCompleted, ""
	case errors.Is(result.Err, engine.ErrInterrupted):
		return StatusIncomplete, ErrorKindInterrupted
	case errors.Is(result.Err, engine.ErrSessionBusy):
		return StatusIncomplete, ErrorKindBusy
	case errors.Is(result.Err, engine.ErrSessionInvalid):
		return StatusFailed, ErrorKindSessionInvalid
	}
	return StatusFailed, ""
}
