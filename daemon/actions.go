//go:build darwin || linux

package daemon

import (
	"context"
	"fmt"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

type FleetActionReply struct {
	Key      string             `json:"key"`
	TurnID   string             `json:"turn_id"`
	ActionID string             `json:"action_id"`
	Answer   engine.ActionReply `json:"answer"`
}

func (f *Fleet) ReplyAction(ctx context.Context, p FleetActionReply) error {
	if err := engine.ValidateActionAnswer(p.ActionID, p.TurnID, p.Answer); err != nil {
		return err
	}
	route, _, ok := f.lookup(p.Key)
	if !ok {
		return fmt.Errorf("未知 session %s", p.Key)
	}
	switch route.kind {
	case fleetManaged:
		return f.manager.ReplyAction(ctx, route.managed, p.TurnID, p.ActionID, p.Answer)
	case fleetRemote:
		client := f.remoteClient()
		if client == nil {
			return f.remoteUnavailable("回复远端请求")
		}
		_, err := client.Dispatch(ctx, route.machine, store.Command{
			Kind: "reply_action", Engine: route.engine, NativeID: route.native, TurnID: p.TurnID,
			ActionID: p.ActionID, ActionReply: &p.Answer,
		})
		return err
	default:
		return engine.ErrActionGone
	}
}

func (d *daemon) replyAction(ctx context.Context, c store.Command) error {
	if c.ActionReply == nil || c.Engine != "codex" || c.NativeID == "" {
		return engine.ErrActionGone
	}
	ref := store.Ref{Machine: d.cfg.Machine, Engine: c.Engine, NativeID: c.NativeID}
	if _, err := d.db.GetSession(ctx, ref); err != nil {
		return err
	}
	run, err := d.sessions.ManagedConversationID(ctx, ref.Engine+":"+ref.NativeID)
	if err != nil {
		return err
	}
	return d.sessions.ReplyAction(ctx, run, c.TurnID, c.ActionID, *c.ActionReply)
}
