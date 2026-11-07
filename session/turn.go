//go:build darwin || linux

package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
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
	ErrorKindSessionInvalid = "session_invalid"
	// ErrorKindInterrupted means the turn was interrupted rather than failing.
	ErrorKindInterrupted = "interrupted"
	// ErrorKindTimeout means the turn reached the deadline it was given. The session
	// stays usable.
	ErrorKindTimeout = "timeout"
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

// appendTurnResult saves a finished turn. Only the worker writes while it is alive; the
// manager writes only when no worker is, so no lock is needed. The file keeps the most
// recent maxTurnResults.
func appendTurnResult(root, id string, result TurnResult) error {
	path, err := turnResultsPath(root, id)
	if err != nil {
		return err
	}
	results, err := readTurnResults(root, id)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	kept := append(results, result)
	if extra := len(kept) - maxTurnResults; extra > 0 {
		kept = kept[extra:]
	}
	for _, r := range kept {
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
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// turnResultOf builds the saved result of a finished turn.
func turnResultOf(active ActiveTurn, result engine.Result, status, kind string) TurnResult {
	saved := TurnResult{
		ID: active.ID, N: active.N, Status: status,
		NativeID: result.NativeID, Model: result.Model, Effort: result.Effort,
		ErrorKind: kind, Started: active.Started, Finished: time.Now().UTC(),
		Labels: active.Labels,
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
	case errors.Is(result.Err, engine.ErrSessionInvalid):
		return StatusFailed, ErrorKindSessionInvalid
	}
	return StatusFailed, ""
}
