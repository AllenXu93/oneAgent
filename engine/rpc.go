package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// rpcConn talks to a long-lived CLI, one JSON object per line. A rpcCodec says how
// requests and replies look: Codex speaks JSON-RPC, pi has its own commands.
//
// With a Dir, its stdin is a FIFO the server itself also holds open for writing, so a
// killed worker causes no EOF and the next worker can open the FIFO and keep talking.
// The cost is that EOF cannot ask it to exit, so a finished turn ends with SIGTERM.
// Without a Dir, its stdin is a plain pipe.
type rpcConn struct {
	name    string
	codec   rpcCodec
	proc    *proc
	stdin   *os.File
	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  atomic.Int64
	pending map[int64]chan rpcResponse
}

type rpcError struct {
	name    string
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	if e.Code == 0 {
		return fmt.Sprintf("%s: %s", e.name, e.Message)
	}
	return fmt.Sprintf("%s rpc %d: %s", e.name, e.Code, e.Message)
}

// A protocol rejection proves the request was refused. A transport failure
// or internal server error may happen after the input has been accepted.
func steerRPCError(err error) error {
	var rpcErr *rpcError
	if errors.As(err, &rpcErr) {
		switch rpcErr.Code {
		case 0, -32600, -32601, -32602:
			return rejectedSteer{err}
		}
	}
	return err
}

type rpcResponse struct {
	result json.RawMessage
	err    error
}

// What one line from the server is.
type rpcKind int

const (
	rpcIgnore  rpcKind = iota
	rpcRequest         // the server asks us something, such as an approval
	rpcNotify          // an event
	rpcReply           // the answer to one of our calls
)

// rpcIncoming is one classified line from the server.
type rpcIncoming struct {
	kind   rpcKind
	id     json.RawMessage // rpcRequest: what to answer
	callID int64           // rpcReply: the call it answers
	method string
	params json.RawMessage
	result json.RawMessage
	err    *rpcError
}

// rpcCodec is the wire format of one CLI.
type rpcCodec struct {
	request func(id int64, method string, params any) any // what to write for a call
	notice  func(method string, params any) any           // what to write for a call that gets no reply
	parse   func(line []byte) rpcIncoming
	refuse  func(id json.RawMessage) any // the answer to an rpcRequest
}

// jsonRPC is the codec of Codex's app-server.
var jsonRPC = rpcCodec{
	request: func(id int64, method string, params any) any {
		return map[string]any{"id": id, "method": method, "params": params}
	},
	notice: func(method string, params any) any {
		return map[string]any{"method": method, "params": params}
	},
	parse: func(line []byte) rpcIncoming {
		var env struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *rpcError       `json:"error"`
		}
		if json.Unmarshal(line, &env) != nil {
			return rpcIncoming{}
		}
		switch {
		case env.Method != "" && len(env.ID) > 0:
			return rpcIncoming{kind: rpcRequest, id: env.ID, method: env.Method, params: env.Params}
		case env.Method != "":
			return rpcIncoming{kind: rpcNotify, method: env.Method, params: env.Params}
		case len(env.ID) > 0:
			var id int64
			if json.Unmarshal(env.ID, &id) != nil {
				return rpcIncoming{}
			}
			return rpcIncoming{kind: rpcReply, callID: id, result: env.Result, err: env.Error}
		}
		return rpcIncoming{}
	},
	refuse: func(id json.RawMessage) any {
		return map[string]any{"id": id, "error": rpcError{Code: -32601, Message: "not supported by oneagent"}}
	},
}

// acpRPC adds the JSON-RPC version required by ACP.
var acpRPC = rpcCodec{
	request: func(id int64, method string, params any) any {
		return map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
	},
	notice: func(method string, params any) any {
		return map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	},
	parse: jsonRPC.parse,
	refuse: func(id json.RawMessage) any {
		return map[string]any{"jsonrpc": "2.0", "id": id, "error": rpcError{Code: -32601, Message: "not supported by oneagent"}}
	},
}

type acpInitialization struct {
	Version   int `json:"protocolVersion"`
	AgentInfo struct {
		Version string `json:"version"`
	} `json:"agentInfo"`
	Capabilities struct {
		LoadSession bool `json:"loadSession"`
		Sessions    struct {
			Fork *struct{} `json:"fork"`
		} `json:"sessionCapabilities"`
		Prompt struct {
			Image bool `json:"image"`
		} `json:"promptCapabilities"`
	} `json:"agentCapabilities"`
}

func acpPrompt(req Request, engineID string) ([]map[string]string, error) {
	images, err := inlineImages(engineID, req.Images)
	if err != nil {
		return nil, err
	}
	return append([]map[string]string{{"type": "text", "text": req.Prompt}}, images...), nil
}

// A fallback that only takes text can send image paths when the caller allows degradation.
func acpFallback(req Request, engineID string, reason error) (Request, error) {
	if req.Interactive && !req.NoTools {
		return req, fmt.Errorf("%w: %s needs ACP for interactive approval: %w", ErrUnsupported, engineID, reason)
	}
	if len(req.Images) == 0 {
		return req, nil
	}
	if req.Degrade && !req.RequireImageContent {
		return degradeRequest(req, Capabilities{SystemPrompt: true}), nil
	}
	return req, fmt.Errorf("%w: %s needs ACP image support for this turn: %w", ErrUnsupported, engineID, reason)
}

// rpcHandlers receive what the server sends on its own. They run on the reading goroutine.
type rpcHandlers struct {
	notify      func(method string, params, raw json.RawMessage)
	request     func(method string) // unsupported requests are answered with an error afterward
	interactive func(rpcIncoming, func(any) error) bool
	reply       func(rpcIncoming) // also sees replies replayed during takeover
}

// rpcStdin opens the server's end, nil when taking over, and this side's end.
func rpcStdin(req Request, writerFlags int) (child, writer *os.File, err error) {
	if req.Dir == "" {
		return os.Pipe()
	}
	fifo := filepath.Join(req.Dir, "stdin.fifo")
	if req.Adopt == nil {
		if err = makeFIFO(fifo); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, nil, err
		}
		if child, err = os.OpenFile(fifo, os.O_RDWR, 0); err != nil {
			return nil, nil, err
		}
	}
	if writer, err = os.OpenFile(fifo, writerFlags, 0); err != nil {
		if child != nil {
			_ = child.Close()
		}
		return nil, nil, err
	}
	return child, writer, nil
}

func startRPC(ctx context.Context, name string, codec rpcCodec, req Request, sink Sink, args []string, handlers rpcHandlers) (*rpcConn, error) {
	conn := &rpcConn{name: name, codec: codec, pending: map[int64]chan rpcResponse{}}
	if req.Adopt != nil {
		// Replayed output holds responses to earlier IDs; never reuse one.
		conn.nextID.Store(time.Now().UnixNano())
	}
	// O_RDWR never blocks, even when the server is already gone.
	child, writer, err := rpcStdin(req, os.O_RDWR)
	if err != nil {
		return nil, err
	}
	if child != nil {
		defer child.Close()
	}
	p, err := launch(req, sink, args, child)
	if err != nil {
		_ = writer.Close()
		return nil, err
	}
	conn.proc, conn.stdin = p, writer
	p.follow(ctx, func(line []byte) { conn.receive(line, handlers) })
	return conn, nil
}

func (r *rpcConn) receive(line []byte, handlers rpcHandlers) {
	in := r.codec.parse(line)
	switch in.kind {
	case rpcRequest:
		if handlers.interactive != nil && handlers.interactive(in, r.send) {
			return
		}
		// Answer so the turn cannot hang silently.
		handlers.request(in.method)
		reply := r.codec.refuse(in.id)
		go func() { _ = r.send(reply) }()
	case rpcNotify:
		handlers.notify(in.method, append(json.RawMessage(nil), in.params...), append(json.RawMessage(nil), line...))
	case rpcReply:
		if in.err != nil {
			in.err.name = r.name
		}
		if handlers.reply != nil {
			handlers.reply(in)
		}
		if in.err != nil {
			r.response(in.callID, rpcResponse{err: in.err})
		} else {
			r.response(in.callID, rpcResponse{result: append(json.RawMessage(nil), in.result...)})
		}
	}
}

// rpcWriteChunk bounds each write to stdin. pi 1.5.0 stops reading its stdin when a
// single write hands it more than about 8 KiB at once while it is still parsing an
// earlier line, which stalled every large prompt in managed mode (a FIFO). Writing in
// small pieces keeps each write inside the pipe's buffer and lets the CLI drain it.
const rpcWriteChunk = 4 << 10

func (r *rpcConn) send(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	return writeAll(r.stdin, append(data, '\n'))
}

// writeAll writes data to w, splitting it into rpcWriteChunk-sized pieces. io.Writer
// may accept a short write without an error, so the inner loop keeps going.
func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data[:min(len(data), rpcWriteChunk)])
		data = data[n:]
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

func (r *rpcConn) call(ctx context.Context, method string, params, out any) error {
	id := r.nextID.Add(1)
	return r.callID(ctx, id, method, params, out)
}

// callID reserves a recognizable reply for operations recovered from stdout
// after worker takeover. Ordinary calls use the monotonically allocated IDs.
func (r *rpcConn) callID(ctx context.Context, id int64, method string, params, out any) error {
	ch := make(chan rpcResponse, 1)
	r.mu.Lock()
	r.pending[id] = ch
	r.mu.Unlock()
	forget := func() {
		r.mu.Lock()
		delete(r.pending, id)
		r.mu.Unlock()
	}
	if err := r.send(r.codec.request(id, method, params)); err != nil {
		forget()
		return err
	}
	select {
	case <-ctx.Done():
		forget()
		return ctx.Err()
	case <-r.proc.done:
		forget()
		return firstErr(r.proc.err, errors.New(r.name+" closed"))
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

func (r *rpcConn) response(id int64, resp rpcResponse) {
	r.mu.Lock()
	ch := r.pending[id]
	delete(r.pending, id)
	r.mu.Unlock()
	if ch != nil {
		ch <- resp
	}
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// notify sends a message that gets no reply.
func (r *rpcConn) notify(method string, params any) error {
	return r.send(r.codec.notice(method, params))
}
