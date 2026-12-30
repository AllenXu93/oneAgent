package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/engine/driver/acp"
	"github.com/AllenXu93/oneAgent/engine/driver/action"
)

// Each turn owns its callbacks. No native payloads or answer text go into
// control events. Only Codex acknowledges answers on a separate notification.
type turnActions struct {
	mu      sync.Mutex
	pending map[string]*nativeRequest
	closed  bool
	sink    Sink
	dir     string
}

type nativeRequest struct {
	action.Request
	send    func(any) error
	sending bool
	waitAck bool
	timer   *time.Timer
}

func newTurnActions(req Request, sink Sink) *turnActions {
	return &turnActions{pending: map[string]*nativeRequest{}, sink: sink, dir: req.Dir}
}

func actionID(raw json.RawMessage) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

func (c *turnActions) offer(id json.RawMessage, r action.Request, send func(any) error, waitAck bool) bool {
	if len(id) == 0 || string(id) == "null" || string(id) == `""` || !r.Valid() || r.Encode == nil {
		return false
	}
	r.ID = actionID(id)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return false
	}
	if c.pending[r.ID] != nil {
		c.mu.Unlock()
		return true
	}
	if len(c.pending) >= 16 {
		c.mu.Unlock()
		return false
	}

	// A replacement worker replays stdout. Reproduce the resolution too,
	// so subsequent parsed events keep their sequence numbers.
	if !waitAck && c.dir != "" {
		if _, err := os.Stat(c.marker(r.ID)); err == nil {
			c.mu.Unlock()
			deliver(c.sink, actionEvent(r.Action, ActionRequested), nil)
			deliver(c.sink, actionEvent(Action{ID: r.ID}, ActionResolved), nil)
			return true
		}
	}
	p := &nativeRequest{Request: r, send: send, waitAck: waitAck}
	c.pending[r.ID] = p
	c.mu.Unlock()
	deliver(c.sink, actionEvent(r.Action, ActionRequested), nil)
	if r.Timeout > 0 {
		c.mu.Lock()
		if c.pending[r.ID] == p {
			p.timer = time.AfterFunc(r.Timeout, func() { c.resolve(r.ID, p) })
		}
		c.mu.Unlock()
	}
	return true
}

func (c *turnActions) marker(id string) string { return filepath.Join(c.dir, "answered-"+id) }

func (c *turnActions) resolve(id string, expected *nativeRequest) {
	c.mu.Lock()
	p := c.pending[id]
	if p == nil || (expected != nil && expected != p) {
		c.mu.Unlock()
		return
	}
	delete(c.pending, id)
	if p.timer != nil {
		p.timer.Stop()
	}
	c.mu.Unlock()
	if !p.waitAck && c.dir != "" {
		_ = os.WriteFile(c.marker(id), nil, 0600)
	}
	deliver(c.sink, actionEvent(Action{ID: id}, ActionResolved), nil)
}

func (c *turnActions) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.pending {
		if p.timer != nil {
			p.timer.Stop()
		}
	}
	c.closed = true
	clear(c.pending)
}

func (c *turnActions) reply(id string, answer ActionReply) error {
	c.mu.Lock()
	p := c.pending[id]
	if p == nil || p.sending {
		c.mu.Unlock()
		return ErrActionGone
	}
	if err := p.Validate(answer); err != nil {
		c.mu.Unlock()
		return err
	}
	p.sending = true
	c.mu.Unlock()
	wire := p.Encode(answer)
	var err error
	if wire == nil {
		err = errors.New("invalid native reply")
	} else {
		err = p.send(wire)
	}
	if err != nil {
		c.mu.Lock()
		p.sending = false
		c.mu.Unlock()
	} else if !p.waitAck {
		c.resolve(id, p)
	}
	return err
}

func (c *turnActions) acpHandler(enabled bool, session func() string) func(rpcIncoming, func(any) error) bool {
	if !enabled {
		return nil
	}
	return func(in rpcIncoming, send func(any) error) bool {
		if in.method != "session/request_permission" {
			return false
		}
		r, ok := acp.Permission(in.params, session())
		return ok && c.offer(in.id, r, func(result any) error {
			return send(map[string]any{"jsonrpc": "2.0", "id": in.id, "result": result})
		}, false)
	}
}
