package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func init() { Register(claudeDriver{}) }

type claudeDriver struct{}

func (claudeDriver) ID() string          { return "claude" }
func (claudeDriver) DisplayName() string { return "Claude Code" }
func (claudeDriver) Command() string     { return "claude" }

func (claudeDriver) Capabilities() Capabilities {
	return Capabilities{
		Steer:        SteerNative,
		Fork:         true,
		SystemPrompt: true,
		NoTools:      true,
		Images:       true,
		Efforts:      []string{"low", "medium", "high", "xhigh", "max"},
		ModelSwitch:  true,
		Compact:      true,
	}
}

// Models reads the user's own choices first: a local gateway's list, with the default
// from settings.json. Without a gateway it is the aliases the CLI always accepts.
func (claudeDriver) Models(ctx context.Context, _ string, env []string) Catalog {
	settings := claudeSettings(env)
	setting := func(key string) string {
		if value := envValue(env, key); value != "" {
			return value
		}
		return settings.Env[key]
	}
	catalog := Catalog{Default: firstNonEmpty(setting("ANTHROPIC_MODEL"), settings.Model), Source: "builtin"}
	if base := setting("ANTHROPIC_BASE_URL"); isLoopbackURL(base) {
		if models := gatewayModels(ctx, base, setting("ANTHROPIC_AUTH_TOKEN"), setting("ANTHROPIC_API_KEY")); len(models) > 0 {
			catalog.Models, catalog.Source = models, "config"
			return catalog
		}
	}
	for _, name := range []string{"opus", "sonnet", "haiku", "fable"} {
		catalog.Models = append(catalog.Models, Model{ID: name, Name: strings.ToUpper(name[:1]) + name[1:], Images: true})
	}
	return catalog
}

type claudeSettingsFile struct {
	Model string            `json:"model"`
	Env   map[string]string `json:"env"`
}

// claudeSettings reads settings.json from the config directory the CLI would use. A
// missing or broken file is no settings.
func claudeSettings(env []string) claudeSettingsFile {
	dir := envValue(env, "CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".claude")
	}
	var settings claudeSettingsFile
	if data, err := os.ReadFile(filepath.Join(dir, "settings.json")); err == nil {
		_ = json.Unmarshal(data, &settings)
	}
	return settings
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// gatewayModels lists a local gateway's models. Only a loopback address is asked, so
// the credentials never leave this machine.
func gatewayModels(ctx context.Context, base, token, key string) []Model {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(base, "/")+"/v1/models", nil)
	if err != nil {
		return nil
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("x-api-key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var list struct {
		Data []struct {
			ID   string `json:"id"`
			Name string `json:"display_name"`
		} `json:"data"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&list) != nil {
		return nil
	}
	var models []Model
	for _, m := range list.Data {
		if m.ID != "" {
			models = append(models, Model{ID: m.ID, Name: m.Name})
		}
	}
	return models
}

func (claudeDriver) Sessions() SessionFiles { return claudeSessions{} }

// AttachArgs gives a live background job to the terminal with `claude attach`, so the
// job keeps running under Claude Code. A session this tool ran with -p is not one of
// those jobs, so it opens in the interactive program with --resume.
func (claudeDriver) AttachArgs(ctx context.Context, bin, id string) ([]string, error) {
	if job, ok := claudeJobID(ctx, bin, id); ok {
		return []string{"attach", job}, nil
	}
	return []string{"--resume", id}, nil
}

// claudeJobID returns the name Claude Code gives a running background job for the
// session, which is what attach takes. An older CLI that does not answer leaves the
// session to --resume.
func claudeJobID(ctx context.Context, bin, id string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "agents", "--json")
	cmd.Env = AgentEnv()
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	var jobs []struct {
		ID        string `json:"id"`
		SessionID string `json:"sessionId"`
		Kind      string `json:"kind"`
	}
	if json.Unmarshal(out, &jobs) != nil {
		return "", false
	}
	for _, job := range jobs {
		if job.SessionID == id && job.Kind == "background" {
			if job.ID != "" {
				return job.ID, true
			}
			return job.SessionID, true
		}
	}
	return "", false
}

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
	req, err := checkRequest(d, d.Capabilities(), req)
	if err != nil {
		return nil, err
	}
	if req.NoTools && len(req.Images) > 0 {
		return nil, fmt.Errorf("%w: claude reads images with the Read tool and cannot use them in tools-off mode", ErrUnsupported)
	}
	return claudeStream(ctx, req, sink, claudePrompt(req), &claudeParser{resume: req.Resume})
}

// Compact resumes the session with the prompt /compact. Claude Code 2.1.318 prints a
// compact_boundary with the token counts, then a successful result.
func (d claudeDriver) Compact(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	req, err := checkCompact(d, req)
	if err != nil {
		return nil, err
	}
	req.Prompt = "/compact"
	return oneShot(ctx, req, sink, claudeArgs(req), req.Prompt, &claudeParser{resume: req.Resume, compact: true})
}

// claudeParser reads `claude -p --output-format stream-json` lines.
type claudeParser struct {
	compact   bool // the turn is /compact, which must show a compact_boundary
	boundary  bool
	resume    string
	sawResult bool
	failure   string
	rejected  bool
	output    string
	model     string
	// replayed counts the user messages Claude echoed back, which is how a message sent
	// on stdin is known to have been taken. results counts the result events.
	replayed int
	results  int
	queued   int // the turns Claude says are still queued behind this result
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
		result.Err = errors.New("claude did not emit a result event")
	case c.compact && !c.boundary:
		result.Err = errors.New("claude did not finish compaction")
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
		IsReplay  bool     `json:"isReplay"`
		Errors    []string `json:"errors"`
		// TerminalReason says why the turn ended, without relying on the CLI's prose.
		TerminalReason string  `json:"terminal_reason"`
		Parent         *string `json:"parent_tool_use_id"`
		Queued         int     `json:"queued_turn_count"`
		Compact        struct {
			Before int `json:"pre_tokens"`
			After  int `json:"post_tokens"`
		} `json:"compact_metadata"`
		Message struct {
			Model string `json:"model"`
			// A string for a message typed by a person, a list of blocks otherwise.
			Content json.RawMessage `json:"content"`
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
		if msg.Subtype == "compact_boundary" {
			c.boundary = true
			events = append(events, Event{Type: TypeNotice, Text: fmt.Sprintf("compacted: %d → %d tokens", msg.Compact.Before, msg.Compact.After)})
		}
	case "assistant", "user":
		if msg.Message.Model != "" {
			c.model = msg.Message.Model
		}
		if msg.IsReplay {
			// The host wrote this one itself and has it in the transcript already.
			c.replayed++
			break
		}
		var blocks []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			Thinking  string          `json:"thinking"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
			IsError   bool            `json:"is_error"`
		}
		_ = json.Unmarshal(msg.Message.Content, &blocks)
		for _, block := range blocks {
			switch block.Type {
			case "text":
				if msg.Type == "assistant" && block.Text != "" {
					events = append(events, Event{Type: TypeAssistant, Text: block.Text})
				}
			case "thinking":
				if block.Thinking != "" {
					events = append(events, Event{Type: TypeThinking, Text: block.Thinking})
				}
			case "tool_use":
				events = append(events, Event{Type: TypeToolUse, Tool: block.Name, CallID: block.ID, Input: block.Input})
			case "tool_result":
				events = append(events, Event{Type: TypeToolResult, CallID: block.ToolUseID, Output: claudeResultText(block.Content), IsError: block.IsError})
			}
		}
	case "result":
		if msg.Parent != nil && *msg.Parent != "" {
			break // a subagent's result, not this turn's
		}
		c.sawResult = true
		c.results++
		c.queued = msg.Queued
		c.failure, c.output, c.rejected = "", msg.Result, false
		if msg.TerminalReason == "prompt_too_long" {
			// Compaction failed and the turn ended on a message that may not set is_error.
			c.output = ""
			c.failure = "claude ended the turn with terminal_reason=prompt_too_long: the session's context window is exhausted and compaction could not recover it"
			if detail := strings.TrimSpace(msg.Result); detail != "" {
				c.failure += " (" + detail + ")"
			}
			events = append(events, Event{Type: TypeError, Text: c.failure})
		} else if msg.IsError {
			c.output = ""
			c.failure = msg.Result
			if c.failure == "" {
				c.failure = "claude turn failed: " + msg.Subtype
			}
			c.rejected = c.rejects(strings.Join(msg.Errors, "\n"))
			events = append(events, Event{Type: TypeError, Text: c.failure})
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
