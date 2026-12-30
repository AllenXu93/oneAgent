package pi

import (
	"encoding/json"
	"time"

	"github.com/AllenXu93/oneAgent/engine/driver/action"
)

func Interaction(raw json.RawMessage) (action.Request, bool) {
	var msg struct {
		ID, Method, Title, Message, Placeholder, Prefill string
		Options                                          []string
		Timeout                                          int64
		IsSecret                                         bool
	}
	if len(raw) > 64<<10 || json.Unmarshal(raw, &msg) != nil || msg.IsSecret || msg.Timeout < 0 || msg.Timeout > 86400000 {
		return action.Request{}, false
	}
	a := action.Action{Kind: "input", Decisions: []string{"skip"}}
	q := action.ActionQuestion{ID: "value", Question: msg.Title}
	switch msg.Method {
	case "confirm":
		a = action.Action{Kind: "confirm", Reason: msg.Title, Command: msg.Message, Decisions: []string{"accept", "decline"}}
		if msg.Title == "" && msg.Message == "" {
			return action.Request{}, false
		}
	case "select":
		if len(msg.Options) == 0 {
			return action.Request{}, false
		}
		for _, label := range msg.Options {
			q.Options = append(q.Options, action.ActionOption{Label: label})
		}
	case "input", "editor":
		q.Placeholder, q.Prefill = msg.Placeholder, msg.Prefill
	default:
		return action.Request{}, false
	}
	if a.Kind == "input" {
		a.Questions = []action.ActionQuestion{q}
	}
	return action.Request{Action: a, Timeout: time.Duration(msg.Timeout) * time.Millisecond, Encode: func(reply action.ActionReply) any {
		out := map[string]any{"type": "extension_ui_response", "id": msg.ID}
		switch {
		case reply.Decision == "skip":
			out["cancelled"] = true
		case msg.Method == "confirm":
			out["confirmed"] = reply.Decision == "accept"
		default:
			out["value"] = reply.Answers[q.ID]
		}
		return out
	}}, a.Valid()
}
