//go:build darwin || linux

package session

import (
	"context"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
)

// Compact compacts the session's context through its CLI. It is a job in the queue like
// a message: when a turn is running it waits for that turn, and never runs beside it.
// The result is a status event in the transcript, with the token counts where the CLI
// reports them.
func (m *Manager) Compact(ctx context.Context, id string) (SendResult, error) {
	return m.compact(ctx, id, newTurnID(), "")
}

// CompactWith is Compact with an instruction for the CLI to follow, such as
// what to keep in the summary. It is refused when the driver does not accept one.
func (m *Manager) CompactWith(ctx context.Context, id, prompt string) (SendResult, error) {
	return m.compact(ctx, id, newTurnID(), strings.TrimSpace(prompt))
}

// compact schedules a compaction with the given turn ID, which a host reconciling an
// expired finalizer saves first so every host waits for the same turn.
func (m *Manager) compact(ctx context.Context, id, turnID, prompt string) (SendResult, error) {
	session, err := readSession(m.root, id)
	if err != nil {
		return SendResult{}, err
	}
	driver, err := engine.Lookup(session.Engine)
	if err != nil {
		return SendResult{}, err
	}
	caps := driver.Capabilities()
	if !caps.Compact {
		return SendResult{}, fail(ErrInvalid, "%s does not support compaction", session.Engine)
	}
	if prompt != "" && !caps.CompactPrompt {
		return SendResult{}, fail(ErrInvalid, "%s does not accept compaction instructions", session.Engine)
	}
	if session.NativeID == "" {
		return SendResult{}, fail(ErrInvalid, "the session has no native ID yet; start the first turn before compacting")
	}
	return m.enqueue(id, Job{TurnID: turnID, Kind: JobCompact, TurnSpec: TurnSpec{CompactPrompt: prompt}}, true)
}
