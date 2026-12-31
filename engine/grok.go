package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/engine/driver/message"
)

func init() { Register(grokDriver{}) }

// grokDirectModel is the model id grok.com itself lists. A configured default such
// as magpie/grok/grok-4.7 is a local gateway alias, not this account's own model.
const grokDirectModel = "grok-4.7"

type grokDriver struct{}

func (grokDriver) MessageCodec() message.Codec { return message.Mentions("grok", "session") }

func (grokDriver) ID() string          { return "grok" }
func (grokDriver) DisplayName() string { return "Grok CLI" }
func (grokDriver) Command() string     { return "grok" }

func (grokDriver) Capabilities() Capabilities {
	return Capabilities{
		PromptSuggestions: true,

		Steer:        SteerNative,
		Fork:         true,
		SystemPrompt: true,
		Images:       true,
		Efforts:      []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"},
		ModelSwitch:  true,
		Priority:     5,
	}
}

// Models reads `grok models`. A star marks the default; the other rows are dashes.
func (grokDriver) Models(ctx context.Context, bin string, env []string) Catalog {
	data, err := runCatalog(ctx, bin, env, "models")
	if err != nil {
		return unavailable
	}
	return parseGrokModels(data)
}

func (grokDriver) Sessions() SessionFiles { return grokSessions{} }

// AttachArgs reopens the session in grok's own UI.
func (grokDriver) AttachArgs(_ context.Context, _, id string) ([]string, error) {
	return []string{"--resume", id}, nil
}

func (grokDriver) ToolKind(tool string) string {
	switch strings.ToLower(tool) {
	case "run_terminal_command", "bash", "shell":
		return ToolKindShell
	case "read_file", "read":
		return ToolKindRead
	case "write":
		return ToolKindWrite
	case "search_replace", "edit":
		return ToolKindEdit
	case "grep", "list_dir":
		return ToolKindSearch
	case "web_search", "web_fetch":
		return ToolKindWeb
	}
	return ToolKindOther
}

// grokArgs is the headless invocation. The prompt is added by Start: a file when
// the turn has a private directory, otherwise -p. The CLI's
// own sandbox stays on the workspace profile even when explicitly bypassing approvals.
func grokArgs(req Request) []string {
	args := []string{"--output-format", "streaming-json", "--sandbox", "workspace"}
	if req.bypassPermissions() {
		args = append(args, "--always-approve")
	}
	if req.CWD != "" {
		args = append(args, "--cwd", req.CWD)
	}
	if model := grokModel(req); model != "" {
		args = append(args, "--model", model)
	}
	if req.Effort != "" {
		effort := req.Effort
		if effort == "off" {
			effort = "none"
		}
		args = append(args, "--reasoning-effort", effort)
	}
	if req.SystemPrompt != "" {
		args = append(args, "--system-prompt-override", req.SystemPrompt)
	}
	if extra := joinInstructions(req.WorkspaceRules, req.RuntimeContext); extra != "" {
		args = append(args, "--rules="+extra)
	}
	if req.Resume != "" {
		args = append(args, "--resume", req.Resume)
	}
	if req.Fork {
		args = append(args, "--fork-session")
	}
	return args
}

func (d grokDriver) Start(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	req, err := checkRequest(d, d.Capabilities(), req)
	if err != nil {
		return nil, err
	}
	if req, err = resolveBin(d, req); err != nil {
		return nil, err
	}
	if req.Adopt != nil {
		// Before ACP, Grok turns had no stdin FIFO. Keep reading their original
		// stream when a worker takes over during an upgrade.
		_, err := os.Stat(filepath.Join(req.Dir, "stdin.fifo"))
		if errors.Is(err, os.ErrNotExist) {
			return startGrokHeadless(ctx, req, sink)
		}
		if err != nil {
			return nil, err
		}
	}
	turn, err := startGrokACP(ctx, req, sink)
	if req.Adopt == nil && errors.Is(err, errGrokACPUnavailable) {
		if req.Dir != "" {
			if removeErr := os.Remove(filepath.Join(req.Dir, "stdin.fifo")); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				return nil, removeErr
			}
		}
		req, err = acpFallback(req, d.ID(), err)
		if err != nil {
			return nil, err
		}
		return startGrokHeadless(ctx, req, sink)
	}
	return turn, err
}

func startGrokHeadless(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	args := grokArgs(req)
	if req.Adopt == nil {
		if req.Dir != "" {
			path := filepath.Join(req.Dir, "prompt")
			if err := os.WriteFile(path, []byte(req.Prompt), 0600); err != nil {
				return nil, err
			}
			args = append(args, "--prompt-file", path)
		} else {
			prompt := req.Prompt
			if strings.HasPrefix(prompt, "-") {
				prompt = " " + prompt
			}
			args = append(args, "-p", prompt)
		}
	}
	return oneShot(ctx, req, sink, args, "", &grokParser{fallbackModel: grokModel(req)})
}

// grokModel is the model a turn actually runs. An empty choice on a new session
// would otherwise follow the CLI config, which on this machine points at Magpie.
// A resumed session keeps the model it already has unless the caller names one.
func grokModel(req Request) string {
	if req.Model != "" {
		return req.Model
	}
	if req.Resume != "" {
		return ""
	}
	return grokDirectModel
}

// parseGrokModels reads the text table from `grok models` and keeps the models
// grok.com serves. Ids with a slash are configured aliases (magpie/grok/grok-4.7
// and the other gateway rows); their base URL is not grok.com.
func parseGrokModels(data []byte) Catalog {
	catalog := Catalog{Source: "cli"}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		mark, rest, ok := strings.Cut(line, " ")
		if !ok || (mark != "-" && mark != "*") {
			continue
		}
		id := strings.TrimSpace(rest)
		isDefault := false
		if before, found := strings.CutSuffix(id, "(default)"); found {
			id = strings.TrimSpace(before)
			isDefault = true
		}
		if id == "" || strings.Contains(id, "/") {
			continue
		}
		catalog.Models = append(catalog.Models, Model{ID: id, Name: id, Reasoning: ReasoningUnknown})
		if isDefault {
			catalog.Default = id
		}
	}
	if len(catalog.Models) == 0 {
		return Catalog{
			Source: "builtin", Default: grokDirectModel,
			Models: []Model{{ID: grokDirectModel, Name: grokDirectModel, Reasoning: ReasoningUnknown}},
		}
	}
	if catalog.Default == "" {
		catalog.Default = catalog.Models[0].ID
		for _, model := range catalog.Models {
			if model.ID == grokDirectModel {
				catalog.Default = model.ID
				break
			}
		}
	}
	return catalog
}

// grokParser reads `grok --output-format streaming-json`. Text arrives in chunks
// and is joined into one assistant message; end is the turn's terminal event.
type grokParser struct {
	text          strings.Builder
	lastText      string
	thought       strings.Builder
	sawEnd        bool
	failure       string
	output        string
	model         string
	tools         map[string]string // call id to tool name, for the result line
	fallbackModel string
	calls         []Event
	callTotals    grokUsage
}

func (p *grokParser) Finish(procErr error) Result {
	result := Result{Output: p.output, Model: p.model}
	switch {
	case p.failure != "":
		result.Err = grokFailure(p.failure)
	case procErr != nil:
		result.Err = procErr
		if grokRejected(procErr.Error()) {
			result.Err = fmt.Errorf("%w: %s", ErrSessionInvalid, procErr.Error())
		} else {
			result.Err = BusyError(result.Err)
		}
	case !p.sawEnd:
		result.Err = errors.New("grok did not emit an end event")
	}
	return result
}

func grokFailure(message string) error {
	if grokRejected(message) {
		return fmt.Errorf("%w: %s", ErrSessionInvalid, message)
	}
	return BusyError(errors.New(message))
}

// grokRejected is the CLI saying the resumed id does not exist. A failed turn
// that still knows the session is not this.
func grokRejected(message string) bool {
	text := strings.ToLower(message)
	if !strings.Contains(text, "session") && !strings.Contains(text, "conversation") {
		return false
	}
	return strings.Contains(text, "not found") ||
		strings.Contains(text, "no conversation") ||
		strings.Contains(text, "does not exist") ||
		strings.Contains(text, "unknown")
}

func (p *grokParser) flushText(events []Event) []Event {
	if p.thought.Len() > 0 {
		events = append(events, Event{Type: TypeThinking, Text: p.thought.String(), synthetic: true})
		p.thought.Reset()
	}
	if p.text.Len() == 0 {
		return events
	}
	p.lastText = p.text.String()
	events = append(events, Event{Type: TypeAssistant, Text: p.lastText, synthetic: true})
	p.text.Reset()
	return events
}

func (p *grokParser) rememberModel(id string, usage map[string]json.RawMessage) {
	if p.model == "" && id != "" {
		p.model = id
	}
	if p.model != "" || len(usage) != 1 {
		return
	}
	for name := range usage {
		p.model = name
	}
}

// Prefer response-level usage for context tiers. When the invocation total
// includes additional calls, use the total once so those tokens are retained.
func (p *grokParser) finishUsage(total *grokUsage, requestID string) []Event {
	model := p.model
	if model == "" {
		model = p.fallbackModel
	}
	if total != nil && (len(p.calls) == 0 || p.callTotals != *total) {
		return []Event{total.event(requestID, model)}
	}
	for i := range p.calls {
		if p.calls[i].Usage.Model == "" {
			p.calls[i].Usage.Model = model
		}
	}
	return p.calls
}

func (p *grokParser) Feed(line []byte) ([]Event, string) {
	var msg struct {
		Type       string                     `json:"type"`
		Data       string                     `json:"data"`
		Text       string                     `json:"text"`
		Message    string                     `json:"message"`
		StopReason string                     `json:"stopReason"`
		SessionID  string                     `json:"sessionId"`
		RequestID  string                     `json:"requestId"`
		MessageID  string                     `json:"messageId"`
		Model      string                     `json:"model"`
		ToolCallID string                     `json:"toolCallId"`
		ToolName   string                     `json:"toolName"`
		Name       string                     `json:"name"`
		Status     string                     `json:"status"`
		RawInput   json.RawMessage            `json:"rawInput"`
		RawOutput  json.RawMessage            `json:"rawOutput"`
		Usage      *grokUsage                 `json:"usage"`
		ModelUsage map[string]json.RawMessage `json:"modelUsage"`
	}
	if json.Unmarshal(line, &msg) != nil || msg.Type == "" {
		return nil, ""
	}
	var events []Event
	switch msg.Type {
	case "text":
		p.text.WriteString(msg.Data)
	case "thought":
		p.thought.WriteString(msg.Data)
	case "tool_call":
		events = p.flushText(events)
		p.lastText = ""
		name := msg.ToolName
		if name == "" {
			name = msg.Name
		}
		if p.tools == nil {
			p.tools = map[string]string{}
		}
		p.tools[msg.ToolCallID] = name
		events = append(events, toolUseFor(grokDriver{}, name, msg.ToolCallID, msg.RawInput))
	case "tool_call_update":
		if msg.Status != "completed" && msg.Status != "failed" && msg.Status != "cancelled" {
			return nil, ""
		}
		name := p.tools[msg.ToolCallID]
		events = append(events, Event{
			Type: TypeToolResult, Tool: name, CallID: msg.ToolCallID,
			Output: flexibleText(msg.RawOutput), IsError: msg.Status != "completed",
		})
	case "usage":
		events = p.flushText(events)
		if msg.Usage != nil {
			p.calls = append(p.calls, msg.Usage.event(msg.MessageID, msg.Model))
			p.callTotals.Input += msg.Usage.Input
			p.callTotals.Output += msg.Usage.Output
			p.callTotals.CacheRead += msg.Usage.CacheRead
			p.callTotals.CacheWrite += msg.Usage.CacheWrite
		}
	case "error":
		events = p.flushText(events)
		p.failure = msg.Message
		if p.failure == "" {
			p.failure = msg.Data
		}
		if p.failure == "" {
			p.failure = "grok error"
		}
		events = append(events, Event{Type: TypeError, Text: p.failure})
	case "end":
		p.sawEnd = true
		events = p.flushText(events)
		final := msg.Text
		if final == "" {
			final = p.lastText
		}
		p.rememberModel(msg.Model, msg.ModelUsage)
		p.output = final
		switch msg.StopReason {
		case "cancelled", "refusal", "error":
			p.output = ""
			if p.failure == "" {
				p.failure = "grok turn " + msg.StopReason
			}
			events = append(events, Event{Type: TypeError, Text: p.failure})
		}
		events = append(events, p.finishUsage(msg.Usage, msg.RequestID)...)
	default:
		return nil, ""
	}
	return events, msg.SessionID
}

// grokUsage is the headless spend object. input_tokens is the uncached part.
type grokUsage struct {
	Input      int64 `json:"input_tokens"`
	Output     int64 `json:"output_tokens"`
	CacheRead  int64 `json:"cache_read_input_tokens"`
	CacheWrite int64 `json:"cache_creation_input_tokens"`
}

func (u grokUsage) event(id, model string) Event {
	return Event{
		Type: TypeUsage, UsageID: id,
		Usage: &TokenUsage{
			Model: model, Input: u.Input, Output: u.Output,
			CacheRead: u.CacheRead, CacheWrite: u.CacheWrite,
		},
	}
}
