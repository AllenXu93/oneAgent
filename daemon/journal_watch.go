//go:build darwin || linux

package daemon

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/journalwatch"
	"github.com/AllenXu93/oneAgent/session"
)

const (
	// journalDebounce is how long journal notices are collected before one
	// publish. A worker writes the journal line by line; without this window a
	// busy turn would wake every subscriber once per line.
	journalDebounce = 25 * time.Millisecond
	// journalMaxWait bounds the debounce: writes closer together than
	// journalDebounce would otherwise keep resetting the timer, so a long turn
	// would publish nothing until it ended.
	journalMaxWait = 250 * time.Millisecond
	// maxJournalWatches keeps the directory watches inside the same budget as
	// collection. Sessions beyond it are left to the one-minute fallback.
	maxJournalWatches = 4096
)

// sessionDirName is the state directory's name for one managed run.
var sessionDirName = regexp.MustCompile(`^[a-f0-9]{24}$`)

// journalWatch notices appends to a managed session's journal and publishes a
// bus invalidation for it. It watches the session directory, not events.jsonl:
// a worker may recreate or atomically replace the file, and a watch on the old
// inode would go silent.
//
// It also watches the state directory itself. A session started outside this
// daemon (a CLI run) creates its directory without a write this daemon sees, so
// the new row would otherwise wait for the one-minute alignment.
type journalWatch struct {
	bus  *Bus
	root string
	log  io.Writer

	mu     sync.Mutex
	runs   map[string]journalRun // sessions the watcher currently has
	active map[string]journalRun // sessions that may still write
	// events is the feed of every watched directory while run is watching.
	// Subscriptions forward into it, so one loop handles the root and every
	// session with the same debounce.
	events chan journalwatch.Event
	ctx    context.Context
}

type journalRun struct {
	dir    string
	engine string
	native string
	stop   func()
}

func newJournalWatch(bus *Bus, root string, log io.Writer) *journalWatch {
	if log == nil {
		log = io.Discard
	}
	return &journalWatch{
		bus: bus, root: root, log: log,
		runs: map[string]journalRun{}, active: map[string]journalRun{},
	}
}

// setActive replaces the watched set with the non-terminal managed sessions.
// Sessions that ended are removed; a watch that could not be added yet (the
// directory does not exist) is retried on the next refresh.
func (j *journalWatch) setActive(sessions []session.Session) {
	next := make(map[string]journalRun, len(sessions))
	for _, s := range sessions {
		if session.Terminal(s.Status) || len(next) >= maxJournalWatches {
			continue
		}
		next[s.ID] = journalRun{dir: filepath.Join(j.root, s.ID), engine: s.Engine, native: s.NativeID}
	}

	j.mu.Lock()
	j.active = next
	var stops []func()
	if j.events != nil {
		stops = j.syncLocked()
	}
	j.mu.Unlock()
	// Stopping a forwarder can wait for it to finish a send, and the consumer
	// needs mu to look the run up, so the wait happens outside the lock.
	for _, stop := range stops {
		stop()
	}
}

// syncLocked adds and removes session subscriptions so they match active. The
// caller holds mu and a watch is running. Removed subscriptions are returned
// for the caller to stop after unlocking.
func (j *journalWatch) syncLocked() []func() {
	for id, run := range j.active {
		if _, ok := j.runs[id]; ok {
			continue
		}
		stop := j.subscribeLocked(run.dir)
		if stop == nil {
			// The directory does not exist yet; the next managed pass tries
			// again instead of holding a subscription that never fires.
			continue
		}
		run.stop = stop
		j.runs[id] = run
	}
	var stops []func()
	for id, run := range j.runs {
		if _, ok := j.active[id]; ok {
			continue
		}
		stops = append(stops, run.stop)
		delete(j.runs, id)
	}
	return stops
}

// subscribeLocked forwards one directory's shared-watch notices into the
// loop's feed. The shared watcher costs one descriptor per directory however
// many readers subscribe to it.
func (j *journalWatch) subscribeLocked(dir string) func() {
	wake, cancel := journalwatch.Shared().Subscribe(dir, nil)
	if wake == nil {
		cancel()
		return nil
	}
	done := make(chan struct{})
	ctx, events := j.ctx, j.events
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case event, ok := <-wake:
				if !ok {
					return
				}
				select {
				case events <- event:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// run watches until ctx ends. The shared watcher recreates itself after a
// failure, so the loop itself only follows the daemon's lifetime.
func (j *journalWatch) run(ctx context.Context) {
	if err := j.watch(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintln(j.log, "journal watch:", err)
	}
}

// watch follows the state root, its receipt inbox and every active session
// directory until ctx ends.
func (j *journalWatch) watch(ctx context.Context) error {
	events := make(chan journalwatch.Event, 64)
	// The inbox is where a finished turn's receipt lands. Creating it before
	// subscribing means the first completion of a fresh state directory is
	// noticed, not just the ones after a fallback pass made the directory.
	receipts := filepath.Join(j.root, session.ReceiptsDir)
	if err := os.MkdirAll(receipts, 0700); err != nil {
		fmt.Fprintln(j.log, "journal watch:", err)
	}
	forward := func(dir string) (func(), chan struct{}) {
		wake, cancel := journalwatch.Shared().Subscribe(dir, nil)
		done := make(chan struct{})
		if wake == nil {
			// The directory cannot be watched; the fallback tick covers it.
			close(done)
			return cancel, done
		}
		go func() {
			defer close(done)
			for {
				select {
				case <-ctx.Done():
					return
				case event, ok := <-wake:
					if !ok {
						return
					}
					select {
					case events <- event:
					case <-ctx.Done():
						return
					}
				}
			}
		}()
		return cancel, done
	}
	rootCancel, rootDone := forward(j.root)
	receiptsCancel, receiptsDone := forward(receipts)
	j.mu.Lock()
	j.ctx, j.events = ctx, events
	stops := j.syncLocked()
	j.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
	defer func() {
		rootCancel()
		<-rootDone
		receiptsCancel()
		<-receiptsDone
		j.mu.Lock()
		stops := make([]func(), 0, len(j.runs))
		for _, run := range j.runs {
			stops = append(stops, run.stop)
		}
		clear(j.runs)
		if j.events == events {
			j.ctx, j.events = nil, nil
		}
		j.mu.Unlock()
		for _, stop := range stops {
			stop()
		}
	}()

	pending := map[string][]string{}
	listPending := false
	completionsPending := false
	var batchStart time.Time
	var timer *time.Timer
	var timerC <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	arm := func() {
		now := time.Now()
		if batchStart.IsZero() {
			batchStart = now
		}
		wait := journalDebounce
		if remaining := journalMaxWait - now.Sub(batchStart); remaining < wait {
			wait = max(remaining, time.Millisecond)
		}
		if timer == nil {
			timer = time.NewTimer(wait)
			timerC = timer.C
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(wait)
	}
	flush := func() {
		timer, timerC = nil, nil
		batchStart = time.Time{}
		keys := make([]string, 0, len(pending)*2)
		for _, runKeys := range pending {
			keys = append(keys, runKeys...)
		}
		pending = map[string][]string{}
		if len(keys) > 0 {
			// The transcript grew; the session row did not change.
			j.bus.PublishConversation(keys...)
		}
		if completionsPending {
			completionsPending = false
			// A finished turn changes the row's last event, so the list feed
			// and the completion reader both look again.
			j.bus.PublishList()
		}
		if listPending {
			listPending = false
			// A session this daemon did not start appeared (or vanished) in
			// the state directory, so its row is new.
			j.bus.PublishList()
		}
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case event := <-events:
			if j.receiptEvent(event.Name) {
				completionsPending = true
				arm()
				continue
			}
			if j.newSessionDir(event) {
				// The directory watch for it is added by the next managed pass,
				// which this list notice wakes.
				listPending = true
				arm()
				continue
			}
			id, run, ok := j.runFor(event.Name)
			if !ok {
				continue
			}
			if _, seen := pending[id]; !seen {
				pending[id] = journalKeys(id, run)
			}
			arm()
		case <-timerC:
			flush()
		}
	}
}

// receiptEvent reports a change in the inbox of finished turns. The drain
// moves the receipt into the store, so this is the completion's only wake.
func (j *journalWatch) receiptEvent(name string) bool {
	return filepath.Dir(filepath.Clean(name)) == filepath.Join(j.root, session.ReceiptsDir)
}

// newSessionDir reports a session directory created directly in the state
// root. The names are generated by the session manager, so this is how a run
// started by something other than this daemon becomes visible.
func (j *journalWatch) newSessionDir(event journalwatch.Event) bool {
	if !event.Create {
		return false
	}
	name := filepath.Clean(event.Name)
	if filepath.Dir(name) != filepath.Clean(j.root) || !sessionDirName.MatchString(filepath.Base(name)) {
		return false
	}
	info, err := os.Stat(name)
	return err == nil && info.IsDir()
}

func (j *journalWatch) runFor(name string) (string, journalRun, bool) {
	dir := filepath.Dir(filepath.Clean(name))
	id := filepath.Base(dir)
	if dir != filepath.Join(j.root, id) {
		return "", journalRun{}, false
	}
	j.mu.Lock()
	run, ok := j.runs[id]
	j.mu.Unlock()
	return id, run, ok
}

// journalKeys names both the managed run and its native conversation, since a
// client may address either. The run ID is the conversation ID of the first
// run; a resumed run is reached through its native ID.
func journalKeys(id string, run journalRun) []string {
	keys := []string{id}
	if run.native != "" {
		keys = append(keys, run.engine+":"+run.native)
	}
	return keys
}
