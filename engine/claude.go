package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

func init() { Register(claudeDriver{}) }

type claudeDriver struct{}

func (claudeDriver) ID() string          { return "claude" }
func (claudeDriver) DisplayName() string { return "Claude Code" }
func (claudeDriver) Command() string     { return "claude" }

func (claudeDriver) Capabilities() Capabilities {
	return Capabilities{
		Steer:        SteerQueued, // becomes native with stream-json input
		Fork:         true,
		SystemPrompt: true,
		NoTools:      true,
		Images:       true,
		Efforts:      slices.Clone(Efforts),
		ModelSwitch:  true,
	}
}

func (claudeDriver) Models(context.Context, string, []string) Catalog {
	return Catalog{Source: "unavailable"}
}

func (claudeDriver) Sessions() SessionFiles { return claudeSessions{} }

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
	if req.Fork {
		args = append(args, "--fork-session")
	}
	if req.SystemPrompt != "" {
		args = append(args, "--system-prompt", req.SystemPrompt)
	}
	if req.NoTools {
		args = append(args, "--tools", "", "--strict-mcp-config")
	}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.Effort != "" {
		args = append(args, "--effort", req.Effort)
	}
	return args
}

// Claude Code takes local images through its Read tool, so the prompt names them.
func claudePrompt(req Request) string {
	if len(req.Images) == 0 {
		return req.Prompt
	}
	return req.Prompt + "\n\nLocal image files, to read with the Read tool:\n- " + strings.Join(req.Images, "\n- ")
}

func (d claudeDriver) Start(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	if err := checkRequest(d.ID(), d.Capabilities(), req); err != nil {
		return nil, err
	}
	if req.NoTools && len(req.Images) > 0 {
		return nil, fmt.Errorf("%w: claude 读图片要用 Read 工具，不能和无工具模式一起用", ErrUnsupported)
	}
	return oneShot(ctx, req, sink, claudeArgs(req), claudePrompt(req), &claudeParser{resume: req.Resume})
}

// claudeParser reads `claude -p --output-format stream-json` lines.
type claudeParser struct {
	resume    string
	sawResult bool
	failure   string
	rejected  bool
	output    string
	model     string
}

// Finish prefers the CLI's reported failure, since it also exits nonzero on one
// and "exit status 1" says less.
func (c *claudeParser) Finish(procErr error) Result {
	result := Result{Output: c.output, Model: c.model}
	switch {
	case c.failure != "":
		result.Err = errors.New(c.failure)
	case procErr != nil:
		result.Err = procErr
		c.rejected = c.rejected || c.rejects(procErr.Error())
	case !c.sawResult:
		result.Err = errors.New("claude 没有输出 result 事件")
	}
	if c.rejected {
		result.Err = sessionInvalid{result.Err}
	}
	return result
}

// rejects reports whether text is the CLI refusing the ID this turn resumes. Checked
// against claude 2.1.318, which reports it in the result's errors and on stderr.
func (c *claudeParser) rejects(text string) bool {
	return c.resume != "" && strings.Contains(text, "No conversation found with session ID: "+c.resume)
}

func (c *claudeParser) Feed(line []byte) (events []Event, native string) {
	var msg struct {
		Type      string   `json:"type"`
		Subtype   string   `json:"subtype"`
		SessionID string   `json:"session_id"`
		Model     string   `json:"model"`
		Result    string   `json:"result"`
		IsError   bool     `json:"is_error"`
		Errors    []string `json:"errors"`
		Message   struct {
			Model   string `json:"model"`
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
	case "system":
		if msg.Model != "" {
			c.model = msg.Model
		}
	case "assistant", "user":
		if msg.Message.Model != "" {
			c.model = msg.Message.Model
		}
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
		c.failure, c.output, c.rejected = "", msg.Result, false
		if msg.IsError {
			c.output = ""
			c.failure = msg.Result
			if c.failure == "" {
				c.failure = "claude turn failed: " + msg.Subtype
			}
			c.rejected = c.rejects(strings.Join(msg.Errors, "\n"))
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
