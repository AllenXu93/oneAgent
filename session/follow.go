//go:build darwin || linux

package session

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

const (
	// followPoll is how often Follow looks for new transcript lines.
	followPoll = 50 * time.Millisecond
	// deltaGrace is how long Follow waits for a delta that should precede a complete
	// event, so a host never sees the replacement before the text it replaces.
	deltaGrace = 10 * time.Millisecond
	// deltaRetry is how long Follow waits before reconnecting to a worker, which may
	// have exited or been replaced by a takeover.
	deltaRetry = 100 * time.Millisecond
)

// FollowParams selects a session's events. After is a Read cursor: Follow first sends
// what is already in the transcript after it, then keeps watching. TurnID limits the
// subscription to one turn, and closes the channel once that turn is over. Deltas adds
// live delta events, which are never persisted and cannot be replayed.
type FollowParams struct {
	ID     string
	After  int64
	TurnID string
	Deltas bool
}

// FollowItem is one event and the transcript cursor after it. Cursor only advances for
// persisted events; a delta carries the cursor of the last persisted event, so a host
// that saves Cursor after every item never loses a transcript line.
type FollowItem struct {
	Event  engine.Event
	Cursor int64
}

// Follow subscribes to a session's events. It sends events already in the transcript
// after After without gaps or repeats, then new ones as they are written. The channel
// closes when ctx ends, or when the requested turn is over and its trailing events have
// been read; the turn's result is then available from Turn or WaitTurn.
//
// Deltas exist only while subscribed: a reconnecting host resumes from Cursor, which
// never includes them. A complete event carries the same StreamID as its deltas.
func (m *Manager) Follow(ctx context.Context, p FollowParams) (<-chan FollowItem, error) {
	if p.After < 0 {
		return nil, fail(ErrInvalid, "the cursor cannot be negative")
	}
	if _, err := m.inspect(p.ID); err != nil {
		return nil, err
	}
	dir, err := sessionDir(m.root, p.ID)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "events.jsonl")
	if info, err := os.Stat(path); err == nil && p.After > info.Size() {
		return nil, fail(ErrInvalid, "cursor out of range: %d", p.After)
	}
	followCtx, cancel := context.WithCancel(ctx)
	// sent is the cursor of the last persistent item handed to the host. A delta
	// carries this, never the tailer's read-ahead position, or a host that saves the
	// cursor after a delta could skip a transcript line it has not seen.
	var sent atomic.Int64
	sent.Store(p.After)
	var deltas chan FollowItem
	if p.Deltas {
		deltas = make(chan FollowItem, 256)
	}
	out := make(chan FollowItem)
	// The transcript replay comes first: no delta is sent until the events already
	// written have been read.
	replayed := make(chan struct{})
	var wg sync.WaitGroup
	if deltas != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case <-replayed:
			case <-followCtx.Done():
				return
			}
			m.streamDeltas(followCtx, p, deltas, &sent)
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		m.tailTranscript(followCtx, cancel, path, p, replayed, out, deltas, &sent)
	}()
	go func() {
		wg.Wait()
		close(out)
	}()
	return out, nil
}

// tailTranscript owns the output channel: it sends persisted events and the deltas
// that arrive while it watches, draining deltas first so a streamed message arrives
// before the complete event that replaces it.
func (m *Manager) tailTranscript(ctx context.Context, cancel context.CancelFunc, path string, p FollowParams, replayed chan<- struct{}, out chan<- FollowItem, deltas <-chan FollowItem, sent *atomic.Int64) {
	defer cancel()
	offset := p.After
	settled := false
	first := true
	timer := time.NewTicker(followPoll)
	defer timer.Stop()
	for {
		// Deltas are live: deliver whatever has arrived before reading the file. The
		// first pass reads the replay first, so the old transcript stays in order.
		if !first && !drainFollow(ctx, out, deltas) {
			return
		}
		events, ends, err := readTail(path, offset)
		replay := first
		if first {
			close(replayed)
			first = false
		}
		if err != nil {
			return
		}
		if len(events) > 0 {
			settled = false
		}
		for i, event := range events {
			offset = ends[i]
			if p.TurnID != "" && event.TurnID != p.TurnID {
				continue
			}
			// A delta is newer than everything being replayed, so the first batch
			// goes out before any of them.
			if !replay && deltas != nil && event.StreamID != "" {
				if !graceDeltas(ctx, out, deltas) {
					return
				}
			}
			if !emitFollow(ctx, out, FollowItem{Event: event, Cursor: offset}) {
				return
			}
			sent.Store(offset)
		}
		if p.TurnID != "" && turnOver(m.root, p.ID, p.TurnID) {
			// One more quiet pass reads the events a finished turn writes after its
			// result, such as a notice about the model that ran.
			if settled {
				return
			}
			settled = true
		}
		select {
		case <-ctx.Done():
			return
		case item := <-deltas:
			if !emitFollow(ctx, out, item) {
				return
			}
		case <-timer.C:
		}
	}
}

// drainFollow sends every delta that is already waiting.
func drainFollow(ctx context.Context, out chan<- FollowItem, deltas <-chan FollowItem) bool {
	for {
		select {
		case item := <-deltas:
			if !emitFollow(ctx, out, item) {
				return false
			}
		default:
			return true
		}
	}
}

// graceDeltas gives a delta a moment to arrive before its complete event is sent. The
// worker publishes the delta before it writes the event, so a delta that is merely in
// flight wins; one that is not coming costs only deltaGrace.
func graceDeltas(ctx context.Context, out chan<- FollowItem, deltas <-chan FollowItem) bool {
	if deltas == nil {
		return true
	}
	deadline := time.NewTimer(deltaGrace)
	defer deadline.Stop()
	for {
		select {
		case item := <-deltas:
			if !emitFollow(ctx, out, item) {
				return false
			}
		case <-deadline.C:
			return true
		case <-ctx.Done():
			return false
		}
	}
}

func emitFollow(ctx context.Context, out chan<- FollowItem, item FollowItem) bool {
	select {
	case out <- item:
		return true
	case <-ctx.Done():
		return false
	}
}

// turnOver reports that a turn's result is saved. That is when the turn is over for
// the host, even if a finalizer keeps the CLI alive afterwards.
func turnOver(root, id, turnID string) bool { return hasTurnResult(root, id, turnID) }

// readTail returns complete events after a byte cursor and the cursor after each. A
// line without its newline is an append still in progress and is left for the next
// call.
func readTail(path string, after int64) ([]engine.Event, []int64, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) && after == 0 {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if after < 0 || after > info.Size() {
		return nil, nil, fmt.Errorf("cursor out of range: %d", after)
	}
	reader := bufio.NewReader(io.NewSectionReader(f, after, info.Size()-after))
	var events []engine.Event
	var ends []int64
	offset := after
	for {
		line, err := reader.ReadBytes('\n')
		if err == nil {
			offset += int64(len(line))
			if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
				var event engine.Event
				if uerr := json.Unmarshal(trimmed, &event); uerr != nil {
					return nil, nil, uerr
				}
				events = append(events, event)
				ends = append(ends, offset)
			}
			continue
		}
		if errors.Is(err, io.EOF) {
			return events, ends, nil
		}
		return nil, nil, err
	}
}

// streamDeltas keeps a subscription to whichever worker serves the session. Workers
// come and go with turns and takeovers; reconnecting starts with new deltas only,
// which is why a delta can be missing but never has to be replayed.
func (m *Manager) streamDeltas(ctx context.Context, p FollowParams, deltas chan<- FollowItem, cursor *atomic.Int64) {
	for ctx.Err() == nil {
		conn, err := connect(m.root, p.ID)
		if err != nil {
			if !sleepFollow(ctx, deltaRetry) {
				return
			}
			continue
		}
		err = m.readDeltaStream(ctx, conn, p, deltas, cursor)
		_ = conn.Close()
		if ctx.Err() != nil || err == nil {
			return
		}
		if !sleepFollow(ctx, deltaRetry) {
			return
		}
	}
}

// readDeltaStream sends a follow request and forwards the worker's delta events until
// the connection ends.
func (m *Manager) readDeltaStream(ctx context.Context, conn net.Conn, p FollowParams, deltas chan<- FollowItem, cursor *atomic.Int64) error {
	stopped := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stopped:
		}
	}()
	defer close(stopped)
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(conn).Encode(message{Type: "follow", TurnID: p.TurnID}); err != nil {
		return err
	}
	_ = conn.SetWriteDeadline(time.Time{})
	decoder := json.NewDecoder(conn)
	var ready reply
	if err := decoder.Decode(&ready); err != nil {
		return err
	}
	for {
		var event engine.Event
		if err := decoder.Decode(&event); err != nil {
			return err
		}
		switch event.Type {
		case engine.TypeAssistantDelta, engine.TypeThinkingDelta:
		default:
			continue
		}
		select {
		case deltas <- FollowItem{Event: event, Cursor: cursor.Load()}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func sleepFollow(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
