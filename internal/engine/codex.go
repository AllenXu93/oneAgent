//go:build darwin || linux

package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// codex app-server is the only Codex CLI transport with same-turn input (turn/steer).
// One process lives for one turn; the thread ID carries the conversation between
// turns. Adapted from Senate daemon/engine/codex_appserver.go.
type codexEngine struct{}

type codexRPC struct {
	proc    *proc
	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  atomic.Int64
	pending map[int64]chan rpcResponse
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("codex app-server rpc %d: %s", e.Code, e.Message)
}

type rpcResponse struct {
	result json.RawMessage
	err    error
}

func (r *codexRPC) send(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	_, err = r.proc.stdin.Write(append(data, '\n'))
	return err
}

func (r *codexRPC) call(ctx context.Context, method string, params, out any) error {
	id := r.nextID.Add(1)
	ch := make(chan rpcResponse, 1)
	r.mu.Lock()
	r.pending[id] = ch
	r.mu.Unlock()
	forget := func() {
		r.mu.Lock()
		delete(r.pending, id)
		r.mu.Unlock()
	}
	if err := r.send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		forget()
		return err
	}
	select {
	case <-ctx.Done():
		forget()
		return ctx.Err()
	case <-r.proc.done:
		forget()
		return firstErr(r.proc.err, errors.New("codex app-server closed"))
	case resp := <-ch:
		if resp.err != nil {
			return resp.err
		}
		if out != nil && len(resp.result) > 0 {
			return json.Unmarshal(resp.result, out)
		}
		return nil
	}
}

func (r *codexRPC) response(id int64, resp rpcResponse) {
	r.mu.Lock()
	ch := r.pending[id]
	delete(r.pending, id)
	r.mu.Unlock()
	if ch != nil {
		ch <- resp
	}
}

// codexTurn holds the state of one turn. Notifications can race ahead of the
// turn/start response, so they wait in queued until turnID is known.
type codexTurn struct {
	sink     Sink
	mu       sync.Mutex
	threadID string
	turnID   string
	ready    bool
	queued   []codexNotification
	status   string
	failure  string
	done     chan struct{}
	doneOnce sync.Once
}

type codexNotification struct {
	method string
	params json.RawMessage
}

func (t *codexTurn) notify(n codexNotification) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.ready {
		t.queued = append(t.queued, n)
		return
	}
	t.handle(n)
}

func (t *codexTurn) setTurn(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.turnID = id
	t.ready = true
	for _, n := range t.queued {
		t.handle(n)
	}
	t.queued = nil
}

// handle is called with t.mu held. The connection also carries child-thread
// notifications; only this thread and turn belong to the transcript.
func (t *codexTurn) handle(n codexNotification) {
	var p struct {
		ThreadID string `json:"threadId"`
		TurnID   string `json:"turnId"`
		Item     struct {
			ID               string   `json:"id"`
			Type             string   `json:"type"`
			Text             string   `json:"text"`
			Summary          []string `json:"summary"`
			Command          string   `json:"command"`
			AggregatedOutput string   `json:"aggregatedOutput"`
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
	turn := p.TurnID
	if n.method == "turn/started" || n.method == "turn/completed" {
		turn = p.Turn.ID
	}
	if p.ThreadID != t.threadID || turn != t.turnID {
		return
	}
	switch n.method {
	case "item/started":
		if p.Item.Type == "commandExecution" {
			input, _ := json.Marshal(map[string]string{"command": p.Item.Command})
			t.sink.Event(Event{Type: "tool_use", Tool: "shell", CallID: p.Item.ID, Input: input})
		}
	case "item/completed":
		switch p.Item.Type {
		case "agentMessage":
			if strings.TrimSpace(p.Item.Text) != "" {
				t.sink.Event(Event{Type: "text", Text: p.Item.Text})
			}
		case "reasoning":
			if len(p.Item.Summary) > 0 {
				t.sink.Event(Event{Type: "thinking", Text: strings.Join(p.Item.Summary, "\n")})
			}
		case "commandExecution":
			t.sink.Event(Event{Type: "tool_result", Tool: "shell", CallID: p.Item.ID, Output: p.Item.AggregatedOutput})
		case "userMessage":
		default:
			t.sink.Event(Event{Type: "status", Text: "codex " + p.Item.Type})
		}
	case "turn/completed":
		t.status = p.Turn.Status
		if p.Turn.Error != nil {
			t.failure = p.Turn.Error.Message
		}
		t.doneOnce.Do(func() { close(t.done) })
	}
}

func (t *codexTurn) outcome() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch t.status {
	case "":
		return errors.New("codex app-server closed before turn completion")
	case "failed":
		if t.failure != "" {
			return errors.New(t.failure)
		}
		return errors.New("codex turn failed")
	case "interrupted", "cancelled":
		return errors.New("codex turn " + t.status)
	}
	return nil
}

func (codexEngine) Start(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	t := &codexTurn{sink: sink, threadID: req.Resume, done: make(chan struct{})}
	rpc := &codexRPC{pending: map[int64]chan rpcResponse{}}
	p, err := spawn(ctx, req, []string{"app-server", "--listen", "stdio://"}, func(line []byte) {
		var env struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *rpcError       `json:"error"`
		}
		if json.Unmarshal(line, &env) != nil {
			return
		}
		switch {
		case env.Method != "" && len(env.ID) > 0:
			// A request from the server, such as an approval. approvalPolicy never
			// should prevent these. Answer anyway so the turn cannot hang silently.
			sink.Event(Event{Type: "status", Text: "codex 未处理的请求: " + env.Method})
			reply := map[string]any{"id": env.ID, "error": rpcError{Code: -32601, Message: "not supported by oneagent"}}
			go func() { _ = rpc.send(reply) }()
		case env.Method != "":
			switch env.Method {
			case "turn/started", "item/started", "item/completed", "turn/completed":
				t.notify(codexNotification{env.Method, append(json.RawMessage(nil), env.Params...)})
			}
		case len(env.ID) > 0:
			var id int64
			if json.Unmarshal(env.ID, &id) != nil {
				return
			}
			if env.Error != nil {
				rpc.response(id, rpcResponse{err: env.Error})
			} else {
				rpc.response(id, rpcResponse{result: append(json.RawMessage(nil), env.Result...)})
			}
		}
	})
	if err != nil {
		return nil, err
	}
	rpc.proc = p
	if err = t.begin(ctx, rpc, req); err != nil {
		p.kill()
		<-p.done
		return nil, err
	}
	done := make(chan Result, 1)
	go func() {
		select {
		case <-t.done:
			// Close stdin only after the terminal notification, then give the
			// server a moment to exit by itself.
			_ = p.stdin.Close()
			select {
			case <-p.done:
			case <-time.After(drainGrace):
				p.kill()
				<-p.done
			}
			done <- Result{Err: t.outcome()}
		case <-p.done:
			done <- Result{Err: firstErr(p.err, t.outcome())}
		}
	}()
	steer := func(steerCtx context.Context, text string) error {
		t.mu.Lock()
		thread, turn, finished := t.threadID, t.turnID, t.status != ""
		t.mu.Unlock()
		if finished {
			return errors.New("codex turn already finished")
		}
		return rpc.call(steerCtx, "turn/steer", map[string]any{
			"threadId": thread, "expectedTurnId": turn,
			"input": codexInput(text), "clientUserMessageId": messageID(),
		}, nil)
	}
	return &Turn{Steer: steer, Done: done}, nil
}

// begin runs the handshake and starts the turn. Cold startup is bounded; a caller's
// cancellation still ends it sooner.
func (t *codexTurn) begin(ctx context.Context, rpc *codexRPC, req Request) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := rpc.call(ctx, "initialize", map[string]any{"clientInfo": map[string]any{"name": "oneagent", "version": "1"}}, nil); err != nil {
		return fmt.Errorf("codex app-server initialize: %w", err)
	}
	if err := rpc.send(map[string]any{"method": "initialized", "params": map[string]any{}}); err != nil {
		return err
	}
	params := map[string]any{"cwd": req.CWD, "approvalPolicy": "never", "sandbox": "danger-full-access"}
	if req.Model != "" {
		params["model"] = req.Model
	}
	if req.Resume == "" {
		var started struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		if err := rpc.call(ctx, "thread/start", params, &started); err != nil {
			return fmt.Errorf("codex app-server thread/start: %w", err)
		}
		t.mu.Lock()
		t.threadID = started.Thread.ID
		t.mu.Unlock()
		t.sink.NativeID(started.Thread.ID)
	} else {
		params["threadId"] = req.Resume
		params["excludeTurns"] = true
		if err := rpc.call(ctx, "thread/resume", params, nil); err != nil {
			return fmt.Errorf("codex app-server thread/resume: %w", err)
		}
		t.sink.NativeID(req.Resume)
	}
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	t.mu.Lock()
	thread := t.threadID
	t.mu.Unlock()
	turnParams := map[string]any{"threadId": thread, "input": codexInput(req.Prompt), "cwd": req.CWD, "clientUserMessageId": messageID()}
	if err := rpc.call(ctx, "turn/start", turnParams, &started); err != nil {
		return fmt.Errorf("codex app-server turn/start: %w", err)
	}
	t.setTurn(started.Turn.ID)
	return nil
}

func codexInput(text string) []map[string]any {
	return []map[string]any{{"type": "text", "text": text}}
}

func messageID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "oneagent-" + hex.EncodeToString(b)
}
