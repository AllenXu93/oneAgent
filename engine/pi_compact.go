package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/internal/testwait"
)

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
			case <-time.After(testwait.Period(finishGrace)):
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
