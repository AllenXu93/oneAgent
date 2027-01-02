// Package acp handles permission requests shared by ACP agents.
package acp

import (
	"encoding/json"
	"strings"

	"github.com/AllenXu93/oneAgent/engine/driver/action"
)

func Permission(raw json.RawMessage, session string) (action.Request, bool) {
	var req struct {
		SessionID string
		ToolCall  struct {
			Title, Kind string
			RawInput    json.RawMessage
			Locations   []struct{ Path string }
		}
		Options []struct{ OptionID, Kind string }
	}
	if session == "" || len(raw) > 64<<10 || json.Unmarshal(raw, &req) != nil || req.SessionID != session {
		return action.Request{}, false
	}
	tool := req.ToolCall
	a := action.Action{Kind: "tool", Reason: tool.Title}
	switch tool.Kind {
	case "execute":
		a.Kind = "command"
	case "edit", "delete", "move":
		a.Kind = "files"
	case "fetch":
		a.Kind = "network"
	}
	var details []string
	for _, loc := range tool.Locations {
		if loc.Path != "" {
			details = append(details, loc.Path)
		}
	}
	if tool.Kind == "edit" {
		ProjectWrite(&a, details, tool.RawInput)
	}
	if a.Write == nil {
		if len(tool.RawInput) > 0 && string(tool.RawInput) != "null" {
			details = append(details, string(tool.RawInput))
		}
		a.Command = strings.Join(details, "\n")
	}
	if a.Command == "" && a.Reason == "" {
		return action.Request{}, false
	}
	ids := map[string]string{}
	seen := map[string]bool{}
	for _, opt := range req.Options {
		if opt.OptionID == "" || seen[opt.OptionID] {
			return action.Request{}, false
		}
		seen[opt.OptionID] = true
		switch opt.Kind {
		case "allow_once":
			ids["accept"] = opt.OptionID
		case "reject_once":
			ids["decline"] = opt.OptionID
		}
	}
	if ids["accept"] != "" {
		a.Decisions = append(a.Decisions, "accept")
	}
	a.Decisions = append(a.Decisions, "decline")
	return action.Request{Action: a, Encode: func(reply action.ActionReply) any {
		outcome := map[string]string{"outcome": "cancelled"}
		if id := ids[reply.Decision]; id != "" {
			outcome = map[string]string{"outcome": "selected", "optionId": id}
		}
		return map[string]any{"outcome": outcome}
	}}, true
}

// ProjectWrite recognizes agy's whole-file edit. Preserve the complete
// original details for other tools, extra arguments or ambiguous targets.
func ProjectWrite(a *action.Action, locations []string, raw json.RawMessage) {
	var input struct {
		Path      string
		Content   *string
		Overwrite *bool
	}
	var fields map[string]json.RawMessage
	if len(raw) > 64<<10 || json.Unmarshal(raw, &input) != nil || input.Path == "" ||
		input.Content == nil || input.Overwrite == nil || json.Unmarshal(raw, &fields) != nil || len(fields) != 3 {
		return
	}
	for _, path := range locations {
		if path != input.Path {
			return
		}
	}
	// Keep a recognizable path for clients predating the write field.
	if title, ok := strings.CutPrefix(a.Reason, "File "); a.Reason == "" ||
		ok && (title == input.Path || strings.HasSuffix(input.Path, "/"+title)) {
		a.Reason = input.Path
	}
	a.Write = &action.FileWrite{Path: input.Path, Overwrite: *input.Overwrite}
	a.Command = *input.Content
}
