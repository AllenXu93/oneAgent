//go:build darwin || linux

package daemon

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/store/local"
)

const (
	activeSessionTTL       = 5 * time.Minute
	collectionFlush        = time.Second
	collectionBatchSteps   = 32
	collectionBatchBytes   = 4 << 20
	collectionPendingBytes = 32 << 20
	collectionPendingSteps = 256
	activeSessionLimit     = 256
)

type collectionCheckpoint struct {
	progress local.Progress
	updated  time.Time
	pending  int
}

type collectedStep struct {
	step  local.SessionStep
	bytes int
}

// collectionQueue owns the collector's in-memory checkpoints and backlog. The
// collector is the only producer, and one writer takes snapshots of the FIFO.
type collectionQueue struct {
	mu       sync.Mutex
	sessions map[local.Key]*collectionCheckpoint
	pending  []collectedStep
	bytes    int
	wake     chan struct{}
	advanced chan struct{}
}

func newCollectionQueue() *collectionQueue {
	return &collectionQueue{
		sessions: make(map[local.Key]*collectionCheckpoint),
		wake:     make(chan struct{}, 1),
		advanced: make(chan struct{}),
	}
}

func (a *collectionQueue) progress(key local.Key) (local.Progress, bool) {
	if a == nil {
		return local.Progress{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if s := a.sessions[key]; s != nil {
		return s.progress, true
	}
	return local.Progress{}, false
}

func (a *collectionQueue) checkpoints() map[local.Key]local.Progress {
	a.mu.Lock()
	defer a.mu.Unlock()
	pending := make(map[local.Key]local.Progress, len(a.sessions))
	for key, checkpoint := range a.sessions {
		pending[key] = checkpoint.progress
	}
	return pending
}

func (a *collectionQueue) enqueue(ctx context.Context, key local.Key, have local.Progress, step local.Step) error {
	size := len(step.Stamp) + len(step.Path) + len(step.Meta.Title) + 1024 + len(step.MessageLinks)*128
	for _, record := range step.Events {
		size += eventBytes(record.Event)
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		a.mu.Lock()
		if len(a.pending) == 0 || len(a.pending) < collectionPendingSteps && a.bytes+size <= collectionPendingBytes {
			s := a.sessions[key]
			if s == nil {
				if len(a.sessions) >= activeSessionLimit {
					a.evictOldest()
				}
				s = &collectionCheckpoint{progress: have}
				a.sessions[key] = s
			}
			p := &s.progress
			p.Path, p.Offset, p.Meta = step.Path, step.Offset, step.Meta
			p.Workspace, p.WorkspaceID = step.Workspace, step.WorkspaceID
			p.Stamp, p.Excluded, p.Missing = step.Stamp, false, false
			if step.Complete {
				p.ModTime, p.Size = step.ModTime, step.Size
			}
			s.updated = time.Now()
			s.pending++
			item := collectedStep{step: local.SessionStep{Key: key, Step: step}, bytes: size}
			a.pending = append(a.pending, item)
			a.bytes += size
			if len(a.pending) >= collectionBatchSteps || a.bytes >= collectionBatchBytes {
				a.requestFlush()
			}
			a.mu.Unlock()
			return nil
		}
		advanced := a.advanced
		a.mu.Unlock()
		a.requestFlush()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-advanced:
		}
	}
}

func (a *collectionQueue) requestFlush() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *collectionQueue) drainMissing(ctx context.Context, engine string, present map[local.Key]bool) error {
	if a == nil {
		return nil
	}
	for key := range a.checkpoints() {
		if key.Engine != engine || present[key] {
			continue
		}
		if err := a.drain(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

func (a *collectionQueue) evictOldest() {
	var oldest local.Key
	var at time.Time
	for key, s := range a.sessions {
		if s.pending == 0 && (at.IsZero() || s.updated.Before(at)) {
			oldest, at = key, s.updated
		}
	}
	if !at.IsZero() {
		delete(a.sessions, oldest)
	}
}

func (a *collectionQueue) batch(now time.Time) []local.SessionStep {
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, s := range a.sessions {
		if s.pending == 0 && now.Sub(s.updated) >= activeSessionTTL {
			delete(a.sessions, key)
		}
	}
	var batch []local.SessionStep
	var size int
	for _, item := range a.pending {
		if len(batch) > 0 && (len(batch) >= collectionBatchSteps || size+item.bytes > collectionBatchBytes) {
			break
		}
		batch = append(batch, item.step)
		size += item.bytes
	}
	return batch
}

func (a *collectionQueue) committed(n int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, item := range a.pending[:n] {
		a.sessions[item.step.Key].pending--
		a.bytes -= item.bytes
	}
	a.pending = slices.Delete(a.pending, 0, n)
	close(a.advanced)
	a.advanced = make(chan struct{})
}

// drain waits for queued appends before changing their source. A zero key
// waits for initial collection to reach SQLite.
func (a *collectionQueue) drain(ctx context.Context, key local.Key) error {
	if a == nil {
		return nil
	}
	for {
		a.mu.Lock()
		pending := len(a.pending) > 0
		if key != (local.Key{}) {
			s := a.sessions[key]
			pending = s != nil && s.pending != 0
			if !pending {
				delete(a.sessions, key)
			}
		}
		advanced := a.advanced
		a.mu.Unlock()
		if !pending {
			return nil
		}
		a.requestFlush()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-advanced:
		}
	}
}

func (d *daemon) flushCollected(ctx context.Context) error {
	for {
		batch := d.collection.batch(time.Now())
		if len(batch) == 0 {
			return nil
		}
		if err := d.db.CommitBatch(ctx, batch); err != nil {
			return err
		}
		d.collection.committed(len(batch))
		keys := make([]string, 0, len(batch))
		for _, item := range batch {
			keys = append(keys, item.Key.Engine+":"+item.Key.NativeID)
		}
		d.bus.PublishConversations(keys...)
	}
}

func (d *daemon) writeCollected(ctx context.Context, collectorDone <-chan struct{}) {
	tick := time.NewTicker(collectionFlush)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			<-collectorDone
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if err := d.flushCollected(closeCtx); err != nil {
				fmt.Fprintln(d.log, "flush collected on shutdown:", err)
			}
			cancel()
			return
		case <-tick.C:
		case <-d.collection.wake:
		}
		if err := d.flushCollected(ctx); err != nil && ctx.Err() == nil {
			fmt.Fprintln(d.log, "flush collected:", err)
		}
	}
}
