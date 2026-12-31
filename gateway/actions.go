//go:build darwin || linux

package gateway

import (
	"net/http"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/store"
)

func (g *Gateway) replyAction(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseControlRef(r)
	if err != nil {
		return err
	}
	if bound := authOf(r).Token.Machine; bound != "" && bound != ref.Machine {
		return forbidden("this token can only control machine %s", bound)
	}
	row, err := fleet.Get(r.Context(), g.store, ref)
	if err != nil {
		return notFound(err)
	}
	var answer engine.ActionReply
	if err := decode(r, &answer); err != nil {
		return err
	}
	if row.ManagedID == "" {
		return badRequest("this session has no managed turn")
	}
	actionID, turnID := r.PathValue("action"), r.PathValue("turn")
	if err := engine.ValidateActionAnswer(actionID, turnID, answer); err != nil {
		return badRequest("%v", err)
	}
	_, err = g.dispatchCommand(r, ref.Machine, store.Command{
		Kind: "reply_action", Engine: ref.Engine, NativeID: ref.NativeID, TurnID: turnID,
		ActionID: actionID, ActionReply: &answer,
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
