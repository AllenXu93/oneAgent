package codex

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/engine/driver/action"
)

func Interaction(method string, params json.RawMessage, owns func(string, string) bool) (action.Request, bool) {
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
		Permissions           json.RawMessage   `json:"permissions"`
		AdditionalPermissions json.RawMessage   `json:"additionalPermissions"`
		Available             []json.RawMessage `json:"availableDecisions"`
		Questions             []struct {
			action.ActionQuestion
			Secret bool `json:"isSecret"`
		} `json:"questions"`
	}
	if len(params) > 64<<10 || json.Unmarshal(params, &data) != nil ||
		data.TurnID == "" || !owns(data.ThreadID, data.TurnID) {
		return action.Request{}, false
	}
	a := action.Action{Reason: data.Reason, CWD: data.CWD}
	switch method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		a.Kind, a.Command = "command", data.Command
		if data.NetworkApproval != nil {
			a.Kind, a.Command = "network", data.NetworkApproval.Protocol+": "+data.NetworkApproval.Host
		}
		if method == "item/fileChange/requestApproval" {
			a.Kind, a.Command = "files", data.GrantRoot
		}
		if raw := string(data.AdditionalPermissions); raw != "" && raw != "null" {
			a.Command += "\n额外权限 " + raw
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
			return action.Request{}, false
		}
	case "item/permissions/requestApproval":
		var perms map[string]json.RawMessage
		if json.Unmarshal(data.Permissions, &perms) != nil || len(perms) == 0 {
			return action.Request{}, false
		}
		a.Kind = "permissions"
		a.Command = string(data.Permissions)
		a.Decisions = []string{"grantTurn", "decline"}
		return action.Request{Action: a, Encode: func(reply action.ActionReply) any {
			granted := json.RawMessage("{}")
			if reply.Decision == "grantTurn" {
				granted = data.Permissions
			}
			return map[string]any{"permissions": granted, "scope": "turn"}
		}}, true
	case "item/tool/requestUserInput":
		a.Kind = "input"
		if len(data.Questions) == 0 || len(data.Questions) > 3 {
			return action.Request{}, false
		}
		for _, item := range data.Questions {
			q := item.ActionQuestion
			q.MultiSelect = false
			q.Prefill = ""
			q.Placeholder = ""
			if item.Secret || q.ID == "" || strings.TrimSpace(q.Question) == "" ||
				slices.ContainsFunc(a.Questions, func(prior action.ActionQuestion) bool { return prior.ID == q.ID }) {
				return action.Request{}, false
			}
			a.Questions = append(a.Questions, q)
		}
	default:
		return action.Request{}, false
	}

	return action.Request{Action: a, Encode: func(reply action.ActionReply) any {
		if a.Kind != "input" {
			return map[string]string{"decision": reply.Decision}
		}
		answers := make(map[string]any, len(a.Questions))
		for _, q := range a.Questions {
			answers[q.ID] = map[string][]string{"answers": {reply.Answers[q.ID]}}
		}
		return map[string]any{"answers": answers}
	}}, true
}
