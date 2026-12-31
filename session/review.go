//go:build darwin || linux

package session

import (
	"context"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/turnreview"
)

// Review looks up a managed turn's independently versioned worktree checkpoint.
func (m *Manager) Review(ctx context.Context, id, turnID string, query turnreview.Query) (turnreview.Reply, error) {
	current, err := readSession(m.root, id)
	if err != nil {
		return turnreview.Reply{}, err
	}
	var finished time.Time
	reply, err := turnreview.ReadWithTurnEnd(ctx, m.root, id, turnID, query, func() time.Time {
		saved, _ := savedTurnResult(m.root, id, turnID)
		finished = saved.Finished
		return finished
	})
	if err != nil || reply.Summary.Status != turnreview.StatusUnavailable {
		return reply, err
	}
	active := current.Active != nil && current.Active.ID == turnID
	// A turn can still produce a result while its worker is active.
	if reply.Summary.Reason == "no_baseline" && (active || hasQueuedTurn(current.Queue, turnID)) ||
		reply.Summary.Reason == turnreview.ReasonWorktreeLimit && active && finished.IsZero() {
		reply.Summary = turnreview.Summary{Status: turnreview.StatusPending}
	}
	return reply, nil
}
