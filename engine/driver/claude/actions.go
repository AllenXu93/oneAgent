// Package claude translates Claude Code's stream-json control channel.
package claude

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/AllenXu93/oneAgent/engine/driver/action"
)

type Control struct {
	Type    string `json:"type"`
	ID      string `json:"request_id"`
	Request struct {
		Subtype string          `json:"subtype"`
		Tool    string          `json:"tool_name"`
		Input   json.RawMessage `json:"input"`
		Reason  string          `json:"description"`
	} `json:"request"`
}

func (c Control) Response(result any) any {
	return map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": c.ID, "response": result}}
}

func Denied() any {
	return map[string]string{"behavior": "deny", "message": "Permission denied by the user."}
}

func (c Control) Interaction(cwd string) (action.Request, bool) {
	req := c.Request
	var input map[string]json.RawMessage
	if req.Subtype != "can_use_tool" || req.Tool == "" || len(req.Input) > 64<<10 || json.Unmarshal(req.Input, &input) != nil || input == nil {
		return action.Request{}, false
	}
	a := action.Action{Kind: "tool", Command: req.Tool + " " + string(req.Input), CWD: cwd, Reason: req.Reason, Decisions: []string{"accept", "decline"}}
	switch req.Tool {
	case "AskUserQuestion":
		a = action.Action{Kind: "input", Decisions: []string{"skip"}}
		var questions []struct {
			Header, Question string
			Options          []action.ActionOption
			MultiSelect      bool
			IsSecret         bool
		}
		if json.Unmarshal(input["questions"], &questions) != nil {
			return action.Request{}, false
		}
		seen := map[string]bool{}
		for i, q := range questions {
			if q.IsSecret || seen[q.Question] {
				return action.Request{}, false
			}
			seen[q.Question] = true
			a.Questions = append(a.Questions, action.ActionQuestion{ID: strconv.Itoa(i), Header: q.Header, Question: q.Question, Options: q.Options, MultiSelect: q.MultiSelect, IsOther: true})
		}
	case "Bash", "PowerShell":
		var cmd string
		if json.Unmarshal(input["command"], &cmd) != nil || strings.TrimSpace(cmd) == "" {
			return action.Request{}, false
		}
		a.Kind, a.Command = "command", cmd
	case "Write", "Edit", "MultiEdit", "NotebookEdit":
		a.Kind = "files"
	}
	return action.Request{Action: a, Encode: func(reply action.ActionReply) any {
		if reply.Decision == "decline" || reply.Decision == "skip" {
			return Denied()
		}
		if a.Kind == "input" {
			answers := map[string]string{}
			for _, q := range a.Questions {
				values := reply.Choices[q.ID]
				if value := reply.Answers[q.ID]; value != "" {
					values = append(values, value)
				}
				answers[q.Question] = strings.Join(values, ", ")
			}
			input["answers"], _ = json.Marshal(answers)
		}
		return map[string]any{"behavior": "allow", "updatedInput": input}
	}}, a.Valid()
}
