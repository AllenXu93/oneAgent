//go:build darwin || linux

package session

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/testwait"
	"github.com/AllenXu93/oneAgent/store/local"
)

const (
	// followPoll is the fallback for a lost directory watch. A write wakes
	// Follow through fsnotify; polling is only the one-second safety net.
	followPoll = time.Second
	// deltaGrace is how long Follow waits for a delta that should precede a complete
	// event, so a host never sees the replacement before the text it replaces. The
	// worker publishes the delta before it writes the complete event, but they reach
	// Follow on different connections, so the complete event is held for this long
	// while any delta for it is still in flight. It replaces the slack the 50 ms
	// poll used to provide: a journal write now wakes the loop immediately, so the
	// wait must cover the delta's trip on its own.
	deltaGrace = 50 * time.Millisecond
	// deltaRetry is how long Follow waits before reconnecting to a worker, which may
	// have exited or been replaced by a takeover. The wait doubles up to deltaMaxRetry
	// while no worker is listening, so an idle subscription does not poll forever.
	deltaRetry    = 100 * time.Millisecond
	deltaMaxRetry = 2 * time.Second
	// followInspect is how often a subscription checks the session, so a worker that
	// died is taken over even when no other process looks at the session.
	followInspect = time.Second
)

// FollowParams selects a session's events. After is a Read cursor: Follow first sends
// what is already in the transcript after it, then keeps watching. TurnID limits the
// subscription to one turn, and closes the channel once that turn is over. Deltas adds
// live delta events, which are never persisted and cannot be replayed.
type FollowParams struct {
	ID            string
	After         int64
	TurnID        string
	Deltas        bool
	DraftSnapshot bool
}

// FollowItem is one event, the transcript cursor after it, or the reason the
// subscription ended. Cursor only advances for persisted events; a delta carries the
// cursor of the last persisted event, so a host that saves Cursor after every item
// never loses a transcript line. Err is set on the last item when the transcript could
// not be read; ctx ending and a turn ending both close the channel without one.
type FollowItem struct {
	Event  engine.Event
	Cursor int64
	Err    error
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
	if p.After > 0 {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		base, header, size, err := logOffsets(f)
		f.Close()
		if err != nil {
			return nil, err
		}
		if p.After > base+size-header {
			return nil, fail(ErrInvalid, "cursor out of range: %d", p.After)
		}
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

// tailTranscript owns the output channel. It reads the transcript to its current end
// before sending any delta, because the worker writes a persisted event before it
// publishes deltas that came later; that keeps a tool call ahead of the text typed
// after it. A delta is held back until its own complete event has had a chance to
// arrive, and one whose complete event is already out is dropped.
func (m *Manager) tailTranscript(ctx context.Context, cancel context.CancelFunc, path string, p FollowParams, replayed chan<- struct{}, out chan<- FollowItem, deltas <-chan FollowItem, sent *atomic.Int64) {
	defer cancel()
	offset := p.After
	settled := false
	first := true
	over := false
	lastInspect := time.Now()
	timer := time.NewTicker(testwait.Period(followPoll))
	defer timer.Stop()
	wake, stopWatch := watchSessionDir(filepath.Dir(path))
	defer stopWatch()
	var pending []FollowItem
	finished := map[string]bool{}
	emitDelta := func(item FollowItem) bool {
		if item.Event.StreamID != "" && finished[item.Event.StreamID] {
			return true
		}
		return emitFollow(ctx, out, item)
	}
	// grace collects the deltas of one message before its complete event goes out.
	// Deltas of another message wait: they belong after everything read so far.
	grace := func(streamID string) bool {
		// Deltas that arrived before this event was read are still waiting here.
		if len(pending) > 0 {
			var keep []FollowItem
			for _, item := range pending {
				if item.Event.StreamID == streamID {
					if !emitFollow(ctx, out, item) {
						return false
					}
				} else {
					keep = append(keep, item)
				}
			}
			pending = keep
		}
		deadline := time.NewTimer(deltaGrace)
		defer deadline.Stop()
		for {
			select {
			case item := <-deltas:
				if item.Event.StreamID == streamID {
					if !emitDelta(item) {
						return false
					}
				} else {
					pending = append(pending, item)
				}
			case <-deadline.C:
				return true
			case <-ctx.Done():
				return false
			}
		}
	}
	for {
		// Read everything written before any delta is sent.
		events, ends, err := readTail(path, offset)
		replay := first
		if first {
			close(replayed)
			first = false
		}
		if err != nil {
			emitFollow(ctx, out, FollowItem{Cursor: sent.Load(), Err: err})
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
			if !replay && deltas != nil && event.StreamID != "" &&
				(event.Type == engine.TypeAssistant || event.Type == engine.TypeThinking) {
				if !grace(event.StreamID) {
					return
				}
			}
			if !emitFollow(ctx, out, FollowItem{Event: event, Cursor: offset}) {
				return
			}
			sent.Store(offset)
			if event.StreamID != "" && (event.Type == engine.TypeAssistant || event.Type == engine.TypeThinking) {
				finished[event.StreamID] = true
			}
		}
		for len(pending) > 0 {
			item := pending[0]
			pending = pending[1:]
			if !emitDelta(item) {
				return
			}
		}
		over = p.TurnID != "" && turnOver(m.root, p.ID, p.TurnID)
		if over {
			// One more quiet pass reads the events a finished turn writes after its
			// result, such as a notice about the model that ran.
			if settled {
				return
			}
			settled = true
		}
		// A host that only follows must still recover a worker that died: nothing
		// else may touch the session while the subscription is open.
		if time.Since(lastInspect) >= followInspect {
			lastInspect = time.Now()
			_, _ = m.inspect(p.ID)
		}
		select {
		case <-ctx.Done():
			return
		case item := <-deltas:
			// Reading the transcript again happens at the top of the loop, before
			// this delta goes out.
			pending = append(pending, item)
		case <-wake:
			// The journal may have grown; the loop reads it by offset and skips
			// the pass when it did not.
		case <-timer.C:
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
	log, closeLog, err := workerLogReader(path, after)
	if err != nil {
		return nil, nil, err
	}
	defer closeLog()
	reader := bufio.NewReader(log)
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

// readTailChecked verifies the SHA-256 of only the live unarchived on-disk
// prefix [base, after) in the same file open that reads subsequent complete
// lines, avoiding re-reading or decompressing the immutable SQLite archive
// [0, base) on normal appends. If base changed, the file shrunk, or the live
// prefix no longer matches wantTailHash, it re-reads from logical offset 0
// with reset=true. The returned tailHash always reflects the exact live bytes
// [newBase, newAfter) that produced the live events.
func readTailChecked(path string, baseHint, after int64, wantTailHash [32]byte) ([]engine.Event, []int64, int64, int64, bool, [32]byte, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, 0, 0, true, [32]byte{}, nil
	}
	if err != nil {
		return nil, nil, 0, 0, false, [32]byte{}, err
	}
	defer f.Close()
	base, header, size, err := logOffsets(f)
	if err != nil {
		return nil, nil, 0, 0, false, [32]byte{}, err
	}
	parseLines := func(r io.Reader, startOffset int64, h io.Writer, events []engine.Event, ends []int64) ([]engine.Event, []int64, int64, error) {
		reader := bufio.NewReader(r)
		offset := startOffset
		for {
			line, err := reader.ReadBytes('\n')
			if err == nil {
				if h != nil {
					_, _ = h.Write(line)
				}
				offset += int64(len(line))
				if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
					var event engine.Event
					if uerr := json.Unmarshal(trimmed, &event); uerr != nil {
						return nil, nil, 0, uerr
					}
					events = append(events, event)
					ends = append(ends, offset)
				}
				continue
			}
			if errors.Is(err, io.EOF) {
				return events, ends, offset, nil
			}
			return nil, nil, 0, err
		}
	}
	// Fast path: cursor is within the live file for the same immutable archive base.
	if after > 0 && base == baseHint && after >= base && after <= base+size-header {
		livePrefixLen := after - base
		live := io.NewSectionReader(f, header, size-header)
		h := sha256.New()
		matched := true
		if livePrefixLen > 0 {
			if _, err := io.CopyN(h, live, livePrefixLen); err != nil {
				matched = false
			}
		}
		if matched {
			var got [32]byte
			h.Sum(got[:0])
			if got == wantTailHash {
				events, ends, newAfter, err := parseLines(live, after, h, nil, nil)
				if err != nil {
					return nil, nil, 0, 0, false, [32]byte{}, err
				}
				var sum [32]byte
				h.Sum(sum[:0])
				return events, ends, base, newAfter, false, sum, nil
			}
		}
	}
	// Full read from logical offset 0: archived prefix (if any) + full live tail.
	var events []engine.Event
	var ends []int64
	if base > 0 {
		dir := filepath.Dir(path)
		archived, err := local.ReadWorkerPrefix(filepath.Dir(dir), filepath.Base(dir), 0, base)
		if err != nil {
			return nil, nil, 0, 0, false, [32]byte{}, err
		}
		events, ends, _, err = parseLines(bytes.NewReader(archived), 0, nil, events, ends)
		if err != nil {
			return nil, nil, 0, 0, false, [32]byte{}, err
		}
	}
	h := sha256.New()
	live := io.NewSectionReader(f, header, size-header)
	events, ends, newAfter, err := parseLines(live, base, h, events, ends)
	if err != nil {
		return nil, nil, 0, 0, false, [32]byte{}, err
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return events, ends, base, newAfter, true, sum, nil
}

// streamDeltas keeps a subscription to whichever worker serves the session. Workers
// come and go with turns and takeovers; reconnecting starts with new deltas only,
// which is why a delta can be missing but never has to be replayed.
func (m *Manager) streamDeltas(ctx context.Context, p FollowParams, deltas chan<- FollowItem, cursor *atomic.Int64) {
	delay := deltaRetry
	for ctx.Err() == nil {
		conn, err := connect(m.root, p.ID)
		if err != nil {
			if !sleepFollow(ctx, delay) {
				return
			}
			delay = min(2*delay, deltaMaxRetry)
			continue
		}
		// A worker is there; a stream that ends at the end of its turn reconnects
		// quickly, in case another turn starts.
		delay = deltaRetry
		err = m.readDeltaStream(ctx, conn, p, deltas, cursor)
		_ = conn.Close()
		if ctx.Err() != nil || err == nil {
			return
		}
		if !sleepFollow(ctx, delay) {
			return
		}
		delay = min(2*delay, deltaMaxRetry)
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
	if err := json.NewEncoder(conn).Encode(message{Type: "follow", TurnID: p.TurnID, DraftSnapshot: p.DraftSnapshot}); err != nil {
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
