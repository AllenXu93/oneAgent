package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"sync"
)

type codexAction struct {
	action Action
	send   func(any) error
	sent   bool
}

type codexActions struct {
	mu      sync.Mutex
	pending map[string]*codexAction
	sink    Sink
	owns    func(thread, turn string) bool
}

func actionID(raw json.RawMessage) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

func (c *codexActions) request(in rpcIncoming, send func(any) error) bool {
	var data struct {
		ThreadID        string `json:"threadId"`
		TurnID          string `json:"turnId"`
		Reason          string `json:"reason"`
		CWD             string `json:"cwd"`
		Command         string `json:"command"`
		GrantRoot       string `json:"grantRoot"`
		NetworkApproval *struct {
			Host     string `json:"host"`
			Protocol string `json:"protocol"`
		} `json:"networkApprovalContext"`
		AdditionalPermissions json.RawMessage   `json:"additionalPermissions"`
		Available             []json.RawMessage `json:"availableDecisions"`
		Questions             []struct {
			ActionQuestion
			Secret bool `json:"isSecret"`
		} `json:"questions"`
	}
	if len(in.params) > 64<<10 || json.Unmarshal(in.params, &data) != nil ||
		data.TurnID == "" || !c.owns(data.ThreadID, data.TurnID) {
		return false
	}
	a := Action{ID: actionID(in.id), Reason: data.Reason, CWD: data.CWD}
	switch in.method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		if raw := string(data.AdditionalPermissions); raw != "" && raw != "null" {
			return false
		}
		a.Kind, a.Command = "command", data.Command
		if data.NetworkApproval != nil {
			a.Kind, a.Command = "network", data.NetworkApproval.Protocol+": "+data.NetworkApproval.Host
		}
		if in.method == "item/fileChange/requestApproval" {
			a.Kind, a.Command = "files", data.GrantRoot
		}
		// Only one-off approval is offered. Session or permanent policy edits
		// belong to the native CLI's permission settings.
		for _, decision := range []string{"accept", "decline", "cancel"} {
			if len(data.Available) == 0 || slices.ContainsFunc(data.Available, func(raw json.RawMessage) bool {
				var value string
				return json.Unmarshal(raw, &value) == nil && value == decision
			}) {
				a.Decisions = append(a.Decisions, decision)
			}
		}
		if len(a.Decisions) == 0 {
			return false
		}
	case "item/tool/requestUserInput":
		a.Kind = "input"
		if len(data.Questions) == 0 || len(data.Questions) > 3 {
			return false
		}
		for _, item := range data.Questions {
			q := item.ActionQuestion
			if item.Secret || q.ID == "" || strings.TrimSpace(q.Question) == "" ||
				slices.ContainsFunc(a.Questions, func(prior ActionQuestion) bool { return prior.ID == q.ID }) {
				return false
			}
			a.Questions = append(a.Questions, q)
		}
	default:
		return false
	}
	c.mu.Lock()
	if c.pending[a.ID] != nil || len(c.pending) >= 16 {
		exists := c.pending[a.ID] != nil
		c.mu.Unlock()
		return exists
	}
	c.pending[a.ID] = &codexAction{action: a, send: func(result any) error {
		return send(map[string]any{"id": in.id, "result": result})
	}}
	c.mu.Unlock()
	deliver(c.sink, a.event(ActionRequested), nil)
	return true
}

func (c *codexActions) answered(params json.RawMessage) {
	var msg struct {
		ID       json.RawMessage `json:"requestId"`
		ThreadID string          `json:"threadId"`
	}
	if json.Unmarshal(params, &msg) != nil || len(msg.ID) == 0 || !c.owns(msg.ThreadID, "") {
		return
	}
	id := actionID(msg.ID)
	c.mu.Lock()
	pending := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if pending != nil {
		deliver(c.sink, (Action{ID: id}).event(ActionResolved), nil)
	}
}

func (c *codexActions) reply(id string, answer ActionReply) error {
	c.mu.Lock()
	pending := c.pending[id]
	if pending == nil || pending.sent {
		c.mu.Unlock()
		return ErrActionGone
	}
	result, err := pending.action.wireReply(answer)
	if err != nil {
		c.mu.Unlock()
		return err
	}
	pending.sent = true
	c.mu.Unlock()
	if err := pending.send(result); err != nil {
		c.mu.Lock()
		pending.sent = false
		c.mu.Unlock()
		return err
	}
	return nil
}
