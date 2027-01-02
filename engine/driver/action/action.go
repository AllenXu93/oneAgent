// Package action defines the public part of a native interaction. Only the
// owning driver holds the original payload and the function that encodes a reply.
package action

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Action is a CLI request that requires an answer on its owning turn.
type Action struct {
	// For a whole-file write Command holds the proposed text, not encoded JSON.
	Write     *FileWrite       `json:"write,omitempty"`
	ID        string           `json:"id"`
	Kind      string           `json:"kind"`
	Reason    string           `json:"reason,omitempty"`
	Command   string           `json:"command,omitempty"`
	CWD       string           `json:"cwd,omitempty"`
	Decisions []string         `json:"decisions,omitempty"`
	Questions []ActionQuestion `json:"questions,omitempty"`
}

type FileWrite struct {
	Path      string `json:"path"`
	Overwrite bool   `json:"overwrite"`
}

type ActionQuestion struct {
	ID          string         `json:"id"`
	Header      string         `json:"header,omitempty"`
	Question    string         `json:"question"`
	MultiSelect bool           `json:"multiSelect,omitempty"`
	Prefill     string         `json:"prefill,omitempty"`
	Placeholder string         `json:"placeholder,omitempty"`
	Options     []ActionOption `json:"options,omitempty"`
	IsOther     bool           `json:"isOther,omitempty"`
}

type ActionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type ActionReply struct {
	Choices  map[string][]string `json:"choices,omitempty"`
	Decision string              `json:"decision,omitempty"`
	Answers  map[string]string   `json:"answers,omitempty"`
}

type Request struct {
	Action
	Encode  func(ActionReply) any
	Timeout time.Duration
}

func (a Action) Validate(answer ActionReply) error {
	if answer.Decision != "" {
		if len(answer.Answers)+len(answer.Choices) != 0 || !slices.Contains(a.Decisions, answer.Decision) {
			return errors.New("this approval decision is unavailable")
		}
		return nil
	}
	if a.Kind != "input" || len(a.Questions) == 0 || len(answer.Answers) != len(a.Questions) {
		return errors.New("answer each question")
	}
	for key, choices := range answer.Choices {
		if !slices.ContainsFunc(a.Questions, func(q ActionQuestion) bool { return q.ID == key && q.MultiSelect }) || len(choices) == 0 {
			return errors.New("invalid multiple choice answer")
		}
	}
	for _, q := range a.Questions {
		v, ok := answer.Answers[q.ID]
		if !ok {
			return errors.New("missing answer")
		}
		if q.MultiSelect && !q.IsOther && len(answer.Choices[q.ID]) == 0 {
			return errors.New("select an available answer")
		}
		if choices := answer.Choices[q.ID]; len(choices) > 0 {
			for i, label := range choices {
				if slices.Contains(choices[:i], label) || !slices.ContainsFunc(q.Options, func(opt ActionOption) bool { return opt.Label == label }) {
					return errors.New("invalid selection")
				}
			}
			if v != "" && !q.IsOther {
				return errors.New("unexpected text with selection")
			}
			if v != "" {
				v = ", " + v
			}
			v = strings.Join(choices, ", ") + v
		}
		if strings.TrimSpace(v) == "" || len(v) > 4096 || !utf8.ValidString(v) {
			return errors.New("answer each question with no more than 4096 bytes of text")
		}
		if !q.MultiSelect && len(q.Options) > 0 && !q.IsOther && !slices.ContainsFunc(q.Options, func(o ActionOption) bool { return o.Label == v }) {
			return errors.New("select an available answer")
		}
	}
	return nil
}

// Valid rejects malformed dialogs before publishing an unanswerable form.
func (a Action) Valid() bool {
	if a.Kind != "input" {
		return len(a.Decisions) > 0
	}
	if len(a.Questions) < 1 || len(a.Questions) > 4 {
		return false
	}
	ids := map[string]bool{}
	for _, q := range a.Questions {
		if q.ID == "" || len(q.ID) > 256 || ids[q.ID] || strings.TrimSpace(q.Question) == "" || len(q.Prefill) > 4096 {
			return false
		}
		ids[q.ID] = true
		labels := map[string]bool{}
		for _, opt := range q.Options {
			if strings.TrimSpace(opt.Label) == "" || len(opt.Label) > 4096 || labels[opt.Label] {
				return false
			}
			labels[opt.Label] = true
		}
	}
	return true
}
