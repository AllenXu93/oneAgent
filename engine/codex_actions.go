package engine

import (
	"encoding/json"

	"github.com/AllenXu93/oneAgent/engine/driver/codex"
)

type codexActions struct {
	*turnActions
	owns func(thread, turn string) bool
}

func (c *codexActions) request(in rpcIncoming, send func(any) error) bool {
	r, ok := codex.Interaction(in.method, in.params, c.owns)
	return ok && c.offer(in.id, r, func(result any) error {
		return send(map[string]any{"id": in.id, "result": result})
	}, true)
}

func (c *codexActions) answered(params json.RawMessage) {
	var msg struct {
		ID       json.RawMessage `json:"requestId"`
		ThreadID string          `json:"threadId"`
	}
	if json.Unmarshal(params, &msg) != nil || len(msg.ID) == 0 || !c.owns(msg.ThreadID, "") {
		return
	}
	c.resolve(actionID(msg.ID), nil)
}
