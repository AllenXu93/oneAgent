//go:build darwin || linux

package session

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

const (
	// lockWait covers a previous worker that is finishing its last connections.
	lockWait = 15 * time.Second
	stopWait = 10 * time.Second
)

// compactLimit is the least time a compaction may take. A hold whose TTL is about to
// run out still lets an in-flight compaction finish, but a CLI that hangs no longer
// keeps the turn held forever: the compaction is cut off and the finalizer is recorded
// as expired, for the host to retry.
const compactLimit = 5 * time.Minute

// newTurnID names a turn the way a session is named: 12 random bytes in hex.
func newTurnID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("turn_%024x", time.Now().UnixNano())
	}
	return "turn_" + hex.EncodeToString(b[:])
}

// heldTurn is a turn whose result is out while its CLI stays alive for the host's
// finalizer. The run loop waits for the host to finish or for the TTL to run out; the
// socket handlers reach the same value through worker.held.
type heldTurn struct {
	turnID string
	cli    engine.Held
	// done closes once the CLI is closed and the hold is over.
	done chan struct{}
	// release asks the run loop to end the hold; it closes once.
	release chan struct{}
	// The rest is guarded by worker.mu. hostDone says the host ran the finalizer;
	// expired says the result was recorded as expired instead. compactEnd closes when
	// a running compaction finishes, and the hold waits for it before closing the CLI.
	hostDone   bool
	expired    bool
	compacting bool
	compactEnd chan struct{}
	// holdUntil is when the TTL runs out. A compaction started just before then gets at
	// least compactLimit.
	holdUntil time.Time
}

// signalRelease asks the run loop to end the hold. Calling it more than once is safe.
func (h *heldTurn) signalRelease() {
	select {
	case <-h.release:
	default:
		close(h.release)
	}
}

// worker drains a session's queue, one CLI turn at a time, then exits. It handles no
// signals on purpose: killing it leaves the CLI running for the next worker to take
// over. The only way to end a CLI is the stop command.
type worker struct {
	root, id, dir string
	stderr        io.Writer
	engine        engine.Driver
	cancel        context.CancelFunc
	done          chan struct{}

	logMu  sync.Mutex
	log    *os.File
	turn   int
	turnID string
	seq    int
	skip   int
	// lastParsedError includes replayed events so takeover also avoids duplicating it.
	lastParsedError string
	// pendingSteer holds the candidate user message followed by concurrent CLI events.
	pendingSteer  []engine.Event
	actionChanges []engine.Event // guarded by logMu, drained under metadata lock

	// queueSteer serializes explicit steering, queueing an input, and picking the next
	// turn, so a message is never appended after the worker has decided to exit.
	queueSteer sync.Mutex
	mu         sync.Mutex
	// A composer can wait for a single ephemeral suggestion for its turn.
	suggestions    map[string]*suggestionReader
	stopSuggestion context.CancelFunc
	active         *engine.Turn
	// activeID names the running turn, and turnCancel ends it on request. turnDone
	// closes once its result is saved, so a cancel can answer with it.
	activeID   string
	activeTier string
	turnCancel context.CancelFunc
	turnDone   chan struct{}
	// cancelled is the turn a cancel asked to end; its result is reported as cancelled
	// whatever the CLI said when it died. timedOut is the turn a deadline ended, reported
	// as incomplete with kind timeout.
	cancelled string
	timedOut  string
	ran       bool
	stopping  bool
	closing   bool
	lastErr   error
	// lastTimeout says the last turn ended at its deadline, so a session with nothing
	// else queued rests incomplete rather than failed.
	lastTimeout bool
	// lastBusy says the last turn could not start because another process holds the
	// conversation's writer. That is a refused send, not a broken session.
	lastBusy bool
	// held is a turn whose result is out while its CLI waits for the host's finalizer.
	held *heldTurn
	// subMu guards subs: follow connections that receive live delta events. The
	// transcript never holds them, so this is their only path to a host.
	subMu  sync.Mutex
	subs   map[*deltaSub]struct{}
	drafts []engine.Event
}

// deltaSub is one host following a worker's live deltas, optionally for one turn.
type deltaSub struct {
	turnID string
	ch     chan engine.Event
}

// WorkerParams says which session a worker process serves.
type WorkerParams struct {
	StateDir string
	ID       string
	// Log receives the worker's diagnostics.
	Log io.Writer
}

// ServeWorker is the body of a worker process: it runs the session's queued turns and
// returns when the queue is empty. ServeWorkerIfRequested runs it for a process the
// manager started. A second worker for the same session returns at once.
func ServeWorker(ctx context.Context, p WorkerParams) error {
	root, err := stateDir(p.StateDir)
	if err != nil {
		return err
	}
	id, stderr := p.ID, p.Log
	if stderr == nil {
		stderr = io.Discard
	}
	dir, err := sessionDir(root, id)
	if err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "worker.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if !acquire(lock) {
		// Another worker is alive and drains the same queue.
		return nil
	}
	if err = serve(ctx, root, id, dir, stderr); err != nil {
		// Leave Active in place: a later send starts a worker that can still adopt it.
		_, _ = update(root, id, func(s *Session) error {
			if s.Status != StatusCancelled {
				s.Status, s.Error = StatusFailed, err.Error()
			}
			return nil
		})
	}
	return err
}

func serve(parent context.Context, root, id, dir string, stderr io.Writer) error {
	session, err := readSession(root, id)
	if err != nil {
		return err
	}
	eng, err := engine.Lookup(session.Engine)
	if err != nil {
		return err
	}
	logPath := filepath.Join(dir, "events.jsonl")
	if err = repairLog(logPath); err != nil {
		return err
	}
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	path, err := socketPath(root, id)
	if err != nil {
		return err
	}
	// Holding the lock proves a socket left here belongs to a dead worker.
	_ = os.Remove(path)
	listener, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer os.Remove(path)
	defer listener.Close()
	if err = os.Chmod(path, 0600); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	w := &worker{root: root, id: id, dir: dir, stderr: stderr, engine: eng, cancel: cancel, done: make(chan struct{}), log: log}

	var handlers sync.WaitGroup
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			handlers.Add(1)
			go func() {
				defer handlers.Done()
				w.handle(conn)
			}()
		}
	}()

	for {
		active, current, err := w.next()
		if err != nil {
			fmt.Fprintln(stderr, "save state:", err)
			break
		}
		if active == nil {
			break
		}
		w.runTurn(ctx, current, *active)
	}
	close(w.done)
	_ = listener.Close()
	<-acceptDone
	handlers.Wait()
	return nil
}

func acquire(lock *os.File) bool {
	deadline := time.Now().Add(lockWait)
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return true
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// repairLog drops a line cut off by a killed worker, so appends start on a new line.
func repairLog(path string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	end := bytes.LastIndexByte(data, '\n') + 1
	if end == len(data) {
		return nil
	}
	return os.Truncate(path, int64(end))
}

// lastSeq finds how many of a turn's parsed events are already in the transcript.
func lastSeq(path string, turn int) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	base, _, _, err := logOffsets(f)
	f.Close()
	if err != nil {
		return 0, err
	}
	// Compaction only moves finished turns. The adopted turn is in the live tail.
	events, _, err := readEvents(path, base, 0)
	if err != nil {
		return 0, err
	}
	last := 0
	for _, event := range events {
		if event.Turn == turn {
			last = max(last, event.Seq)
		}
	}
	return last, nil
}
