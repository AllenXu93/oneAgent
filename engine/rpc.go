package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// rpcConn is JSON-RPC with a long-lived CLI, one object per line.
//
// With a Dir, its stdin is a FIFO the server itself also holds open for writing, so a
// killed worker causes no EOF and the next worker can open the FIFO and keep talking.
// The cost is that EOF cannot ask it to exit, so a finished turn ends with SIGTERM.
// Without a Dir, its stdin is a plain pipe.
type rpcConn struct {
	name    string
	proc    *proc
	stdin   *os.File
	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  atomic.Int64
	pending map[int64]chan rpcResponse
}

type rpcError struct {
	name    string
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("%s rpc %d: %s", e.name, e.Code, e.Message)
}

type rpcResponse struct {
	result json.RawMessage
	err    error
}

// rpcHandlers receive what the server sends on its own. They run on the reading goroutine.
type rpcHandlers struct {
	notify  func(method string, params, raw json.RawMessage)
	request func(method string) // the server's request is answered with an error afterward
}

// rpcStdin opens the server's end, nil when taking over, and this side's end.
func rpcStdin(req Request) (child, writer *os.File, err error) {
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
	// O_RDWR never blocks, even if the server is already gone.
	if writer, err = os.OpenFile(fifo, os.O_RDWR, 0); err != nil {
		if child != nil {
			_ = child.Close()
		}
		return nil, nil, err
	}
	return child, writer, nil
}

func startRPC(ctx context.Context, name string, req Request, sink Sink, args []string, handlers rpcHandlers) (*rpcConn, error) {
	conn := &rpcConn{name: name, pending: map[int64]chan rpcResponse{}}
	if req.Adopt != nil {
		// Replayed output holds responses to earlier IDs; never reuse one.
		conn.nextID.Store(time.Now().UnixNano())
	}
	child, writer, err := rpcStdin(req)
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
		// A request from the server, such as an approval. Answer so the turn cannot
		// hang silently.
		handlers.request(env.Method)
		reply := map[string]any{"id": env.ID, "error": rpcError{Code: -32601, Message: "not supported by oneagent"}}
		go func() { _ = r.send(reply) }()
	case env.Method != "":
		handlers.notify(env.Method, append(json.RawMessage(nil), env.Params...), append(json.RawMessage(nil), line...))
	case len(env.ID) > 0:
		var id int64
		if json.Unmarshal(env.ID, &id) != nil {
			return
		}
		if env.Error != nil {
			env.Error.name = r.name
			r.response(id, rpcResponse{err: env.Error})
		} else {
			r.response(id, rpcResponse{result: append(json.RawMessage(nil), env.Result...)})
		}
	}
}

func (r *rpcConn) send(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	_, err = r.stdin.Write(append(data, '\n'))
	return err
}

func (r *rpcConn) call(ctx context.Context, method string, params, out any) error {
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
