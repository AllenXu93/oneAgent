//go:build darwin || linux

package session

import (
	"context"

	"github.com/AllenXu93/oneAgent/engine"
)

// ReplyAction resolves a request on the active, matching worker turn.
func (m *Manager) ReplyAction(ctx context.Context, id, turnID, actionID string, answer engine.ActionReply) error {
	if err := engine.ValidateActionAnswer(actionID, turnID, answer); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s, err := readSession(m.root, id)
	if err != nil {
		return err
	}
	if s.Active == nil || s.Active.ID != turnID {
		return engine.ErrActionGone
	}
	_, err = request(m.root, id, message{Type: "reply_action", TurnID: turnID, ActionID: actionID, ActionReply: &answer})
	return err
}

func (w *worker) replyAction(req message) reply {
	w.mu.Lock()
	active, id := w.active, w.activeID
	w.mu.Unlock()
	if id != req.TurnID || active == nil || active.ReplyAction == nil {
		return reply{Error: engine.ErrActionGone.Error()}
	}
	if req.ActionReply == nil {
		return reply{Error: "an answer is required"}
	}
	if err := active.ReplyAction(req.ActionID, *req.ActionReply); err != nil {
		return reply{Error: err.Error()}
	}
	return reply{}
}
