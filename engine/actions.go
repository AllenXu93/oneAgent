package engine

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"
)

// Action is a CLI request that requires an answer on its owning turn.
type Action struct {
	ID        string           `json:"id"`
	Kind      string           `json:"kind"`
	Reason    string           `json:"reason,omitempty"`
	Command   string           `json:"command,omitempty"`
	CWD       string           `json:"cwd,omitempty"`
	Decisions []string         `json:"decisions,omitempty"`
	Questions []ActionQuestion `json:"questions,omitempty"`
}

type ActionQuestion struct {
	ID       string         `json:"id"`
	Header   string         `json:"header,omitempty"`
	Question string         `json:"question"`
	Options  []ActionOption `json:"options,omitempty"`
	IsOther  bool           `json:"isOther,omitempty"`
}

type ActionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type ActionReply struct {
	Decision string            `json:"decision,omitempty"`
	Answers  map[string]string `json:"answers,omitempty"`
}

var ErrActionGone = errors.New("this request is no longer waiting for an answer")

func (a Action) wireReply(answer ActionReply) (any, error) {
	if a.Kind != "input" {
		if !slices.Contains(a.Decisions, answer.Decision) || len(answer.Answers) != 0 {
			return nil, errors.New("this approval decision is unavailable")
		}
		return map[string]string{"decision": answer.Decision}, nil
	}
	if answer.Decision != "" || len(answer.Answers) != len(a.Questions) {
		return nil, errors.New("answer each question")
	}
	answers := make(map[string]any, len(a.Questions))
	for _, question := range a.Questions {
		value := strings.TrimSpace(answer.Answers[question.ID])
		if value == "" || len(value) > 4096 || !utf8.ValidString(value) {
			return nil, errors.New("answer each question with no more than 4096 bytes of text")
		}
		if len(question.Options) > 0 && !question.IsOther &&
			!slices.ContainsFunc(question.Options, func(option ActionOption) bool { return option.Label == value }) {
			return nil, errors.New("select an available answer")
		}
		answers[question.ID] = map[string][]string{"answers": {value}}
	}
	return map[string]any{"answers": answers}, nil
}

func (a Action) event(kind string) Event {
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
	if (answer.Decision == "") == (len(answer.Answers) == 0) || len(answer.Decision) > 64 || len(answer.Answers) > 3 {
		return errors.New("an approval decision or one to three answers are required")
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
			pending = append(pending, PendingAction{Action: a, TurnID: turnID})
		}
	}
	return pending
}
