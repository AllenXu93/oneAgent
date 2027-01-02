package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/engine/driver/codex"
	"github.com/AllenXu93/oneAgent/engine/driver/message"
	"github.com/AllenXu93/oneAgent/internal/testwait"
)

const (
	// adoptWait bounds how long a taken-over server may go without showing a turn.
	// The earlier worker may have died before it sent turn/start.
	adoptWait = 10 * time.Second
	// finishGrace lets the server flush its thread after the turn completes.
	finishGrace = time.Second
	// A replacement worker can recognize the fork reply before the new ID
	// has reached the session metadata.
	codexForkRequestID = 1 << 32
)

func init() { Register(codexDriver{}) }

const (
	CodexStandard        = "default"
	CodexFast            = "priority"
	codexTurnTierVersion = "0.151.0"
)

// codex app-server is the only Codex CLI transport with same-turn input (turn/steer).
// One process lives for one turn; the thread ID carries the conversation between
// turns. Adapted from Senate daemon/engine/codex_appserver.go.
type codexDriver struct{}

func (codexDriver) MessageCodec() message.Codec { return codex.Messages() }

func (codexDriver) ID() string          { return "codex" }
func (codexDriver) DisplayName() string { return "Codex CLI" }
func (codexDriver) Command() string     { return "codex" }

func (codexDriver) Capabilities() Capabilities {
	return Capabilities{
		PromptSuggestions: true,

		Steer:        SteerNative,
		SteerImages:  true,
		SystemPrompt: true,
		NoTools:      true,
		Images:       true,
		Fork:         true,
		ForkAt:       true,
		Efforts:      []string{"low", "medium", "high", "xhigh"},
		ModelSwitch:  true,
		Compact:      true,
		Deltas:       true,
		// Codex starts slower than the other CLIs; Senate used 45s for its routing check.
		FirstReplySeconds: 45,
		Priority:          2,
	}
}

// Models asks `codex debug models`, which refreshes from the network, and falls back to
// the catalog bundled with the binary when that fails.
func (codexDriver) Models(ctx context.Context, bin string, env []string) Catalog {
	data, err := runCatalog(ctx, bin, env, "debug", "models")
	if err != nil {
		if data, err = runCatalog(ctx, bin, env, "debug", "models", "--bundled"); err != nil {
			return unavailable
		}
	}
	var list struct {
		Models []struct {
			Slug       string `json:"slug"`
			Name       string `json:"display_name"`
			Visibility string `json:"visibility"`
			Levels     []struct {
				Effort string `json:"effort"`
			} `json:"supported_reasoning_levels"`
			Modalities   []string `json:"input_modalities"`
			ServiceTiers []struct {
				ID string `json:"id"`
			} `json:"service_tiers"`
			AdditionalSpeedTiers []string `json:"additional_speed_tiers"`
		} `json:"models"`
	}
	if json.Unmarshal(data, &list) != nil {
		return unavailable
	}
	supportsTurnTier := versionAtLeast(cliVersion(bin, env), codexTurnTierVersion)
	catalog := Catalog{Source: "cli"}
	for _, m := range list.Models {
		if m.Slug == "" || m.Visibility == "hide" {
			continue
		}
		var levels []string
		for _, level := range m.Levels {
			levels = append(levels, level.Effort)
		}
		reasoning := ReasoningUnsupported
		if len(levels) > 0 {
			reasoning = ReasoningSupported
		}
		fast := slices.Contains(m.AdditionalSpeedTiers, "fast")
		for _, tier := range m.ServiceTiers {
			fast = fast || tier.ID == CodexFast
		}
		catalog.Models = append(catalog.Models, Model{
			ID: m.Slug, Name: m.Name, Efforts: onScale(levels), Reasoning: reasoning,
			Images: slices.Contains(m.Modalities, "image"), Fast: supportsTurnTier && fast,
		})
	}
	if len(catalog.Models) == 0 {
		return unavailable
	}
	if slices.ContainsFunc(catalog.Models, func(model Model) bool { return model.Fast }) {
		catalog.Default = probeCodexDefaultModel(ctx, bin, env)
	}
	return catalog
}

func probeCodexDefaultModel(ctx context.Context, bin string, env []string) string {
	ctx, cancel := context.WithTimeout(ctx, versionWait)
	defer cancel()
	rpc, err := startRPC(ctx, "codex app-server", jsonRPC, Request{Bin: bin, Env: env}, Sink{}.withDefaults(),
		[]string{"app-server", "--listen", "stdio://"}, rpcHandlers{
			notify:  func(string, json.RawMessage, json.RawMessage) {},
			request: func(string) {},
		})
	if err != nil {
		return ""
	}
	defer closeHeld(rpc.stdin, rpc.proc)()
	if err := initializeCodex(ctx, rpc, false); err != nil {
		return ""
	}
	model, _ := codexDefaultModel(ctx, rpc)
	return model
}

func (codexDriver) Sessions() SessionFiles { return codexSessions{titles: new(sync.Map)} }

// AttachArgs resumes the thread in Codex's interactive program.
func (codexDriver) AttachArgs(_ context.Context, _, id string) ([]string, error) {
	return []string{"resume", id}, nil
}

// Usage asks a short-lived app-server for the account's rate limits. The primary and
// secondary windows are the short and the long one.
func (codexDriver) Usage(ctx context.Context, bin string, env []string) (Usage, error) {
	if bin == "" {
		return Usage{}, exec.ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, usageWait)
	defer cancel()
	rpc, err := startRPC(ctx, "codex app-server", jsonRPC, Request{Bin: bin, Env: env}, Sink{}.withDefaults(), []string{"app-server", "--listen", "stdio://"}, rpcHandlers{
		notify:  func(string, json.RawMessage, json.RawMessage) {},
		request: func(string) {},
	})
	if err != nil {
		return Usage{}, err
	}
	defer func() {
		cancel()
		<-rpc.proc.done
		_ = rpc.stdin.Close()
	}()
	if err = rpc.call(ctx, "initialize", map[string]any{"clientInfo": map[string]any{"name": "oneagent", "version": "1"}}, nil); err != nil {
		return Usage{}, fmt.Errorf("codex app-server initialize: %w", err)
	}
	if err = rpc.notify("initialized", map[string]any{}); err != nil {
		return Usage{}, err
	}
	var raw json.RawMessage
	if err = rpc.call(ctx, "account/rateLimits/read", nil, &raw); err != nil {
		return Usage{}, fmt.Errorf("codex account/rateLimits/read: %w", err)
	}
	var answer struct {
		RateLimits struct {
			PlanType  string       `json:"planType"`
			Primary   *codexWindow `json:"primary"`
			Secondary *codexWindow `json:"secondary"`
		} `json:"rateLimits"`
	}
	if err = json.Unmarshal(raw, &answer); err != nil {
		return Usage{}, fmt.Errorf("codex account/rateLimits/read: %w", err)
	}
	usage := Usage{Plan: answer.RateLimits.PlanType, Windows: []UsageWindow{}, Raw: string(raw)}
	for _, w := range []struct {
		name   string
		window *codexWindow
	}{{"primary", answer.RateLimits.Primary}, {"secondary", answer.RateLimits.Secondary}} {
		if w.window == nil {
			continue
		}
		name := w.name
		switch w.window.DurationMins {
		case 300:
			name = "Five Hour Limit"
		case 10080:
			name = "Weekly Limit"
		}
		window := UsageWindow{Name: name, UsedPercent: w.window.UsedPercent}
		if w.window.ResetsAt != nil {
			window.ResetsAt = time.Unix(*w.window.ResetsAt, 0).UTC()
		}
		usage.Windows = append(usage.Windows, window)
	}
	return usage, nil
}

type codexWindow struct {
	UsedPercent  float64 `json:"usedPercent"`
	DurationMins int     `json:"windowDurationMins"`
	ResetsAt     *int64  `json:"resetsAt"`
}

// codexTurn holds the state of one turn. Notifications can race ahead of the
// turn/start response, so they wait in queued until turnID is known.
type codexTurn struct {
	sink       Sink
	adopting   bool
	compact    bool       // the turn is a compaction, which thread/compact/start begins
	held       *codexHeld // set when the turn is held open
	mu         sync.Mutex
	threadID   string
	forkSource string
	turnID     string
	ready      bool
	queued     []codexNotification
	status     string
	failure    string
	reply      string // the last agent message
	model      string
	started    chan struct{}
	done       chan struct{}
	doneOnce   sync.Once
	// deltas asks the app-server's delta notifications through; without it the host
	// only sees each item whole.
	deltas bool
}

type codexNotification struct {
	method string
	params json.RawMessage
	raw    json.RawMessage
}

func (t *codexTurn) notify(n codexNotification) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.ready && t.adopting {
		// No turn/start response to wait for: the replayed turn/started names the
		// turn. One server runs one turn, and child threads have other thread IDs.
		var p struct {
			ThreadID string `json:"threadId"`
			Turn     struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if n.method == "turn/started" && json.Unmarshal(n.params, &p) == nil && p.ThreadID == t.threadID {
			t.setTurnLocked(p.Turn.ID)
			t.handle(n)
		}
		return
	}
	if !t.ready {
		t.queued = append(t.queued, n)
		return
	}
	t.handle(n)
}

func (t *codexTurn) setTurn(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.setTurnLocked(id)
}

func (t *codexTurn) setTurnLocked(id string) {
	t.turnID = id
	t.ready = true
	close(t.started)
	if t.held != nil {
		t.held.setMainTurn(t.threadID, id)
	}
	for _, n := range t.queued {
		t.handle(n)
	}
	t.queued = nil
}

// handle is called with t.mu held. The connection also carries child-thread
// notifications; only this thread and turn belong to the transcript.
func (t *codexTurn) handle(n codexNotification) {
	var p struct {
		ThreadID   string            `json:"threadId"`
		TurnID     string            `json:"turnId"`
		TokenUsage codexContextUsage `json:"tokenUsage"`
		// Delta notifications name their item and the text they add.
		ItemID string `json:"itemId"`
		Delta  string `json:"delta"`
		Item   struct {
			ID               string          `json:"id"`
			Type             string          `json:"type"`
			Text             string          `json:"text"`
			Phase            string          `json:"phase"`
			Summary          []string        `json:"summary"`
			Command          string          `json:"command"`
			AggregatedOutput string          `json:"aggregatedOutput"`
			Status           string          `json:"status"`
			ExitCode         *int            `json:"exitCode"`
			Changes          json.RawMessage `json:"changes"`
			Arguments        json.RawMessage `json:"arguments"`
			Result           json.RawMessage `json:"result"`
			ContentItems     json.RawMessage `json:"contentItems"`
			SavedPath        string          `json:"savedPath"`
			Tool             string          `json:"tool"`
			Server           string          `json:"server"`
			Namespace        string          `json:"namespace"`
			Success          *bool           `json:"success"`
		} `json:"item"`
		Turn struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		} `json:"turn"`
	}
	if json.Unmarshal(n.params, &p) != nil {
		return
	}
	if t.held != nil {
		t.held.observe(n.method, n.params)
	}
	turn := p.TurnID
	if n.method == "turn/started" || n.method == "turn/completed" {
		turn = p.Turn.ID
	}
	if p.ThreadID != t.threadID || turn != t.turnID {
		return
	}
	// Keep a connector's namespace, even when several servers expose
	// the same tool name. This is also the form used by native MCP calls.
	if p.Item.Type == "mcpToolCall" && p.Item.Server != "" && p.Item.Tool != "" && !strings.HasPrefix(p.Item.Tool, "mcp__") {
		p.Item.Tool = "mcp__" + p.Item.Server + "__" + p.Item.Tool
	}
	switch n.method {
	case "thread/tokenUsage/updated":
		if u := p.TokenUsage; u.valid() {
			t.emit(n, ContextSnapshot{Tokens: int64(u.Last.TotalTokens), Window: int64(u.ModelContextWindow)}.event())
		}
	case "item/agentMessage/delta":
		if t.deltas && p.Delta != "" {
			t.emit(n, Event{Type: TypeAssistantDelta, Text: p.Delta, StreamID: codexStream(p.ItemID)})
		}
	case "item/reasoning/summaryTextDelta":
		// Only the summary is forwarded, because item/completed reports the summary:
		// forwarding textDelta as well would leave deltas the complete event does not
		// replace.
		if t.deltas && p.Delta != "" {
			t.emit(n, Event{Type: TypeThinkingDelta, Text: p.Delta, StreamID: codexStream(p.ItemID)})
		}
	case "item/started":
		switch p.Item.Type {
		case "mcpToolCall", "dynamicToolCall":
			event := toolUseFor(codexDriver{}, p.Item.Tool, p.Item.ID, p.Item.Arguments)
			namespace := p.Item.Server
			if namespace == "" {
				namespace = p.Item.Namespace
			}
			if title, ok := codex.ComputerActivity(namespace, p.Item.Tool, event.Input); ok {
				event.Kind, event.Summary = ToolKindComputer, title
			}
			t.emit(n, event)
		}
		if p.Item.Type == "commandExecution" {
			input, _ := json.Marshal(map[string]string{"command": p.Item.Command})
			t.emit(n, toolUseFor(codexDriver{}, codexShellTool, p.Item.ID, input))
		}
	case "item/completed":
		switch p.Item.Type {
		case "agentMessage":
			if strings.TrimSpace(p.Item.Text) != "" {
				if title, ok := codex.BrowserCompletion(p.Item.Text); ok {
					t.emit(n, Event{Type: TypeNotice, Kind: NoticeComputerComplete, Text: title, StreamID: codexStream(p.Item.ID)})
					break
				}
				t.reply = p.Item.Text
				event := Event{Type: TypeAssistant, Text: p.Item.Text, StreamID: codexStream(p.Item.ID)}
				if p.Item.Phase == "final_answer" {
					event.NativeMessageID = CodexForkPoint(t.turnID)
				}
				t.emit(n, event)
			}
		case "reasoning":
			if len(p.Item.Summary) > 0 {
				t.emit(n, Event{Type: TypeThinking, Text: strings.Join(p.Item.Summary, "\n"), StreamID: codexStream(p.Item.ID)})
			}
		case "commandExecution":
			failed := p.Item.Status == "failed" || (p.Item.ExitCode != nil && *p.Item.ExitCode != 0)
			t.emit(n, Event{Type: TypeToolResult, Tool: codexShellTool, CallID: p.Item.ID, Output: p.Item.AggregatedOutput, IsError: failed})
		case "fileChange":
			// Completed carries the final paths, which may have been absent at start.
			input, _ := json.Marshal(map[string]json.RawMessage{"changes": p.Item.Changes})
			t.emit(n, toolUseFor(codexDriver{}, "apply_patch", p.Item.ID, input))
			t.emit(n, Event{Type: TypeToolResult, Tool: "apply_patch", CallID: p.Item.ID, IsError: p.Item.Status == "failed"})
		case "mcpToolCall", "dynamicToolCall":
			output := p.Item.Result
			if len(p.Item.ContentItems) > 0 && string(p.Item.ContentItems) != "null" {
				output = p.Item.ContentItems
			}
			t.emit(n, Event{Type: TypeToolResult, Tool: p.Item.Tool, CallID: p.Item.ID, Output: flexibleText(output), IsError: p.Item.Status == "failed" || (p.Item.Success != nil && !*p.Item.Success)})
		case "imageGeneration":
			if p.Item.Status == "failed" {
				t.emit(n, Event{Type: TypeNotice, Text: "图片生成失败"})
			} else if text := codexGeneratedImage(p.Item.Result, p.Item.SavedPath); text != "" {
				t.emit(n, Event{Type: TypeAssistant, Text: text, StreamID: codexStream(p.Item.ID)})
			}
		case "userMessage":
		case "contextCompaction":
			t.emit(n, Event{Type: TypeNotice, Kind: NoticeCompact, Text: "context compacted"})
		default:
			t.emit(n, Event{Type: TypeNotice, Text: "codex " + p.Item.Type})
		}
	case "turn/completed":
		t.status = p.Turn.Status
		if p.Turn.Error != nil {
			t.failure = p.Turn.Error.Message
		}
		t.doneOnce.Do(func() { close(t.done) })
	}
}

// codexShellTool is the name a command item gets in the live transcript. Codex calls
// the item type commandExecution, but its own rollout transcript names the tool
// shell/exec_command; using that name keeps live and collected events consistent.
const codexShellTool = "shell"

const codexImageExtension = "image_gen.generation"

// The desktop CLI embeds a PNG in its generation event. Keeping its bytes in
// the attachment cache also works after Codex moves or removes the original.
func codexGeneratedImage(raw json.RawMessage, savedPath string) string {
	var result string
	_ = json.Unmarshal(raw, &result)
	if result != "" {
		if !strings.HasPrefix(result, "data:image/") {
			result = "data:image/png;base64," + result
		}
		if path, err := SaveImageDataURI(result); err == nil {
			return imageMarkdown(path)
		}
	}
	if savedPath != "" {
		return imageMarkdown(savedPath)
	}
	return ""
}

// codexStream is the StreamID of one item's deltas and its completed event.
func codexStream(itemID string) string {
	if itemID == "" {
		return ""
	}
	return "codex:" + itemID
}

func (t *codexTurn) emit(n codexNotification, event Event) {
	deliver(t.sink, event, n.raw)
}

func (t *codexTurn) outcome(procErr error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch t.status {
	case "":
		if procErr != nil {
			return procErr
		}
		return errors.New("codex app-server closed before turn completion")
	case "failed":
		if t.failure != "" {
			return errors.New(t.failure)
		}
		return errors.New("codex turn failed")
	case "interrupted", "cancelled":
		return interrupted("codex turn " + t.status)
	}
	return nil
}

func (d codexDriver) Start(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	req.Hold = req.Hold || req.PromptSuggestions
	req, err := checkRequest(d, d.Capabilities(), req)
	if err != nil {
		return nil, err
	}
	if req, err = resolveBin(d, req); err != nil {
		return nil, err
	}
	if req.ServiceTier != "" && !versionAtLeast(cliVersion(req.Bin, req.Env), codexTurnTierVersion) {
		return nil, fmt.Errorf("%w: choosing a speed for one turn requires Codex CLI %s or later", ErrUnsupported, codexTurnTierVersion)
	}
	if req.Fork {
		if req.ForkAt != "" {
			if _, ok := ParseCodexForkPoint(req.ForkAt); !ok {
				return nil, errors.New("codex fork requires a codex-turn:<UUID> fork point")
			}
		}
		if !versionAtLeast(cliVersion(req.Bin, req.Env), "0.170.0") {
			return nil, errors.New("codex fork requires Codex CLI 0.170.0 or newer (could not verify a supported version)")
		}
	}
	return startCodex(ctx, req, sink, nil, false)
}

// Compact resumes the thread and starts a compaction, which Codex runs as a turn of its
// own. The server does not report token counts for it.
func (d codexDriver) Compact(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	req, err := checkCompact(d, req)
	if err != nil {
		return nil, err
	}
	if req, err = resolveBin(d, req); err != nil {
		return nil, err
	}
	return startCodex(ctx, req, sink, nil, true)
}

// startCodex runs a turn. probeArgs is set only by the tool-less capability probe,
// which must not start another probe. A compaction has no turn ID until the server
// announces the turn, so it reads it from turn/started like a turn that is taken over.
func startCodex(ctx context.Context, req Request, sink Sink, probeArgs []string, compact bool) (*Turn, error) {
	sink = sink.withDefaults()
	gate := &outputGate{}
	var held *codexHeld
	if req.Hold {
		sink = gate.wrap(sink)
		held = newCodexHeld()
	}
	t := &codexTurn{held: held, sink: sink, adopting: req.Adopt != nil || compact, compact: compact, deltas: req.Deltas, threadID: req.Resume, started: make(chan struct{}), done: make(chan struct{})}
	if req.Fork {
		t.threadID, t.forkSource = "", req.Resume
	}
	args := []string{"app-server", "--listen", "stdio://"}
	var models map[string]bool
	cleanup := func() {}
	if req.NoTools && req.Adopt == nil {
		noTools, err := prepareCodexNoTools(ctx, req, probeArgs == nil)
		if err != nil {
			return nil, err
		}
		args = slices.Concat(probeArgs, noTools.args, args)
		models, cleanup = noTools.models, noTools.cleanup
	}
	actions := &codexActions{
		turnActions: newTurnActions(req, sink),
		owns: func(thread, turn string) bool {
			t.mu.Lock()
			defer t.mu.Unlock()
			return thread != "" && thread == t.threadID && (turn == "" || t.turnID == "" || turn == t.turnID)
		},
	}
	var interactive func(rpcIncoming, func(any) error) bool
	if (req.Interactive || req.useNativePermissions()) && !compact && !req.NoTools {
		if req.Interactive {
			args = slices.Concat([]string{"--enable", "default_mode_request_user_input"}, args)
		}
		interactive = actions.request
	}
	rpc, err := startRPC(ctx, "codex app-server", jsonRPC, req, sink, args, rpcHandlers{
		reply:       t.adoptForkReply,
		interactive: interactive,
		notify: func(method string, params, raw json.RawMessage) {
			switch method {
			case "serverRequest/resolved":
				actions.answered(params)
			case "turn/started", "item/started", "item/completed", "turn/completed", "thread/tokenUsage/updated":
				t.notify(codexNotification{method, params, raw})
			}
		},
		// Unknown requests are answered with method-not-found.
		request: func(method string) {
			deliver(sink, Event{Type: TypeNotice, Text: "codex unhandled request: " + method}, nil)
		},
	})
	if err != nil {
		cleanup()
		return nil, err
	}
	p := rpc.proc
	if held != nil {
		held.rpc, held.closeFn = rpc, closeHeld(rpc.stdin, p)
	}
	if req.Adopt == nil {
		if err = t.begin(ctx, rpc, req, models); err != nil {
			p.kill()
			<-p.done
			_ = rpc.stdin.Close()
			cleanup()
			return nil, err
		}
	} else {
		go func() {
			select {
			case <-t.started:
			case <-p.done:
			case <-time.After(adoptWait):
				p.kill()
			}
		}()
	}
	done := make(chan Result, 1)
	go func() {
		defer actions.close()
		select {
		case <-t.done:
			if held != nil {
				gate.close()
				done <- t.result(req, nil)
				return
			}
			// Attached, this EOF asks the server to exit. With a FIFO it changes nothing.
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
		cleanup()
		done <- t.result(req, p.err)
	}()
	steer := func(steerCtx context.Context, text, clientID string, images []string) error {
		t.mu.Lock()
		thread, turn, finished := t.threadID, t.turnID, t.status != ""
		t.mu.Unlock()
		if finished {
			return rejectedSteer{errors.New("codex turn already finished")}
		}
		// A worker taking over learns the turn ID from the replay. Until then the input
		// is queued instead of being sent with no turn to apply to.
		if turn == "" {
			return rejectedSteer{errors.New("codex turn not ready")}
		}
		if held != nil {
			held.markSteered()
		}
		return steerRPCError(rpc.call(steerCtx, "turn/steer", map[string]any{
			"threadId": thread, "expectedTurnId": turn,
			"input": codexInput(text, images), "clientUserMessageId": clientID,
		}, nil))
	}
	turn := &Turn{Done: done}
	if !compact {
		turn.SteerWithID = func(ctx context.Context, text, id string) error { return steer(ctx, text, id, nil) }
		turn.Steer = func(ctx context.Context, text string) error { return steer(ctx, text, messageID(), nil) }
		turn.SteerImages = func(ctx context.Context, text string, images []string) error {
			return steer(ctx, text, messageID(), images)
		}
	}
	if interactive != nil {
		turn.ReplyAction = actions.reply
	}
	if held != nil {
		turn.Held = held
		turn.Suggestion = held
	}
	return turn, nil
}

// result reads the turn's terminal state. Output is the last agent message of a turn
// that completed, and nothing otherwise.
func (t *codexTurn) result(req Request, procErr error) Result {
	err := t.outcome(procErr)
	t.mu.Lock()
	defer t.mu.Unlock()
	result := Result{Err: err, NativeID: t.threadID, Model: t.model, Effort: req.Effort}
	if req.Fork && strings.EqualFold(strings.TrimSpace(result.NativeID), strings.TrimSpace(req.Resume)) {
		result.NativeID = ""
	}
	if err == nil {
		result.Output = t.reply
	}
	return result
}

func codexThreadParams(req Request, compact bool) map[string]any {
	if req.useNativePermissions() {
		return map[string]any{"cwd": req.CWD}
	}
	params := map[string]any{"cwd": req.CWD, "approvalPolicy": "never", "sandbox": "workspace-write"}
	if req.NoTools {
		params["sandbox"] = "read-only"
	} else if req.bypassPermissions() && !compact {
		params["sandbox"] = "danger-full-access"
	}
	if req.Interactive && !compact && !req.NoTools {
		params["approvalPolicy"], params["sandbox"] = "on-request", "workspace-write"
		params["approvalsReviewer"] = "user"
	}
	return params
}

// begin runs the handshake and starts the turn. Cold startup is bounded; a caller's
// cancellation still ends it sooner. noToolsModels is set for a tool-less turn.
func (t *codexTurn) begin(ctx context.Context, rpc *rpcConn, req Request, noToolsModels map[string]bool) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := initializeCodex(ctx, rpc, (req.Interactive || req.useNativePermissions() || req.PromptSuggestions) && !t.compact && !req.NoTools); err != nil {
		return err
	}
	params := codexThreadParams(req, t.compact)
	model := req.Model
	switch {
	case req.NoTools:
		var err error
		if model, err = codexNoToolsModel(ctx, rpc, model, noToolsModels); err != nil {
			return err
		}
		if req.SystemPrompt != "" {
			params["baseInstructions"] = req.SystemPrompt
		}
	}
	var sysPrompt string
	if !req.NoTools {
		sysPrompt = req.SystemPrompt
	}
	if instructions := joinInstructions(req.WorkspaceRules, req.RuntimeContext, sysPrompt); instructions != "" {
		params["developerInstructions"] = instructions
	}
	if model != "" {
		params["model"] = model
	}
	if req.Fork {
		params["threadId"] = req.Resume
		params["excludeTurns"] = true
		if req.ForkAt != "" {
			turnID, ok := ParseCodexForkPoint(req.ForkAt)
			if !ok {
				return errors.New("codex fork requires a codex-turn:<UUID> fork point")
			}
			params["lastTurnId"] = turnID
		}
		var forked codexForkResponse
		if err := rpc.callID(ctx, codexForkRequestID, "thread/fork", params, &forked); err != nil {
			return fmt.Errorf("codex app-server thread/fork (requires Codex CLI 0.170.0+): %w", err)
		}
		id, err := forked.newID(req.Resume)
		if err != nil {
			return err
		}
		t.mu.Lock()
		t.threadID, t.model = id, forked.Model
		t.mu.Unlock()
		t.sink.NativeID(id)
	} else if req.Resume == "" {
		var started struct {
			Model  string `json:"model"`
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		if err := rpc.call(ctx, "thread/start", params, &started); err != nil {
			return fmt.Errorf("codex app-server thread/start: %w", err)
		}
		t.mu.Lock()
		t.threadID, t.model = started.Thread.ID, started.Model
		t.mu.Unlock()
		t.sink.NativeID(started.Thread.ID)
	} else {
		var resumed struct {
			Model string `json:"model"`
		}
		params["threadId"] = req.Resume
		params["excludeTurns"] = true
		if err := rpc.call(ctx, "thread/resume", params, &resumed); err != nil {
			// Only this exact response proves the ID is unusable. Other RPC errors,
			// auth failures and timeouts leave it valid.
			var rpcErr *rpcError
			if errors.As(err, &rpcErr) && rpcErr.Code == -32600 {
				switch {
				case rpcErr.Message == "no rollout found for thread id "+req.Resume:
					err = sessionInvalid{err}
				case IsWriterConflict(rpcErr.Message):
					// The Codex app (or another CLI) owns the thread. The conversation
					// is not broken; this send just cannot start until it lets go.
					err = sessionBusy{err}
				}
			}
			return fmt.Errorf("codex app-server thread/resume: %w", err)
		}
		t.mu.Lock()
		t.model = resumed.Model
		t.mu.Unlock()
		t.sink.NativeID(req.Resume)
	}
	if t.compact {
		if err := rpc.call(ctx, "thread/compact/start", map[string]any{"threadId": req.Resume}, nil); err != nil {
			return fmt.Errorf("codex app-server thread/compact/start: %w", err)
		}
		return nil
	}
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	t.mu.Lock()
	thread := t.threadID
	t.mu.Unlock()
	turnParams := map[string]any{"threadId": thread, "input": codexInput(req.Prompt, req.Images), "cwd": req.CWD, "clientUserMessageId": messageID()}
	// Expanding workspace roots replaces the entire native sandbox. For
	// adopted sessions leave the existing roots and permission profile intact.
	if !req.useNativePermissions() && !req.bypassPermissions() && !t.compact && !req.NoTools && len(req.AdditionalDirs) > 0 {
		writableRoots := make([]string, 0, len(req.AdditionalDirs)+1)
		seen := map[string]bool{}
		addRoot := func(p string) {
			p = strings.TrimSpace(p)
			if p == "" || seen[p] {
				return
			}
			seen[p] = true
			writableRoots = append(writableRoots, p)
		}
		addRoot(req.CWD)
		for _, dir := range req.AdditionalDirs {
			addRoot(dir)
		}
		if len(writableRoots) > 0 {
			turnParams["sandboxPolicy"] = map[string]any{
				"type":          "workspaceWrite",
				"writableRoots": writableRoots,
			}
		}
	}
	if req.Effort != "" {
		turnParams["effort"] = req.Effort
	} else if req.NoTools {
		turnParams["effort"] = "low" // a tool-less turn is a short judgment
	}
	if req.ServiceTier != "" {
		turnParams["serviceTierForTurn"] = req.ServiceTier
	}
	if err := rpc.call(ctx, "turn/start", turnParams, &started); err != nil {
		return fmt.Errorf("codex app-server turn/start: %w", err)
	}
	t.setTurn(started.Turn.ID)
	return nil
}

func initializeCodex(ctx context.Context, rpc *rpcConn, experimental bool) error {
	init := map[string]any{"clientInfo": map[string]any{"name": "oneagent", "version": "1"}}
	if experimental {
		init["capabilities"] = map[string]any{"experimentalApi": true}
	}
	if err := rpc.call(ctx, "initialize", init, nil); err != nil {
		return fmt.Errorf("codex app-server initialize: %w", err)
	}
	return rpc.notify("initialized", map[string]any{})
}

func codexInput(text string, images []string) []map[string]any {
	input := []map[string]any{{"type": "text", "text": text}}
	for _, path := range images {
		input = append(input, map[string]any{"type": "localImage", "path": path})
	}
	return input
}

func messageID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "oneagent-" + hex.EncodeToString(b)
}

// SkillDirs implements SkillLister.
func (codexDriver) SkillDirs(home string) []string {
	return []string{filepath.Join(home, ".codex", "skills"), filepath.Join(home, ".agents", "skills")}
}

// ProjectSkillDirs implements ProjectSkillLister.
func (codexDriver) ProjectSkillDirs(cwd string) []string {
	return []string{filepath.Join(cwd, ".agents", "skills")}
}
