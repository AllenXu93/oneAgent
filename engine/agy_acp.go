package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/internal/testwait"
)

const (
	agyFirstPrompt       = 1 << 32
	agyACPFile           = "agy-acp.json"
	agyLoadReplayVersion = "1.5.15"
)

// The CLI sends these provider failures as text followed by a successful
// end_turn, rather than as a JSON-RPC error. A real failure arrives as its
// own warning-prefix chunk after a newline and ends the final prompt text
// with a known gRPC status, so ordinary replies that quote such a line are
// left alone.
var (
	agyCLIWarningChunk = regexp.MustCompile(`^(?:\r?\n)[ \t]*⚠[ \t]*$`)
	agyACPFailure      = regexp.MustCompile(`^[ \t]*⚠[ \t]+((?:CANCELLED|UNKNOWN|INVALID_ARGUMENT|DEADLINE_EXCEEDED|NOT_FOUND|ALREADY_EXISTS|PERMISSION_DENIED|RESOURCE_EXHAUSTED|FAILED_PRECONDITION|ABORTED|OUT_OF_RANGE|UNIMPLEMENTED|INTERNAL|UNAVAILABLE|DATA_LOSS|UNAUTHENTICATED) \(code [45][0-9]{2}\): [^\r\n]*\S)[ \t\r\n]*\z`)
)

var errAgyACPUnavailable = errors.New("agy ACP is unavailable for this request")

type agyACPState struct {
	Session     string
	Model       string
	Key         string
	LastID      int64
	LoadReplyID int64 `json:",omitempty"`
}

type agyACPTurn struct {
	suggestions *acpSuggestions

	sink  Sink
	req   Request
	mu    sync.Mutex
	state agyACPState
	// ACP answers an earlier prompt as soon as it hands off to a newer one.
	// Only the latest accepted request ends the oneAgent turn.
	active   int64
	ready    bool
	settling bool
	ended    bool
	replies  map[int64]Result
	refused  map[int64]bool
	steerMu  sync.Mutex
	ack      chan error
	prev     int64
	next     int64
	done     chan struct{}
	result   Result

	// Only the stdout reader changes these fields.
	text, thought     strings.Builder
	segment           int
	output            string
	providerError     error
	warningAt         int
	tools             map[string]string
	awaitingLoadReply int64
	contextPrompt     int64
	contextUsed       int64
	contextWindow     int64
}

func startAgyACP(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	sink = sink.withDefaults()
	t := &agyACPTurn{
		suggestions: newACPSuggestions(req),
		sink:        sink, req: req, done: make(chan struct{}), tools: map[string]string{},
		replies: map[int64]Result{}, refused: map[int64]bool{}, warningAt: -1,
	}
	if req.Adopt != nil {
		data, err := os.ReadFile(filepath.Join(req.Dir, agyACPFile))
		if err == nil {
			err = json.Unmarshal(data, &t.state)
		}
		if err != nil || t.state.Session == "" || t.state.LastID < agyFirstPrompt || (req.Fork && strings.EqualFold(t.state.Session, req.Resume)) {
			req.Adopt.Kill()
			return nil, firstErr(err, errors.New("agy ACP setup did not finish"))
		}
		t.active = t.state.LastID
		t.awaitingLoadReply = t.state.LoadReplyID
		sink.NativeID(t.state.Session)
	}
	dirReq := req
	dirReq.WorkspaceRules, dirReq.RuntimeContext = "", ""
	// Native ACP may ask for permission even without an explicit
	// interactive override. Forward the request without changing the mode.
	interactive := (req.Interactive || req.useNativePermissions()) && !req.NoTools
	args := []string{"acp"}
	if req.bypassPermissions() {
		args = append(args, "--dangerously-skip-permissions")
	}
	if req.NoTools {
		args = []string{"acp", "--agent", agyAgentName(req.SystemPrompt)}
	}
	args, err := agyWorkspaceArgs(dirReq, args)
	if err != nil {
		return nil, err
	}
	actions := newTurnActions(req, sink)
	rpc, err := startRPC(ctx, "agy ACP", acpRPC, req, sink, args, rpcHandlers{
		interactive: actions.acpHandler(interactive, func() string {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.ended {
				return ""
			}
			return t.state.Session
		}),
		notify: t.notify, reply: t.reply,
		request: func(method string) {
			sink.Event(Event{Type: TypeNotice, Text: "agy unhandled request: " + method})
		},
	})
	if err != nil {
		return nil, err
	}
	p := rpc.proc
	if req.Adopt == nil {
		if err := t.begin(ctx, rpc); err != nil {
			_ = rpc.stdin.Close()
			p.terminate()
			<-p.done
			return nil, err
		}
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
			_ = rpc.stdin.Close()
		}
		select {
		case <-t.done:
			done <- t.result
		default:
			t.flush()
			done <- Result{NativeID: t.state.Session, Model: t.state.Model, Effort: req.Effort,
				Err: firstErr(t.providerError, p.err, errors.New("agy ACP closed before prompt completion"))}
		}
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

type agyACPOption struct {
	ID      string `json:"id"`
	Current string `json:"currentValue"`
	Options []struct {
		Value string `json:"value"`
	} `json:"options"`
}

func (t *agyACPTurn) begin(ctx context.Context, rpc *rpcConn) error {
	setup, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var init acpInitialization
	err := rpc.call(setup, "initialize", map[string]any{
		"protocolVersion": 1, "clientCapabilities": t.suggestions.capabilities(),
		"clientInfo": map[string]string{"name": "oneagent", "version": "1"},
	}, &init)
	if err != nil || init.Version != 1 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: initialize: %v", errAgyACPUnavailable, err)
	}

	req := t.req
	if len(req.Images) > 0 && !init.Capabilities.Prompt.Image {
		return fmt.Errorf("%w: CLI did not advertise image prompts", errAgyACPUnavailable)
	}
	promptReq := req
	// The native transcript keeps the ACP prompt, so use the same context
	// envelope the transcript parser already removes from user messages.
	if !req.NoTools {
		promptReq.Prompt = WrapTaskContext(req.Prompt, joinInstructions(req.WorkspaceRules, req.RuntimeContext))
	}
	prompt, err := acpPrompt(promptReq, "agy")
	if err != nil {
		return err
	}
	cwd, err := filepath.Abs(req.CWD)
	if err != nil {
		return err
	}
	method := "session/new"
	params := map[string]any{"cwd": cwd, "mcpServers": []any{}}
	if req.Fork {
		if init.Capabilities.Sessions.Fork == nil {
			return fmt.Errorf("%w: 当前 Agy 未提供 session/fork，请升级 Agy", ErrUnsupported)
		}
		method, params["sessionId"] = "session/fork", req.Resume
	} else if req.Resume != "" {
		method, params["sessionId"] = "session/resume", req.Resume
		if init.Capabilities.LoadSession && versionAtLeast(init.AgentInfo.Version, agyLoadReplayVersion) {
			// AGY can replay history during the first prompt after resume.
			// Since 1.5.15, load finishes replay before replying, while the prompt is inactive.
			method = "session/load"
		}
	}
	var opened struct {
		Session string `json:"sessionId"`
		Models  struct {
			Current string `json:"currentModelId"`
		} `json:"models"`
		Options []agyACPOption `json:"configOptions"`
	}
	if err := rpc.call(setup, method, params, &opened); err != nil {
		// Only ordinary turns may fall back to print mode. A fork must not
		// resume the parent if the ACP call fails.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %s: %v", errAgyACPUnavailable, method, err)
	}
	var loadReplyID int64
	if method == "session/load" || method == "session/fork" {
		// Setup is the only caller assigning RPC IDs until begin returns.
		loadReplyID = rpc.nextID.Load()
	}
	session := req.Resume
	if req.Fork {
		session = strings.TrimSpace(opened.Session)
		if session == "" || strings.EqualFold(session, strings.TrimSpace(req.Resume)) {
			return errors.New("Agy 分叉未返回独立会话 ID，已停止发送")
		}
	} else if session == "" {
		session = opened.Session
	}
	if session == "" || len(opened.Options) == 0 {
		return errAgyACPUnavailable
	}

	model, effort := req.Model, req.Effort
	if base, level, ok := agyModelEffort(model); ok {
		model = base
		if effort == "" {
			effort = level
		}
	}
	options := opened.Options
	resolved := opened.Models.Current
	mode := "accept-edits"
	if !req.bypassPermissions() {
		mode = ""
	}
	for _, setting := range []struct{ id, value string }{
		{"model", model}, {"thought_level", effort}, {"mode", mode},
	} {
		if setting.value == "" {
			continue
		}
		current, supported := agyOption(options, setting.id, setting.value)
		if !supported {
			return fmt.Errorf("%w: %s=%s", errAgyACPUnavailable, setting.id, setting.value)
		}
		if current != setting.value {
			var changed struct {
				Options []agyACPOption `json:"configOptions"`
			}
			if err := rpc.call(setup, "session/set_config_option", map[string]string{
				"sessionId": session, "configId": setting.id, "value": setting.value,
			}, &changed); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return fmt.Errorf("%w: %s: %v", errAgyACPUnavailable, setting.id, err)
			}
			current, _ = agyOption(changed.Options, setting.id, setting.value)
			if current != setting.value {
				return fmt.Errorf("%w: %s did not select %s", errAgyACPUnavailable, setting.id, setting.value)
			}
			options = changed.Options
		}
	}
	if req.Model != "" {
		resolved = req.Model
	} else if effort != "" {
		if base, _, ok := agyModelEffort(resolved); ok {
			resolved = base + "-" + effort
		}
	}
	t.mu.Lock()
	t.state = agyACPState{Session: session, Model: resolved, Key: messageID(), LoadReplyID: loadReplyID}
	err = t.sendPrompt(rpc, prompt)
	t.mu.Unlock()
	if err == nil {
		t.sink.NativeID(session)
	}
	return err
}

func agyModelEffort(model string) (base, level string, ok bool) {
	if i := strings.LastIndexByte(model, '-'); i > 0 {
		switch model[i+1:] {
		case "low", "medium", "high", "xhigh", "max":
			return model[:i], model[i+1:], true
		}
	}
	return model, "", false
}

func agyOption(options []agyACPOption, id, value string) (current string, supported bool) {
	for _, option := range options {
		if option.ID == id {
			if option.Current == value {
				return value, true
			}
			for _, choice := range option.Options {
				if choice.Value == value {
					return option.Current, true
				}
			}
			return option.Current, false
		}
	}
	return "", false
}

// sendPrompt is called with mu held. Record the request ID so a takeover worker
// can distinguish an early handoff reply from completion of the latest prompt.
func (t *agyACPTurn) sendPrompt(rpc *rpcConn, prompt []map[string]string) error {
	state := t.state
	state.LastID = max(agyFirstPrompt, state.LastID+1)
	if err := t.saveState(state); err != nil {
		return err
	}
	err := rpc.send(acpRPC.request(state.LastID, "session/prompt", map[string]any{
		"sessionId": state.Session,
		"prompt":    prompt,
	}))
	if err != nil {
		if t.state.LastID != 0 {
			_ = t.saveState(t.state)
		}
		return err
	}
	t.state.LastID, t.active = state.LastID, state.LastID
	return nil
}

func (t *agyACPTurn) saveState(state agyACPState) error {
	if t.req.Dir == "" {
		return nil
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	path := filepath.Join(t.req.Dir, agyACPFile)
	if err := os.WriteFile(path+".tmp", data, 0600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func (t *agyACPTurn) steer(ctx context.Context, rpc *rpcConn, text string) error {
	t.steerMu.Lock()
	defer t.steerMu.Unlock()
	t.mu.Lock()
	if !t.ready || t.settling || t.ended || ctx.Err() != nil {
		t.mu.Unlock()
		return rejectedSteer{firstErr(ctx.Err(), errors.New("agy has no active prompt to steer"))}
	}
	select {
	case <-rpc.proc.done:
		t.mu.Unlock()
		return rejectedSteer{errors.New("agy ACP closed")}
	default:
	}
	prev := t.active
	if err := t.sendPrompt(rpc, []map[string]string{{"type": "text", "text": text}}); err != nil {
		t.mu.Unlock()
		return err
	}
	ack := make(chan error, 1)
	t.ack, t.prev, t.next = ack, prev, t.active
	t.mu.Unlock()
	select {
	case err := <-ack:
		return err
	case <-ctx.Done():
		// ACP has no separate acceptance response. Once dispatched, a slow
		// response cannot justify sending the same prompt again.
		select {
		case err := <-ack:
			return err
		default:
			return nil
		}
	case <-rpc.proc.done:
		select {
		case err := <-ack:
			return err
		default:
			return firstErr(rpc.proc.err, errors.New("agy ACP closed while steering"))
		}
	}
}

func (t *agyACPTurn) notify(method string, params, raw json.RawMessage) {
	if method != "session/update" || t.awaitingLoadReply != 0 {
		return
	}
	var message struct {
		Session string `json:"sessionId"`
		Update  struct {
			Suggestions json.RawMessage `json:"suggestions"`

			Type    string          `json:"sessionUpdate"`
			Content json.RawMessage `json:"content"`
			Call    string          `json:"toolCallId"`
			Name    string          `json:"name"`
			Title   string          `json:"title"`
			Status  string          `json:"status"`
			Input   json.RawMessage `json:"rawInput"`
			Output  json.RawMessage `json:"rawOutput"`
			Used    int64           `json:"used"`
			Size    int64           `json:"size"`
		} `json:"update"`
	}
	if json.Unmarshal(params, &message) != nil {
		return
	}
	update := message.Update
	t.mu.Lock()
	if message.Update.Type == "prompt_suggestions_update" && message.Session == t.state.Session && t.active != 0 {
		t.mu.Unlock()
		t.suggestions.update(message.Update.Suggestions)
		return
	}
	if message.Session != t.state.Session || t.active == 0 || t.ended {
		t.mu.Unlock()
		return
	}
	model, prompt := t.state.Model, t.active
	if t.prev != 0 && t.active == t.next {
		if _, handedOff := t.replies[t.prev]; !handedOff {
			prompt = t.prev
		}
	}
	switch update.Type {
	case "agent_message_chunk", "agent_thought_chunk", "tool_call", "tool_call_update", "usage_update":
		t.ready = true
		// The earlier request can finish naturally before the steer is
		// validated. Wait for progress after the handoff or the steer reply.
		if _, handedOff := t.replies[t.prev]; t.ack != nil && t.active == t.next && handedOff {
			t.ack <- nil
			t.ack = nil
		}
	}
	t.mu.Unlock()
	switch update.Type {
	case "usage_update":
		if update.Size > 0 {
			t.contextWindow = update.Size
		}
		if update.Used > 0 {
			t.contextPrompt, t.contextUsed = prompt, update.Used
			deliver(t.sink, ContextSnapshot{Model: model, Tokens: t.contextUsed, Window: t.contextWindow}.event(), raw)
		} else if t.contextPrompt == prompt && t.contextUsed > 0 && update.Size > 0 {
			deliver(t.sink, ContextSnapshot{Model: model, Tokens: t.contextUsed, Window: t.contextWindow}.event(), raw)
		}
	case "agent_message_chunk":
		t.chunk(TypeAssistantDelta, "-text", &t.text, flexibleText(update.Content), raw)
	case "agent_thought_chunk":
		t.chunk(TypeThinkingDelta, "-thought", &t.thought, flexibleText(update.Content), raw)
	case "tool_call":
		t.flush()
		name := firstNonEmpty(update.Name, update.Title)
		t.tools[update.Call] = name
		deliver(t.sink, toolUseFor(agyDriver{}, name, update.Call, update.Input), raw)
	case "tool_call_update":
		name, exists := t.tools[update.Call]
		if exists && (update.Status == "completed" || update.Status == "failed" || update.Status == "cancelled") {
			delete(t.tools, update.Call)
			var result struct {
				Output   string `json:"output"`
				ExitCode int    `json:"exit_code"`
			}
			_ = json.Unmarshal(update.Output, &result)
			output := firstNonEmpty(result.Output, flexibleText(update.Content), flexibleText(update.Output))
			deliver(t.sink, Event{Type: TypeToolResult, Tool: name, CallID: update.Call,
				Output: output, IsError: update.Status != "completed" || result.ExitCode != 0}, raw)
		}
	}
}

func (t *agyACPTurn) streamID(suffix string) string {
	return fmt.Sprintf("agy:%s:%d%s", t.state.Key, t.segment, suffix)
}

func (t *agyACPTurn) chunk(kind, suffix string, buffer *strings.Builder, text string, raw json.RawMessage) {
	if text != "" {
		if suffix == "-text" && agyCLIWarningChunk.MatchString(text) {
			t.warningAt = buffer.Len()
		}
		buffer.WriteString(text)
		if t.req.Deltas {
			deliver(t.sink, Event{Type: kind, Text: text, StreamID: t.streamID(suffix)}, raw)
		}
	}
}

func (t *agyACPTurn) flush() { t.flushText(false) }

func (t *agyACPTurn) finish() { t.flushText(true) }

func (t *agyACPTurn) flushText(final bool) {
	if t.thought.Len() > 0 {
		t.sink.Event(Event{Type: TypeThinking, Text: t.thought.String(), StreamID: t.streamID("-thought")})
		t.thought.Reset()
	}
	if t.text.Len() > 0 {
		text := t.text.String()
		if failure, before, ok := t.providerFailure(text, final); ok {
			t.providerError = errors.New(failure)
			text = before
		}
		if strings.TrimSpace(text) != "" {
			t.output = text
			t.sink.Event(Event{Type: TypeAssistant, Text: text, StreamID: t.streamID("-text")})
		}
		t.text.Reset()
	}
	t.warningAt = -1
	t.segment++
}

func (t *agyACPTurn) providerFailure(text string, final bool) (string, string, bool) {
	if !final || t.warningAt < 0 || t.warningAt >= len(text) {
		return "", text, false
	}
	rest := text[t.warningAt:]
	prefix := ""
	switch {
	case strings.HasPrefix(rest, "\r\n"):
		prefix = "\r\n"
	case strings.HasPrefix(rest, "\n"):
		prefix = "\n"
	default:
		return "", text, false
	}
	match := agyACPFailure.FindStringSubmatch(rest[len(prefix):])
	if match == nil {
		return "", text, false
	}
	return strings.TrimSpace(match[1]), strings.TrimRight(text[:t.warningAt], "\r\n"), true
}

func (t *agyACPTurn) reply(in rpcIncoming) {
	if in.callID < agyFirstPrompt {
		if in.callID == t.awaitingLoadReply {
			t.awaitingLoadReply = 0
		}
		return
	}
	t.mu.Lock()
	if t.ended || in.callID > t.state.LastID {
		t.mu.Unlock()
		return
	}
	state := t.state
	refused := false
	if in.callID > agyFirstPrompt && in.err != nil {
		previous := in.callID - 1
		for t.refused[previous] {
			previous--
		}
		_, handedOff := t.replies[previous]
		// Validation errors only reject this input. Other errors after the
		// handoff can come from execution of the new prompt.
		refused = !handedOff || in.err.Code == -32600 || in.err.Code == -32601 || in.err.Code == -32602
	}
	if in.callID == t.active && !refused {
		t.settling = true
	}
	t.mu.Unlock()
	var result Result
	if !refused {
		t.finish()
		result = t.promptResult(state, in)
		t.providerError = nil
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if refused {
		t.refused[in.callID] = true
		for t.refused[t.active] {
			t.active--
		}
	} else {
		t.replies[in.callID] = result
	}
	if t.ack != nil {
		switch {
		case refused && in.callID == t.next:
			t.ack <- rejectedSteer{in.err}
			t.ack = nil
		case in.callID == t.next && !refused:
			t.ack <- nil
			t.ack = nil
		}
	}
	if final, ok := t.replies[t.active]; ok {
		t.result, t.ended = final, true
		close(t.done)
	}
}

func (t *agyACPTurn) promptResult(state agyACPState, in rpcIncoming) Result {
	result := Result{NativeID: state.Session, Model: state.Model, Effort: t.req.Effort}
	if in.err != nil {
		result.Err = in.err
		return result
	}
	var end struct {
		Reason string `json:"stopReason"`
		Usage  *struct {
			Input  int64 `json:"inputTokens"`
			Output int64 `json:"outputTokens"`
			Read   int64 `json:"cachedReadTokens"`
			Write  int64 `json:"cachedWriteTokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(in.result, &end); err != nil {
		result.Err = err
		return result
	}
	if end.Usage != nil {
		usage := &TokenUsage{Model: state.Model, Input: end.Usage.Input, Output: end.Usage.Output,
			CacheRead: end.Usage.Read, CacheWrite: end.Usage.Write}
		ev := Event{Type: TypeUsage, UsageID: fmt.Sprintf("%s:%d", state.Key, in.callID), Usage: usage}
		if t.contextPrompt == in.callID && t.contextUsed > 0 {
			snapshot := ContextSnapshot{Model: state.Model, Tokens: t.contextUsed, Window: t.contextWindow}.event()
			ev.Kind, ev.Input = snapshot.Kind, snapshot.Input
		}
		t.sink.Event(ev)
	}
	switch end.Reason {
	case "end_turn", "max_tokens", "max_turn_requests":
		result.Output, result.Err = t.output, t.providerError
	case "cancelled":
		result.Err = interrupted("agy turn cancelled")
	default:
		result.Err = fmt.Errorf("agy stopped with reason %q", end.Reason)
	}
	return result
}
