package engine

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/engine/driver/acp"
	"github.com/AllenXu93/oneAgent/engine/driver/action"
)

type Action = action.Action
type FileWrite = action.FileWrite
type ActionQuestion = action.ActionQuestion
type ActionOption = action.ActionOption
type ActionReply = action.ActionReply

var ErrActionGone = errors.New("this request is no longer waiting for an answer")

func actionEvent(a Action, kind string) Event {
	raw, _ := json.Marshal(a)
	return Event{Type: TypeNotice, Kind: kind, CallID: a.ID, Input: raw}
}

const (
	ActionRequested = "agent_action"
	ActionResolved  = "agent_action_resolved"
)

func ValidateActionAnswer(actionID, turnID string, answer ActionReply) error {
	if turnID == "" || len(turnID) > 128 || len(actionID) != 32 {
		return errors.New("a turn ID and valid action ID are required")
	}
	if _, err := hex.DecodeString(actionID); err != nil {
		return errors.New("invalid action ID")
	}
	if (answer.Decision == "") == (len(answer.Answers) == 0) || len(answer.Decision) > 64 || len(answer.Answers) > 4 || len(answer.Choices) > 4 {
		return errors.New("an approval decision or one to four answers are required")
	}
	for key, labels := range answer.Choices {
		value, ok := answer.Answers[key]
		if !ok || len(labels) == 0 {
			return errors.New("missing answer")
		}
		size := len(value)
		for _, label := range labels {
			size += len(label) + 2
			if label == "" || size > 4098 {
				return errors.New("invalid selection")
			}
		}
	}
	for key, value := range answer.Answers {
		if key == "" || len(key) > 256 || len(value) > 4096 {
			return errors.New("an answer is too long")
		}
	}
	return nil
}

// PendingAction retains the turn identity needed to reply to its engine.
type PendingAction struct {
	Action
	TurnID string
}

// PendingActions reduces the current turn's formal control events. A request
// copied into an imported transcript cannot be answered.
func PendingActions(events []Event) []PendingAction {
	turnID := ""
	for i := len(events) - 1; i >= 0; i-- {
		if e := events[i]; !e.Imported && e.TurnID != "" {
			turnID = e.TurnID
			break
		}
	}
	if turnID == "" {
		return nil
	}
	var pending []PendingAction
	for _, e := range events {
		if e.Imported || e.TurnID != turnID || e.Type != TypeNotice || e.CallID == "" {
			continue
		}
		switch e.Kind {
		case ActionResolved:
			pending = slices.DeleteFunc(pending, func(p PendingAction) bool { return p.ID == e.CallID })
		case ActionRequested:
			var a Action
			if json.Unmarshal(e.Input, &a) != nil || a.ID != e.CallID ||
				slices.ContainsFunc(pending, func(p PendingAction) bool { return p.ID == a.ID }) {
				continue
			}
			// Older ACP workers joined the location and raw input in Command.
			if a.Kind == "files" && a.Write == nil && strings.HasPrefix(a.Reason, "File ") {
				if path, raw, ok := strings.Cut(a.Command, "\n"); ok {
					acp.ProjectWrite(&a, []string{path}, json.RawMessage(raw))
				}
			}
			pending = append(pending, PendingAction{Action: a, TurnID: turnID})
		}
	}
	return pending
}
