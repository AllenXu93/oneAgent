package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

func init() { Register(piDriver{}) }

// piDriver runs `pi --mode rpc`. Pi's RPC has a real steer command, and one process
// serves one turn, as with Codex. The turn ends at agent_settled, not agent_end:
// retries, compaction and queued messages can still follow agent_end. Event handling
// follows Senate daemon/engine/pi_rpc.go and pi_events.go.
type piDriver struct{}

func (piDriver) ID() string          { return "pi" }
func (piDriver) DisplayName() string { return "Pi" }
func (piDriver) Command() string     { return "pi" }

func (piDriver) Capabilities() Capabilities {
	return Capabilities{
		Steer:        SteerNative,
		Fork:         true,
		SystemPrompt: true,
		NoTools:      true,
		Images:       true,
		// Pi clamps a level the chosen model cannot do.
		Efforts:     []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"},
		ModelSwitch: true,
		Compact:     true,
		Deltas:      true,
		Priority:    4,
	}
}

// Models reads `pi --list-models`, a table that some versions print to stderr. A model
// is named provider/model, which is what --model takes. The table says only whether a
// model thinks, and pi clamps a level the model cannot do, so a thinking model lists
// every level.
func (piDriver) Models(ctx context.Context, bin string, env []string) Catalog {
	data, err := runCatalog(ctx, bin, env, "--list-models")
	if err != nil {
		return unavailable
	}
	catalog := Catalog{Source: "cli"}
	header := false
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if !header {
			header = len(fields) >= 6 && fields[0] == "provider" && fields[1] == "model"
			continue
		}
		if len(fields) < 6 {
			continue
		}
		model := Model{ID: fields[0] + "/" + fields[1], Images: fields[5] == "yes", Efforts: []string{"off"}, Reasoning: ReasoningUnsupported}
		if fields[4] == "yes" {
			model.Efforts = slices.Clone(Efforts)
			model.Reasoning = ReasoningSupported
		}
		catalog.Models = append(catalog.Models, model)
	}
	if len(catalog.Models) == 0 {
		return unavailable
	}
	catalog.Default = piDefaultModel(env)
	return catalog
}

// piDefaultModel is the startup model in pi's settings.json, if it names one.
func piDefaultModel(env []string) string {
	dir := envValue(env, "PI_CODING_AGENT_DIR")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".pi", "agent")
	}
	var settings struct {
		Provider string `json:"defaultProvider"`
		Model    string `json:"defaultModel"`
	}
	if data, err := os.ReadFile(filepath.Join(dir, "settings.json")); err == nil {
		_ = json.Unmarshal(data, &settings)
	}
	if settings.Model == "" {
		return ""
	}
	return piModelName(settings.Provider, settings.Model)
}

func (piDriver) Sessions() SessionFiles { return piSessions{} }

// AttachArgs opens the session in Pi's interactive program.
func (piDriver) AttachArgs(_ context.Context, _, id string) ([]string, error) {
	return []string{"--session", id}, nil
}

// piTurn is the state of one turn, written by the reading goroutine.
type piTurn struct {
	sink Sink
	mu   sync.Mutex
	// native is the session ID. A taken-over turn gets it from Request.Resume.
	native   string
	model    string
	reply    string // the last assistant text
	failure  string // the last assistant message's error, cleared when a later one succeeds
	running  bool   // a run is active, so input can be steered into it
	settled  bool
	inflight int     // steers not answered yet; the turn stays open for them
	held     *piHeld // set when the turn is held open
	aborted  bool
	done     chan struct{}
	doneOnce sync.Once
	// deltas reports incremental text. streamBase names the message being streamed,
	// and streams holds one ID per kind of text, since thinking and the reply are two
	// streams even when they are in one message.
	deltas     bool
	streamBase string
	streamSeq  int
	streams    map[string]string
}

func (t *piTurn) finish() { t.doneOnce.Do(func() { close(t.done) }) }

// piContent reads a message's content: a string, or a list of typed blocks.
type piBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

func piBlocks(raw json.RawMessage) []piBlock {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return []piBlock{{Type: "text", Text: text}}
	}
	var blocks []piBlock
	_ = json.Unmarshal(raw, &blocks)
	return blocks
}

// handle reads one event. Events are the same in every turn, so a worker that takes
// over and replays the output produces the same events in the same order.
func (t *piTurn) handle(raw json.RawMessage) {
	var e struct {
		Type       string          `json:"type"`
		Aborted    bool            `json:"aborted"`
		Message    json.RawMessage `json:"message"`
		ToolCallID string          `json:"toolCallId"`
		ToolName   string          `json:"toolName"`
		Args       json.RawMessage `json:"args"`
		Result     json.RawMessage `json:"result"`
		IsError    bool            `json:"isError"`
		Attempt    int             `json:"attempt"`
		Max        int             `json:"maxAttempts"`
		Error      string          `json:"errorMessage"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return
	}
	emit := func(event Event) { deliver(t.sink, event, raw) }
	switch e.Type {
	case "agent_start":
		t.mu.Lock()
		t.running = true
		t.mu.Unlock()
	case "message_start":
		// A new assistant message; its deltas and final events share StreamIDs. Pi
		// sends message_start for user and tool messages too, which stream nothing.
		var start struct {
			Message struct {
				ID        string `json:"id"`
				Role      string `json:"role"`
				Timestamp int64  `json:"timestamp"`
			} `json:"message"`
			MessageID string `json:"messageId"`
		}
		_ = json.Unmarshal(raw, &start)
		id := start.Message.ID
		if id == "" {
			id = start.MessageID
		}
		t.startMessage(id, start.Message.Timestamp, start.Message.Role)
	case "message_update":
		t.update(raw, emit)
	case "message_end":
		t.message(e.Message, emit)
		t.endMessage()
	case "tool_execution_start":
		emit(toolUseFor(piDriver{}, e.ToolName, e.ToolCallID, e.Args))
	case "tool_execution_end":
		emit(Event{Type: TypeToolResult, Tool: e.ToolName, CallID: e.ToolCallID, Output: flexibleText(e.Result), IsError: e.IsError})
	case "auto_retry_start":
		emit(Event{Type: TypeNotice, Text: fmt.Sprintf("pi retry %d/%d: %s", e.Attempt, e.Max, e.Error)})
	case "agent_settled":
		t.mu.Lock()
		t.running, t.settled, t.aborted = false, true, e.Aborted
		ready := t.inflight == 0
		t.mu.Unlock()
		if ready {
			t.finish()
		}
	}
}

// startMessage begins one message's stream state. Pi gives a message an ID only in
// some versions, but always a millisecond timestamp, which keeps the StreamIDs unique
// across turns. A version that says neither gets a per-turn number.
func (t *piTurn) startMessage(id string, timestamp int64, role string) {
	if role != "" && role != "assistant" {
		return // a user or tool message carries no model text to stream
	}
	t.streams = nil
	switch {
	case id != "":
		t.streamBase = id
	case timestamp != 0:
		t.streamBase = strconv.FormatInt(timestamp, 10)
	default:
		t.streamSeq++
		t.streamBase = strconv.Itoa(t.streamSeq)
	}
}

// streamID is the StreamID of one stream in the message being streamed. A thinking
// block is its own stream, keyed by the event's contentIndex: pi can put several
// thinking blocks in one message, and a host replacing one must not lose another.
// Text blocks are joined into one complete event, so their deltas share "text".
func (t *piTurn) streamID(kind string, contentIndex int) string {
	if !t.deltas || t.streamBase == "" {
		return ""
	}
	key := kind
	if kind == "thinking" {
		key = fmt.Sprintf("thinking:%d", contentIndex)
	}
	if id, ok := t.streams[key]; ok {
		return id
	}
	if t.streams == nil {
		t.streams = map[string]string{}
	}
	id := "pi:" + t.streamBase + ":" + key
	t.streams[key] = id
	return id
}

// endMessage forgets the message's streams, so nothing after it borrows an ID.
func (t *piTurn) endMessage() {
	t.streamBase, t.streams = "", nil
}

// update handles one partial message. pi sends its deltas as assistantMessageEvent,
// and the same message whole at message_end: both carry this message's StreamID.
func (t *piTurn) update(raw json.RawMessage, emit func(Event)) {
	var u struct {
		Event struct {
			Type         string `json:"type"`
			ContentIndex int    `json:"contentIndex"`
			Delta        string `json:"delta"`
		} `json:"assistantMessageEvent"`
	}
	if json.Unmarshal(raw, &u) != nil || !t.deltas {
		return
	}
	switch u.Event.Type {
	case "start":
		if t.streamBase == "" {
			t.startMessage("", 0, "assistant")
		}
	case "text_delta":
		if u.Event.Delta != "" {
			emit(Event{Type: TypeAssistantDelta, Text: u.Event.Delta, StreamID: t.streamID("text", u.Event.ContentIndex)})
		}
	case "thinking_delta":
		if u.Event.Delta != "" {
			emit(Event{Type: TypeThinkingDelta, Text: u.Event.Delta, StreamID: t.streamID("thinking", u.Event.ContentIndex)})
		}
	}
}

// message handles a finished message. The user's own messages are recorded by whoever
// sent them, and system messages carry the prompt and tools, so neither is an event.
func (t *piTurn) message(raw json.RawMessage, emit func(Event)) {
	var m struct {
		Role         string          `json:"role"`
		Content      json.RawMessage `json:"content"`
		Provider     string          `json:"provider"`
		Model        string          `json:"model"`
		StopReason   string          `json:"stopReason"`
		ErrorMessage string          `json:"errorMessage"`
	}
	if json.Unmarshal(raw, &m) != nil || m.Role != "assistant" {
		return
	}
	var text []string
	for index, block := range piBlocks(m.Content) {
		switch block.Type {
		case "thinking":
			if strings.TrimSpace(block.Thinking) != "" {
				emit(Event{Type: TypeThinking, Text: block.Thinking, StreamID: t.streamID("thinking", index)})
			}
		case "text":
			text = append(text, block.Text)
		}
	}
	joined := strings.Join(text, "")
	if strings.TrimSpace(joined) != "" {
		// Every text block's deltas share one ID, and this joined event replaces them.
		emit(Event{Type: TypeAssistant, Text: joined, StreamID: t.streamID("text", 0)})
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if m.Model != "" {
		t.model = piModelName(m.Provider, m.Model)
	}
	if m.StopReason == "error" || m.StopReason == "aborted" {
		t.failure = m.ErrorMessage
		if t.failure == "" {
			t.failure = "pi turn " + m.StopReason
		}
		return
	}
	t.failure = ""
	if strings.TrimSpace(joined) != "" {
		t.reply = joined
	}
}

func piModelName(provider, model string) string {
	if provider == "" {
		return model
	}
	return provider + "/" + model
}

// outcome is nil only for a turn that settled without an error.
func (t *piTurn) outcome(procErr error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case !t.settled:
		return firstErr(procErr, errors.New("pi exited before the turn settled"))
	case t.aborted:
		return errors.New("pi turn aborted")
	case t.failure != "":
		return errors.New(t.failure)
	}
	return nil
}

func (d piDriver) Start(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	req, err := checkRequest(d, d.Capabilities(), req)
	if err != nil {
		return nil, err
	}
	if req, err = resolveBin(d, req); err != nil {
		return nil, err
	}
	images, err := piImages(req.Images)
	if err != nil {
		return nil, err
	}
	sink = sink.withDefaults()
	gate := &outputGate{}
	var held *piHeld
	if req.Hold {
		sink = gate.wrap(sink)
		held = newPiHeld()
	}
	t := &piTurn{held: held, sink: sink, native: req.Resume, deltas: req.Deltas, done: make(chan struct{})}
	if req.Fork {
		// Resume names the source here. The fork's own ID comes from get_state.
		t.native = ""
	}
	args := []string{"--mode", "rpc"}
	switch {
	case req.Fork:
		args = append(args, "--fork", req.Resume)
	case req.Resume != "":
		args = append(args, "--session", req.Resume)
	}
	if req.Name != "" && (req.Resume == "" || req.Fork) {
		// pi keeps the display name as a session_info entry in the session file.
		args = append(args, "--name", req.Name)
	}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.Effort != "" {
		args = append(args, "--thinking", req.Effort)
	}
	if req.SystemPrompt != "" {
		args = append(args, "--system-prompt", req.SystemPrompt)
	}
	if extra := joinInstructions(req.WorkspaceRules, req.RuntimeContext); extra != "" {
		args = append(args, "--append-system-prompt", extra)
	}
	if req.NoTools {
		// A judgment reads messages and answers. Nothing else may load, and its sessions
		// stay apart from the ones the agent works in.
		args = append(args, "--no-tools", "--no-extensions", "--no-skills", "--no-prompt-templates", "--no-context-files", "--no-themes", "--offline", "--no-approve", "--session-dir", filepath.Join(req.CWD, "pi-sessions"))
	}
	// A tool-less turn loads no extensions on purpose. A taken-over turn started with
	// its own arguments, so a new one here would never be read.
	cleanupExtension := func() {}
	if req.ToolTimeout > 0 && !req.NoTools && req.Adopt == nil {
		extension, err := preparePiBashTimeoutExtension(int(req.ToolTimeout / time.Second))
		if err != nil {
			return nil, fmt.Errorf("pi bash timeout extension: %w", err)
		}
		args = append(args, "--extension", extension)
		cleanupExtension = func() { _ = os.Remove(extension) }
	}
	rpc, err := startRPC(ctx, "pi", piCodec, req, sink, args, rpcHandlers{
		notify: func(_ string, _, raw json.RawMessage) {
			if held != nil {
				held.observe(raw)
			}
			t.handle(raw)
		},
		// Only an extension's dialog gets here, and nobody is there to answer it.
		request: func(method string) {
			deliver(sink, Event{Type: TypeNotice, Text: "pi unhandled extension request: " + method}, nil)
		},
	})
	if err != nil {
		cleanupExtension()
		return nil, err
	}
	p := rpc.proc
	if held != nil {
		held.rpc, held.closeFn = rpc, closeHeld(rpc.stdin, p)
	}
	if req.Adopt == nil {
		if err = t.begin(ctx, rpc, req, images); err != nil {
			p.kill()
			<-p.done
			_ = rpc.stdin.Close()
			cleanupExtension()
			return nil, err
		}
	} else if req.Fork {
		t.adoptForkID(ctx, rpc)
	}
	done := make(chan Result, 1)
	go func() {
		select {
		case <-t.done:
			if held != nil {
				gate.close()
				cleanupExtension()
				done <- t.result(req, nil)
				return
			}
			// Attached, this EOF asks pi to exit. With a FIFO it changes nothing.
			_ = rpc.stdin.Close()
			select {
			case <-p.done:
			case <-time.After(finishGrace):
				p.terminate()
				<-p.done
			}
		case <-p.done:
		}
		_ = rpc.stdin.Close()
		cleanupExtension()
		done <- t.result(req, p.err)
	}()
	steer := func(steerCtx context.Context, text string) error {
		t.mu.Lock()
		running := t.running && !t.settled
		if running {
			t.inflight++
		}
		t.mu.Unlock()
		// A worker taking over learns that a run is active from the replay. Until then
		// the input is queued instead of being sent to a pi that may be idle.
		if !running {
			return errors.New("pi has no active run")
		}
		if held != nil {
			held.markSteered()
		}
		err := rpc.call(steerCtx, "steer", map[string]any{"message": text}, nil)
		// The run may have settled meanwhile. Closing before this answer could lose input
		// the caller is about to be told was taken.
		t.mu.Lock()
		t.inflight--
		ready := t.settled && t.inflight == 0
		t.mu.Unlock()
		if ready {
			t.finish()
		}
		return err
	}
	turn := &Turn{Steer: steer, Done: done}
	if held != nil {
		turn.Held = held
	}
	return turn, nil
}

func (t *piTurn) result(req Request, procErr error) Result {
	err := t.outcome(procErr)
	t.mu.Lock()
	defer t.mu.Unlock()
	result := Result{Err: err, NativeID: t.native, Model: t.model, Effort: req.Effort}
	if err == nil {
		result.Output = t.reply
	}
	return result
}

// begin reads the session ID and sends the prompt. Cold startup is bounded; a caller's
// cancellation still ends it sooner.
// adoptForkID asks for the ID of a fork whose first worker died before saving it. Without
// it the next turn would branch from the source again and lose this turn. Failing here
// must not end a turn that is running well, so that is the worst it costs.
func (t *piTurn) adoptForkID(ctx context.Context, rpc *rpcConn) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var state struct {
		SessionID string `json:"sessionId"`
	}
	if err := rpc.call(ctx, "get_state", nil, &state); err != nil || state.SessionID == "" {
		return
	}
	t.mu.Lock()
	t.native = state.SessionID
	t.mu.Unlock()
	t.sink.NativeID(state.SessionID)
}

func (t *piTurn) begin(ctx context.Context, rpc *rpcConn, req Request, images []map[string]string) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var state struct {
		SessionID string `json:"sessionId"`
		Model     struct {
			ID            string `json:"id"`
			Provider      string `json:"provider"`
			ContextWindow int    `json:"contextWindow"`
		} `json:"model"`
	}
	if err := rpc.call(ctx, "get_state", nil, &state); err != nil {
		// Only this exact refusal proves the ID is unusable. Other failures leave it valid.
		if req.Resume != "" && !req.Fork && strings.Contains(err.Error(), "No session found matching") {
			err = sessionInvalid{err}
		}
		return fmt.Errorf("pi get_state: %w", err)
	}
	t.mu.Lock()
	if state.SessionID != "" {
		t.native = state.SessionID
	}
	if state.Model.ID != "" {
		t.model = piModelName(state.Model.Provider, state.Model.ID)
	}
	native := t.native
	t.mu.Unlock()
	if t.held != nil {
		// Maintenance must reach the session the host asked for, so this refuses before
		// the user's turn starts.
		if state.SessionID == "" || (req.Resume != "" && req.Resume != state.SessionID) {
			return errors.New("pi native session identity mismatch; user turn not started")
		}
		t.held.setSession(state.SessionID, state.Model.ID, state.Model.ContextWindow)
	}
	if native != "" {
		t.sink.NativeID(native)
	}
	params := map[string]any{"message": req.Prompt}
	if len(images) > 0 {
		params["images"] = images
	}
	var prompted struct {
		Disposition string `json:"disposition"`
	}
	if err := rpc.call(ctx, "prompt", params, &prompted); err != nil {
		return fmt.Errorf("pi prompt: %w", err)
	}
	if prompted.Disposition == "handled" {
		// An extension consumed the prompt, so no run starts and nothing will settle.
		t.mu.Lock()
		t.settled = true
		t.mu.Unlock()
		t.finish()
	}
	return nil
}

// piCodec is pi's RPC: a command is {"id","type",...fields} and its answer is a
// "response" record. Every other record is an event.
var piCodec = rpcCodec{
	request: func(id int64, method string, params any) any {
		command := map[string]any{}
		if fields, ok := params.(map[string]any); ok {
			for key, value := range fields {
				command[key] = value
			}
		}
		command["id"], command["type"] = strconv.FormatInt(id, 10), method
		return command
	},
	notice: func(method string, params any) any { return map[string]any{"type": method} },
	parse: func(line []byte) rpcIncoming {
		var env struct {
			ID      string          `json:"id"`
			Type    string          `json:"type"`
			Method  string          `json:"method"`
			Success bool            `json:"success"`
			Error   string          `json:"error"`
			Data    json.RawMessage `json:"data"`
		}
		if json.Unmarshal(line, &env) != nil {
			return rpcIncoming{}
		}
		switch env.Type {
		case "response":
			id, err := strconv.ParseInt(env.ID, 10, 64)
			if err != nil {
				return rpcIncoming{}
			}
			in := rpcIncoming{kind: rpcReply, callID: id, result: env.Data}
			if !env.Success {
				in.err = &rpcError{Message: env.Error}
			}
			return in
		case "extension_ui_request":
			switch env.Method {
			case "select", "confirm", "input", "editor":
				id, _ := json.Marshal(env.ID)
				return rpcIncoming{kind: rpcRequest, id: id, method: env.Method}
			}
			return rpcIncoming{}
		}
		return rpcIncoming{kind: rpcNotify, method: env.Type}
	},
	refuse: func(id json.RawMessage) any {
		return map[string]any{"type": "extension_ui_response", "id": id, "cancelled": true}
	},
}

// piImages reads image files into the form pi's prompt takes.
func piImages(paths []string) ([]map[string]string, error) {
	types := map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp"}
	var images []map[string]string
	for _, path := range paths {
		mime := types[strings.ToLower(filepath.Ext(path))]
		if mime == "" {
			return nil, fmt.Errorf("%w: pi does not support image type %s", ErrUnsupported, path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		images = append(images, map[string]string{"type": "image", "data": base64.StdEncoding.EncodeToString(data), "mimeType": mime})
	}
	return images, nil
}

// Compact opens the session in RPC mode and sends the compact command. The end of the
// compaction is the compaction_end event, not the command's response, so a worker that
// takes over a compaction in progress sees it in the replayed output.
func (d piDriver) Compact(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	req, err := checkCompact(d, req)
	if err != nil {
		return nil, err
	}
	if req, err = resolveBin(d, req); err != nil {
		return nil, err
	}
	sink = sink.withDefaults()
	c := &piCompaction{sink: sink, done: make(chan struct{})}
	args := []string{"--mode", "rpc", "--session", req.Resume}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	rpc, err := startRPC(ctx, "pi", piCodec, req, sink, args, rpcHandlers{
		notify:  func(_ string, _, raw json.RawMessage) { c.handle(raw) },
		request: func(string) {},
	})
	if err != nil {
		return nil, err
	}
	p := rpc.proc
	if req.Adopt == nil {
		startCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		if err = rpc.call(startCtx, "get_state", nil, nil); err != nil {
			p.kill()
			<-p.done
			_ = rpc.stdin.Close()
			if strings.Contains(err.Error(), "No session found matching") {
				err = sessionInvalid{err}
			}
			return nil, fmt.Errorf("pi get_state: %w", err)
		}
		sink.NativeID(req.Resume)
		go func() {
			// The response ends the compaction, or refuses it, as a session with
			// nothing to compact does. compaction_end says the same.
			var done piCompacted
			if err := rpc.call(ctx, "compact", nil, &done); err != nil {
				c.finish(err)
				return
			}
			c.complete(done, nil)
		}()
	}
	done := make(chan Result, 1)
	go func() {
		select {
		case <-c.done:
			_ = rpc.stdin.Close()
			select {
			case <-p.done:
			case <-time.After(finishGrace):
				p.terminate()
				<-p.done
			}
		case <-p.done:
		}
		_ = rpc.stdin.Close()
		done <- c.result(req, p.err)
	}()
	return &Turn{Done: done}, nil
}

// piCompaction follows one compaction.
type piCompaction struct {
	sink     Sink
	mu       sync.Mutex
	finished bool
	err      error
	done     chan struct{}
}

func (c *piCompaction) handle(raw json.RawMessage) {
	var e struct {
		Type    string       `json:"type"`
		Aborted bool         `json:"aborted"`
		Error   string       `json:"errorMessage"`
		Result  *piCompacted `json:"result"`
	}
	if json.Unmarshal(raw, &e) != nil || e.Type != "compaction_end" {
		return
	}
	switch {
	case e.Result != nil:
		c.complete(*e.Result, raw)
	case e.Aborted:
		c.finish(errors.New("pi compaction aborted"))
	default:
		c.finish(errors.New(firstNonEmpty(e.Error, "pi compaction failed")))
	}
}

// piCompacted is the outcome of a compaction, in the response and in compaction_end.
type piCompacted struct {
	Before int `json:"tokensBefore"`
	After  int `json:"estimatedTokensAfter"`
}

// complete reports a compaction once, whichever of the response and the event comes first.
func (c *piCompaction) complete(done piCompacted, raw json.RawMessage) {
	if !c.claim(nil) {
		return
	}
	if raw == nil {
		raw, _ = json.Marshal(done)
	}
	deliver(c.sink, Event{Type: TypeNotice, Kind: NoticeCompact, Text: fmt.Sprintf("compacted: %d → ~%d tokens", done.Before, done.After)}, raw)
	close(c.done)
}

func (c *piCompaction) finish(err error) {
	if c.claim(err) {
		close(c.done)
	}
}

// claim records the outcome, and reports whether this call was the first to.
func (c *piCompaction) claim(err error) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.finished {
		return false
	}
	c.finished, c.err = true, err
	return true
}

func (c *piCompaction) result(req Request, procErr error) Result {
	c.mu.Lock()
	defer c.mu.Unlock()
	err := c.err
	if !c.finished {
		err = firstErr(procErr, errors.New("pi exited before the compaction ended"))
	}
	return Result{Err: err, NativeID: req.Resume, Effort: req.Effort}
}

// SkillDirs implements SkillLister.
func (piDriver) SkillDirs(home string) []string {
	return []string{filepath.Join(home, ".pi", "skills"), filepath.Join(home, ".pi", "agent", "skills")}
}

// ProjectSkillDirs implements ProjectSkillLister.
func (piDriver) ProjectSkillDirs(cwd string) []string {
	return []string{filepath.Join(cwd, ".pi", "skills")}
}
