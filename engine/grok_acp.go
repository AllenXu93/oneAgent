package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/internal/testwait"
)

const (
	// A fixed ID lets a takeover worker find the original prompt's terminal
	// response when replaying stdout. Regular calls use IDs allocated by rpcConn.
	grokPromptID    = 1 << 32
	grokSessionFile = "grok-acp-session"
)

var errGrokACPUnavailable = errors.New("grok ACP does not support this request")

type grokACPTurn struct {
	suggestions *acpSuggestions

	sink  Sink
	mu    sync.Mutex
	id    string
	ready bool
	ended bool
	// Only the RPC reader changes the parser and the terminal result.
	parser grokParser
	result Result
	done   chan struct{}
}

func startGrokACP(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	sink = sink.withDefaults()
	t := &grokACPTurn{
		suggestions: newACPSuggestions(req),
		sink:        sink, done: make(chan struct{}), parser: grokParser{tools: map[string]string{}},
	}
	t.result.Effort = req.Effort
	if req.Adopt != nil {
		id, err := os.ReadFile(filepath.Join(req.Dir, grokSessionFile))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		t.id = string(id)
	}
	// Native ACP may ask for permission even without an explicit
	// interactive override. Forward the request without changing the mode.
	interactive := (req.Interactive || req.useNativePermissions()) && !req.NoTools
	args := []string{"--sandbox", "workspace", "agent", "--no-leader"}
	if req.bypassPermissions() {
		args = append(args, "--always-approve")
	}
	if model := grokModel(req); model != "" {
		args = append(args, "--model", model)
	}
	args = append(args, "stdio")
	actions := newTurnActions(req, sink)
	rpc, err := startRPC(ctx, "grok ACP", acpRPC, req, sink, args, rpcHandlers{
		interactive: actions.acpHandler(interactive, func() string {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.ended {
				return ""
			}
			return t.id
		}),
		notify: t.notify,
		reply:  t.reply,
		request: func(method string) {
			sink.Event(Event{Type: TypeNotice, Text: "grok unhandled request: " + method})
		},
	})
	if err != nil {
		return nil, err
	}
	p := rpc.proc
	if req.Adopt == nil {
		if err = t.begin(ctx, rpc, req); err != nil {
			p.terminate()
			<-p.done
			_ = rpc.stdin.Close()
			return nil, err
		}
	} else if t.id == "" {
		// The earlier worker died before recording a session or sending its prompt.
		p.terminate()
	}

	done := make(chan Result, 1)
	go func() {
		defer actions.close()
		select {
		case <-t.done:
			if t.suggestions != nil {
				done <- t.result
				return
			}
			_ = rpc.stdin.Close()
			select {
			case <-p.done:
			case <-time.After(testwait.Period(finishGrace)):
				p.terminate()
				<-p.done
			}
		case <-p.done:
		}
		_ = rpc.stdin.Close()
		select {
		case <-t.done:
		default:
			t.emit(t.parser.flushText(nil), nil)
			t.result.Err = firstErr(p.err, errors.New("grok ACP closed before prompt completion"))
		}
		done <- t.result
	}()
	turn := &Turn{Done: done, Steer: func(ctx context.Context, text string) error {
		return t.steer(ctx, rpc, text)
	}}
	t.suggestions.attach(turn, rpc)
	if interactive {
		turn.ReplyAction = actions.reply
	}
	return turn, nil
}

type grokACPConfig struct {
	ID      string `json:"id"`
	Current string `json:"currentValue"`
}

func (t *grokACPTurn) begin(ctx context.Context, rpc *rpcConn, req Request) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var init acpInitialization
	if err := grokSetupCall(ctx, rpc, "initialize", map[string]any{
		"protocolVersion": 1, "clientCapabilities": t.suggestions.capabilities(),
		"clientInfo": map[string]string{"name": "oneagent", "version": "1"},
	}, &init); err != nil {
		return err
	}
	if len(req.Images) > 0 && !init.Capabilities.Prompt.Image {
		return fmt.Errorf("%w: CLI did not advertise image prompts", errGrokACPUnavailable)
	}
	prompt, err := acpPrompt(req, "grok")
	if err != nil {
		return err
	}
	cwd := req.CWD
	if cwd == "" {
		if cwd, err = os.Getwd(); err != nil {
			return err
		}
	}
	effort := req.Effort
	if effort == "off" {
		effort = "none"
	}
	meta := map[string]string{}
	if extra := joinInstructions(req.WorkspaceRules, req.RuntimeContext); extra != "" {
		meta["rules"] = extra
	}
	if req.SystemPrompt != "" {
		meta["systemPromptOverride"] = req.SystemPrompt
	}
	if effort != "" {
		meta["reasoningEffort"] = effort
	}
	params := map[string]any{"cwd": cwd, "mcpServers": []any{}, "_meta": meta}
	method, id := "session/new", req.Resume
	if req.Fork {
		sourceCWD := grokRecordedCWD(req.Env, id)
		if sourceCWD == "" {
			sourceCWD = cwd
		}
		var fork struct {
			ID string `json:"newSessionId"`
		}
		if err := grokSetupCall(ctx, rpc, "_x.ai/session/fork", map[string]string{
			"sourceSessionId": id, "sourceCwd": sourceCWD, "newCwd": cwd,
		}, &fork); err != nil {
			return err
		}
		id = fork.ID
		if id == "" {
			return errors.New("grok ACP fork omitted the session ID")
		}
	}
	if id != "" {
		method, params["sessionId"] = "session/resume", id
	}
	var session struct {
		ID      string          `json:"sessionId"`
		Options []grokACPConfig `json:"configOptions"`
	}
	if err := grokSetupCall(ctx, rpc, method, params, &session); err != nil {
		var rpcErr *rpcError
		if id != "" && errors.As(err, &rpcErr) && (rpcErr.Message == "Path not found." || grokRejected(rpcErr.Message)) {
			if !req.Fork && grokRecordedCWD(req.Env, id) != "" {
				// ACP looks in the requested cwd. The headless CLI can resume
				// a session from another cwd.
				return fmt.Errorf("%w: %w", errGrokACPUnavailable, err)
			}
			return fmt.Errorf("%w: %s", ErrSessionInvalid, err)
		}
		return BusyError(err)
	}
	if id == "" {
		id = session.ID
	}
	if id == "" {
		return errors.New("grok ACP omitted the session ID")
	}
	for _, choice := range []struct{ key, value string }{
		{"model", grokModel(req)}, {"reasoning_effort", effort},
	} {
		if choice.value == "" {
			continue
		}
		for _, option := range session.Options {
			if option.ID == choice.key && option.Current != choice.value {
				err := grokSetupCall(ctx, rpc, "session/set_config_option", map[string]string{
					"sessionId": id, "configId": choice.key, "value": choice.value,
				}, nil)
				var rpcErr *rpcError
				if choice.key == "reasoning_effort" && errors.As(err, &rpcErr) && rpcErr.Code == -32602 {
					return fmt.Errorf("%w: %w", errGrokACPUnavailable, err)
				}
				if err != nil {
					return err
				}
				break
			}
		}
	}
	if req.Dir != "" {
		if err := os.WriteFile(filepath.Join(req.Dir, grokSessionFile), []byte(id), 0600); err != nil {
			return err
		}
	}
	t.mu.Lock()
	t.id = id
	t.mu.Unlock()
	t.sink.NativeID(id)
	return rpc.send(acpRPC.request(grokPromptID, "session/prompt", map[string]any{
		"sessionId": id,
		"prompt":    prompt,
	}))
}

func grokSetupCall(ctx context.Context, rpc *rpcConn, method string, params, out any) error {
	if err := rpc.call(ctx, method, params, out); err != nil {
		var rpcErr *rpcError
		if errors.As(err, &rpcErr) && rpcErr.Code == -32601 {
			return fmt.Errorf("%w: %w", errGrokACPUnavailable, err)
		}
		return fmt.Errorf("grok %s: %w", method, err)
	}
	return nil
}

func (t *grokACPTurn) steer(ctx context.Context, rpc *rpcConn, text string) error {
	t.mu.Lock()
	id, ready := t.id, t.ready && !t.ended
	t.mu.Unlock()
	if !ready {
		return rejectedSteer{errors.New("grok has no active prompt to interject into")}
	}
	select {
	case <-rpc.proc.done:
		return rejectedSteer{errors.New("grok ACP closed")}
	default:
	}
	var ack struct {
		Result struct {
			Status string `json:"status"`
		} `json:"result"`
	}
	if err := rpc.call(ctx, "_x.ai/interject", map[string]string{"sessionId": id, "text": text}, &ack); err != nil {
		return steerRPCError(err)
	}
	if ack.Result.Status != "queued" {
		return rejectedSteer{errors.New("grok did not accept the interjection")}
	}
	return nil
}

func (t *grokACPTurn) emit(events []Event, raw json.RawMessage) {
	for _, event := range events {
		deliver(t.sink, event, raw)
	}
}

func (t *grokACPTurn) notify(method string, params, raw json.RawMessage) {
	if method != "session/update" && method != "_x.ai/session/prompt_complete" {
		return
	}
	var message struct {
		ID     string `json:"sessionId"`
		Update struct {
			Suggestions json.RawMessage `json:"suggestions"`

			Type      string          `json:"sessionUpdate"`
			Title     string          `json:"title"`
			ToolID    string          `json:"toolCallId"`
			Status    string          `json:"status"`
			RawInput  json.RawMessage `json:"rawInput"`
			RawOutput json.RawMessage `json:"rawOutput"`
			Content   json.RawMessage `json:"content"`
		} `json:"update"`
	}
	if json.Unmarshal(params, &message) != nil {
		return
	}
	t.mu.Lock()
	if message.Update.Type == "prompt_suggestions_update" && t.id != "" && message.ID == t.id {
		t.mu.Unlock()
		t.suggestions.update(message.Update.Suggestions)
		return
	}
	if t.id == "" || message.ID != t.id || t.ended {
		t.mu.Unlock()
		return
	}
	if method == "_x.ai/session/prompt_complete" {
		t.ended = true
		t.mu.Unlock()
		return
	}
	update, p := message.Update, &t.parser
	switch update.Type {
	case "agent_message_chunk", "agent_thought_chunk", "tool_call", "tool_call_update":
		t.ready = true
	}
	t.mu.Unlock()

	switch update.Type {
	case "agent_message_chunk":
		p.text.WriteString(flexibleText(update.Content))
	case "agent_thought_chunk":
		p.thought.WriteString(flexibleText(update.Content))
	case "tool_call":
		t.emit(p.flushText(nil), nil)
		p.tools[update.ToolID] = update.Title
		deliver(t.sink, toolUseFor(grokDriver{}, update.Title, update.ToolID, update.RawInput), raw)
	case "tool_call_update":
		switch update.Status {
		case "completed", "failed", "cancelled":
			output := flexibleText(update.Content)
			if output == "" {
				output = flexibleText(update.RawOutput)
			}
			deliver(t.sink, Event{
				Type: TypeToolResult, Tool: p.tools[update.ToolID], CallID: update.ToolID,
				Output: output, IsError: update.Status != "completed",
			}, raw)
		}
	}
}

func (t *grokACPTurn) reply(reply rpcIncoming) {
	if reply.callID != grokPromptID {
		return
	}
	t.mu.Lock()
	t.ended = true
	t.result.NativeID = t.id
	t.mu.Unlock()
	defer close(t.done)
	text := t.parser.text.String()
	t.emit(t.parser.flushText(nil), nil)
	if reply.err != nil {
		t.result.Err = reply.err
		var detail struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(reply.err.Data, &detail) == nil && detail.Message != "" && detail.Message != reply.err.Message {
			t.result.Err = fmt.Errorf("%w: %s", reply.err, detail.Message)
		}
		return
	}
	var end struct {
		StopReason string `json:"stopReason"`
		Meta       struct {
			Model    string `json:"modelId"`
			PromptID string `json:"promptId"`
			Usage    *struct {
				Input      int64 `json:"inputTokens"`
				Output     int64 `json:"outputTokens"`
				CacheRead  int64 `json:"cachedReadTokens"`
				CacheWrite int64 `json:"cacheCreationTokens"`
			} `json:"usage"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(reply.result, &end); err != nil {
		t.result.Err = err
		return
	}
	t.result.Model = end.Meta.Model
	if usage := end.Meta.Usage; usage != nil {
		t.sink.Event(Event{Type: TypeUsage, UsageID: end.Meta.PromptID, Usage: &TokenUsage{
			Model: end.Meta.Model, Input: max(0, usage.Input-usage.CacheRead-usage.CacheWrite),
			Output: usage.Output, CacheRead: usage.CacheRead, CacheWrite: usage.CacheWrite,
		}})
	}
	switch end.StopReason {
	case "end_turn", "max_tokens", "max_turn_requests":
		t.result.Output = text
	case "cancelled":
		t.result.Err = interrupted("grok turn cancelled")
	default:
		t.result.Err = fmt.Errorf("grok stopped with reason %q", end.StopReason)
	}
}
