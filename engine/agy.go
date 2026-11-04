//go:build darwin || linux

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type agyEngine struct{}

func agyArgs(req Request) []string {
	prompt := req.Prompt
	// agy takes the prompt as an argument. A leading space keeps a prompt that
	// starts with a dash from being read as an option.
	if strings.HasPrefix(prompt, "-") {
		prompt = " " + prompt
	}
	args := []string{"--print", prompt, "--output-format", "stream-json", "--mode", "accept-edits", "--dangerously-skip-permissions"}
	if req.Resume != "" {
		args = append(args, "--conversation", req.Resume)
	}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.Effort != "" {
		args = append(args, "--effort", req.Effort)
	}
	return args
}

func (agyEngine) Start(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	p, err := launch(req, sink, agyArgs(req), nil)
	if err != nil {
		return nil, err
	}
	parser := agyParser{started: map[int]bool{}}
	p.follow(ctx, func(line []byte) {
		events, native := parser.feed(line)
		if native != "" {
			sink.NativeID(native)
		}
		for _, event := range events {
			sink.Event(event)
		}
	})
	done := make(chan Result, 1)
	go func() {
		<-p.done
		done <- Result{Err: parser.outcome(p.err)}
	}()
	return &Turn{Done: done}, nil
}

// agyParser reads `agy --print --output-format stream-json` lines. Text arrives in
// small deltas, which are joined so the transcript holds whole messages.
type agyParser struct {
	started   map[int]bool
	text      strings.Builder
	sawText   bool
	sawResult bool
	failure   string
}

func (a *agyParser) outcome(procErr error) error {
	if a.failure != "" {
		return errors.New(a.failure)
	}
	if procErr != nil {
		return procErr
	}
	if !a.sawResult {
		return errors.New("agy 没有输出 result 事件")
	}
	return nil
}

func (a *agyParser) flush(events []Event) []Event {
	if a.text.Len() == 0 {
		return events
	}
	events = append(events, Event{Type: "text", Text: a.text.String()})
	a.text.Reset()
	a.sawText = true
	return events
}

func (a *agyParser) feed(line []byte) (events []Event, native string) {
	var msg struct {
		Event          string `json:"event"`
		ConversationID string `json:"conversation_id"`
		Init           struct {
			ConversationID string `json:"conversation_id"`
		} `json:"init"`
		Result struct {
			ConversationID string `json:"conversation_id"`
			Response       string `json:"response"`
			Status         string `json:"status"`
			Error          string `json:"error"`
		} `json:"result"`
		Step struct {
			ConversationID string `json:"conversation_id"`
			Index          int    `json:"step_index"`
			State          string `json:"state"`
			Type           string `json:"step_type"`
			TextDelta      string `json:"text_delta"`
			ToolName       string `json:"tool_name"`
			ToolInfo       struct {
				Name       string          `json:"name"`
				Parameters json.RawMessage `json:"parameters"`
			} `json:"tool_info"`
		} `json:"step_update"`
	}
	if json.Unmarshal(line, &msg) != nil {
		return nil, ""
	}
	for _, id := range []string{msg.ConversationID, msg.Init.ConversationID, msg.Step.ConversationID, msg.Result.ConversationID} {
		if id != "" {
			native = id
			break
		}
	}
	switch msg.Event {
	case "step_update":
		step := msg.Step
		if step.Type == "agent_response" {
			a.text.WriteString(step.TextDelta)
			return events, native
		}
		events = a.flush(events)
		if step.Type != "tool" {
			return append(events, Event{Type: "status", Text: "agy " + step.Type + " " + step.State}), native
		}
		name := step.ToolName
		if name == "" {
			name = step.ToolInfo.Name
		}
		callID := fmt.Sprintf("step-%d", step.Index)
		if !a.started[step.Index] {
			a.started[step.Index] = true
			events = append(events, Event{Type: "tool_use", Tool: name, CallID: callID, Input: step.ToolInfo.Parameters})
		}
		if step.State == "DONE" {
			events = append(events, Event{Type: "tool_result", Tool: name, CallID: callID})
		}
	case "result":
		a.sawResult = true
		events = a.flush(events)
		if !a.sawText && msg.Result.Response != "" {
			events = append(events, Event{Type: "text", Text: msg.Result.Response})
		}
		a.failure = ""
		if msg.Result.Status != "SUCCESS" {
			a.failure = msg.Result.Error
			if a.failure == "" {
				a.failure = "agy turn " + msg.Result.Status
			}
			events = append(events, Event{Type: "error", Text: a.failure})
		}
	}
	return events, native
}
