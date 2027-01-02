//go:build darwin || linux

package session

import (
	"context"
	"encoding/json"

	"github.com/AllenXu93/oneAgent/engine"
)

func (t *ActiveTurn) applyAction(e engine.Event) {
	if e.Kind == engine.ActionResolved {
		delete(t.PendingActions, e.CallID)
		return
	}
	var action struct{ ID, Kind string }
	if json.Unmarshal(e.Input, &action) != nil || action.ID != e.CallID || action.Kind == "" {
		return
	}
	if t.PendingActions == nil {
		t.PendingActions = make(map[string]string)
	}
	t.PendingActions[e.CallID] = action.Kind
}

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
