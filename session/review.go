//go:build darwin || linux

package session

import (
	"context"

	"github.com/AllenXu93/oneAgent/turnreview"
)

// Review looks up a managed turn's independently versioned worktree checkpoint.
func (m *Manager) Review(ctx context.Context, id, turnID string, query turnreview.Query) (turnreview.Reply, error) {
	current, err := readSession(m.root, id)
	if err != nil {
		return turnreview.Reply{}, err
	}
	reply, err := turnreview.Read(ctx, m.root, id, turnID, query)
	if err != nil || reply.Summary.Status != turnreview.StatusUnavailable || reply.Summary.Reason != "no_baseline" {
		return reply, err
	}
	// A just-started or queued turn has not written its checkpoint record yet.
	if current.Active != nil && current.Active.ID == turnID || hasQueuedTurn(current.Queue, turnID) {
		reply.Summary = turnreview.Summary{Status: turnreview.StatusPending}
	}
	return reply, nil
}
