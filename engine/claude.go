//go:build darwin || linux

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

type claudeEngine struct{}

func claudeArgs(req Request) []string {
	args := []string{
		"-p",
		"--output-format", "stream-json",
		"--verbose",
		"--permission-mode", "bypassPermissions",
		// Nobody can answer this tool in a headless turn, so it would hang.
		"--disallowedTools", "AskUserQuestion",
	}
	if req.Resume != "" {
		args = append(args, "--resume", req.Resume)
	}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.Effort != "" {
		args = append(args, "--effort", req.Effort)
	}
	return args
}

func (claudeEngine) Start(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	// The prompt goes through stdin: it may be long, or start with a dash. A file
	// rather than a pipe, so the CLI does not depend on this worker.
	var stdin *os.File
	if req.Adopt == nil {
		path := filepath.Join(req.Dir, "prompt")
		if err := os.WriteFile(path, []byte(req.Prompt), 0600); err != nil {
			return nil, err
		}
		var err error
		if stdin, err = os.Open(path); err != nil {
			return nil, err
		}
		defer stdin.Close()
	}
	p, err := launch(req, sink, claudeArgs(req), stdin)
	if err != nil {
		return nil, err
	}
	var parser claudeParser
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

// claudeParser reads `claude -p --output-format stream-json` lines.
type claudeParser struct {
	sawResult bool
	failure   string
}

// outcome prefers the CLI's reported failure, since it also exits nonzero on one
// and "exit status 1" says less.
func (c *claudeParser) outcome(procErr error) error {
	if c.failure != "" {
		return errors.New(c.failure)
	}
	if procErr != nil {
		return procErr
	}
	if !c.sawResult {
		return errors.New("claude 没有输出 result 事件")
	}
	return nil
}

func (c *claudeParser) feed(line []byte) (events []Event, native string) {
	var msg struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		SessionID string `json:"session_id"`
		Result    string `json:"result"`
		IsError   bool   `json:"is_error"`
		Message   struct {
			Content []struct {
				Type      string          `json:"type"`
				Text      string          `json:"text"`
				Thinking  string          `json:"thinking"`
				ID        string          `json:"id"`
				Name      string          `json:"name"`
				Input     json.RawMessage `json:"input"`
				ToolUseID string          `json:"tool_use_id"`
				Content   json.RawMessage `json:"content"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &msg) != nil {
		return nil, ""
	}
	native = msg.SessionID
	switch msg.Type {
	case "assistant", "user":
		for _, block := range msg.Message.Content {
			switch block.Type {
			case "text":
				if msg.Type == "assistant" && block.Text != "" {
					events = append(events, Event{Type: "text", Text: block.Text})
				}
			case "thinking":
				if block.Thinking != "" {
					events = append(events, Event{Type: "thinking", Text: block.Thinking})
				}
			case "tool_use":
				events = append(events, Event{Type: "tool_use", Tool: block.Name, CallID: block.ID, Input: block.Input})
			case "tool_result":
				events = append(events, Event{Type: "tool_result", CallID: block.ToolUseID, Output: claudeResultText(block.Content)})
			}
		}
	case "result":
		c.sawResult = true
		c.failure = ""
		if msg.IsError {
			c.failure = msg.Result
			if c.failure == "" {
				c.failure = "claude turn failed: " + msg.Subtype
			}
			events = append(events, Event{Type: "error", Text: c.failure})
		}
	}
	return events, native
}

// A tool_result's content is either a string or a list of text blocks.
func claudeResultText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		for _, block := range blocks {
			text += block.Text
		}
		return text
	}
	return string(raw)
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
