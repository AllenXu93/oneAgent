//go:build darwin || linux

package session

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/turnreview"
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

// compactDeadline is how long a compaction that started for a hold ending at holdUntil
// may take. It gets the rest of the TTL, or at least the fixed bound, so a compaction
// that started just before the TTL ran out is not cut off at once.
func compactDeadline(holdUntil time.Time, limit time.Duration) time.Duration {
	if remaining := time.Until(holdUntil); remaining > limit {
		return remaining
	}
	return limit
}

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
	// logged counts inputs already in the transcript that became queued turns.
	logged map[string]int

	// queueSteer serializes explicit steering, queueing an input, and picking the next
	// turn, so a message is never appended after the worker has decided to exit.
	queueSteer sync.Mutex
	mu         sync.Mutex
	active     *engine.Turn
	// activeID names the running turn, and turnCancel ends it on request. turnDone
	// closes once its result is saved, so a cancel can answer with it.
	activeID   string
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

// resting says how a session with nothing queued reports the turn that last ran.
// A deadline or a start another process refused (it owns the conversation) is not
// a failure of the session; only an error after the turn began is.
func (w *worker) resting() (status, errText, reason string) {
	switch {
	case w.lastTimeout:
		// The deadline ended the turn; the session itself is still usable.
		return StatusIncomplete, "", store.ReasonTimeout
	case w.lastBusy:
		// Another process held the conversation, so this send never ran.
		return StatusIncomplete, "", store.ReasonBusy
	case w.lastErr != nil:
		return StatusFailed, w.lastErr.Error(), ""
	default:
		return StatusCompleted, "", ""
	}
}

// next returns the turn to run: one a dead worker left behind, or the next in the
// queue. With nothing left it writes the resting state. It holds queueSteer and w.mu
// so that input either queues before this check or is told to retry after it.
func (w *worker) next() (active *ActiveTurn, current Session, err error) {
	w.queueSteer.Lock()
	defer w.queueSteer.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err = update(w.root, w.id, func(s *Session) error {
		switch {
		case w.stopping || s.Status == StatusCancelled:
			w.stopping = true
			// Written before the status is saved: a reader that sees the session
			// cancelled and then reads the transcript must find this.
			if dropped := len(s.Queue); dropped > 0 {
				w.event(engine.Event{Type: engine.TypeNotice, Text: droppedNotice(dropped)})
			}
			s.cancel()
		case s.Active != nil:
			if s.Active.ID == "" {
				// A turn saved before turns had IDs.
				s.Active.ID = newTurnID()
			}
			s.TurnID = s.Active.ID
			turn := *s.Active
			active = &turn
		case len(s.Queue) > 0:
			s.Turns++
			job := s.Queue[0]
			turnID := job.TurnID
			if turnID == "" {
				// A job queued before turns had IDs, or by an older manager.
				turnID = newTurnID()
			}
			turn := ActiveTurn{
				N: s.Turns, ID: turnID, Kind: job.Kind, TurnSpec: job.TurnSpec,
				Send: s.ImportPrompt, Started: time.Now().UTC(),
			}
			s.Queue, s.ImportPrompt = s.Queue[1:], ""
			s.Active = &turn
			s.TurnID = turn.ID
			copied := turn
			active = &copied
		case w.ran || s.Status == StatusInProgress:
			s.Status, s.Error, s.IncompleteReason = w.resting()
		}
		if active != nil {
			s.Status, s.Error, s.Phase, s.IncompleteReason = StatusInProgress, "", "", ""
			s.WorkerPID = os.Getpid()
		}
		// The turn runs with what the session says now, so a switch between turns applies.
		current = *s
		return nil
	})
	if err != nil {
		return nil, current, err
	}
	if active == nil {
		w.closing = true
	}
	return active, current, nil
}

func (w *worker) runTurn(ctx context.Context, session Session, active ActiveTurn) {
	dir := filepath.Join(w.dir, "turns", fmt.Sprint(active.N))
	// The worker process was started with the session's filtered environment, so its
	// own is the base. Settings and the turn add to it; nothing else does.
	env := engine.MergeEnv(os.Environ(), session.Env, active.Env, map[string]string{
		SessionIDEnv: session.ID, StateDirEnv: w.root,
	})
	additionalDirs := additionalWorkspaceDirs(w.root, session.Workspace, session.CWD)
	runtimeCtx := appendAdditionalDirsContext(active.RuntimeContext, additionalDirs)
	req := session.SessionSettings.request(engine.Request{
		Bin: session.Binary, CWD: session.CWD,
		Resume: session.NativeID, Prompt: active.Prompt, Images: active.Images, Env: env, Dir: dir, Name: session.Name,
		RuntimeContext: runtimeCtx,
		AdditionalDirs: additionalDirs,
		// Managed turns always ask for deltas; the worker publishes them to
		// followers and never writes them into the transcript.
		Deltas: true,
	})
	if active.WorkspaceRules != nil {
		req.WorkspaceRules = *active.WorkspaceRules
	}
	// A job queued before jobs had a kind still says so with its prompt.
	compact := active.Kind == JobCompact || active.Prompt == compactJob
	switch {
	case compact:
		req.Prompt = ""
		req.CompactPrompt = active.CompactPrompt
	case active.Send != "":
		req.Prompt = active.Send
	}
	// A fork's session has no native ID until its CLI reports the new one, so every
	// turn until then branches from ForkedFrom, at the same message. A failed first turn
	// therefore forks again instead of resuming, and can never write into the original
	// session or lose the point the branch was chosen for.
	if !compact && session.NativeID == "" && session.ForkedFrom != "" {
		req.Resume, req.Fork, req.ForkAt = session.ForkedFrom, true, session.ForkAt
	}
	skip := 0
	var err error
	if active.Proc.PID != 0 {
		proc := active.Proc
		req.Adopt = &proc
		skip, err = lastSeq(w.log.Name(), active.N)
	}
	// A turn with a finalizer keeps its CLI alive after the result. The TTL starts when
	// the result is out; a takeover worker keeps what is left of it and adopts the CLI
	// only if it is still there to be held.
	holdWanted := false
	if active.Finalizer != "" && !compact {
		// A fresh CLI can be held; an adopted one only while it is still running and
		// its TTL has not passed.
		holdWanted = req.Adopt == nil ||
			active.Proc.Alive() && (active.HeldUntil.IsZero() || time.Until(active.HeldUntil) > 0)
	}
	req.Hold = holdWanted
	w.logMu.Lock()
	w.turn, w.turnID, w.seq, w.skip = active.N, active.ID, 0, skip
	w.lastParsedError = ""
	w.logMu.Unlock()
	// A turn gets its own context so cancel can end it without ending the worker.
	turnCtx, cancelTurn := context.WithCancel(ctx)
	defer cancelTurn()
	done := make(chan struct{})
	w.mu.Lock()
	w.activeID, w.turnCancel, w.turnDone, w.cancelled = active.ID, cancelTurn, done, ""
	w.mu.Unlock()
	// The deadline ends the turn even when no host is watching. It is saved with the
	// turn, so a takeover worker honors the same time.
	if !active.Deadline.IsZero() {
		timer := time.AfterFunc(time.Until(active.Deadline), func() {
			w.mu.Lock()
			if w.activeID == active.ID {
				w.timedOut = active.ID
			}
			cancel := w.turnCancel
			w.mu.Unlock()
			if cancel != nil {
				cancel()
			}
		})
		defer timer.Stop()
	}
	if req.Adopt == nil && !compact && !active.WaitingForWriter && !w.takeLogged(active.Prompt) {
		w.event(engine.Event{Type: engine.TypeUser, Text: engine.MessageWithImages(active.Prompt, active.Images)})
	}
	if err == nil {
		err = os.MkdirAll(dir, 0700)
	}
	var review *turnreview.Capture
	beginReview := func() {
		var reviewErr error
		review, reviewErr = turnreview.Begin(turnCtx, w.root, w.id, active.ID, session.CWD, req.Adopt != nil)
		if reviewErr != nil {
			fmt.Fprintln(w.stderr, "begin turn review:", reviewErr)
		}
	}
	var result engine.Result
	var live *engine.Turn
	if err != nil {
		result.Err = err
	} else {
		// The existing Codex writer can still edit files while resume waits.
		// Capture after resume succeeds and before the new turn starts.
		reviewAfterResume := !compact && session.Engine == "codex" && req.Resume != "" && !req.Fork && req.Adopt == nil
		if !compact && !reviewAfterResume {
			beginReview()
		}
		sink := engine.Sink{
			Event: w.parsedEvent,
			NativeID: func(id string) {
				w.save("save native ID", func(s *Session) { s.setNativeID(id) })
				if reviewAfterResume {
					beginReview()
				}
			},
			Proc: func(proc engine.Proc) {
				w.save("save process", func(s *Session) {
					if s.Active != nil {
						s.Active.Proc = proc
					}
				})
			},
		}
		turn, err := w.start(turnCtx, active, compact, req, sink)
		if err != nil {
			result.Err = err
		} else {
			w.mu.Lock()
			w.active, live = turn, turn
			w.mu.Unlock()
			result = <-turn.Done
		}
	}
	w.mu.Lock()
	cancelled := w.cancelled == active.ID
	timedOut := w.timedOut == active.ID
	w.active, w.activeID, w.turnCancel = nil, "", nil
	w.timedOut = ""
	w.ran = true
	stopping := w.stopping
	// A cancelled turn is not a failure of the session: the next message continues it.
	// Neither is one that reached its deadline, or one another process refused to let
	// start because it owns the conversation.
	busy := errors.Is(result.Err, engine.ErrSessionBusy)
	w.lastErr = result.Err
	w.lastTimeout = timedOut
	w.lastBusy = busy
	if cancelled || timedOut || busy {
		w.lastErr = nil
	}
	w.mu.Unlock()
	// A finalizer keeps the turn pending with its CLI alive. When the CLI could not be
	// kept, the record says expired so the host can still compact it as a new turn.
	status, kind := turnStatus(active, result, cancelled, timedOut, stopping)
	holdFor, holdUntil := time.Duration(0), time.Time{}
	willHold := holdWanted && result.Err == nil && !cancelled && !timedOut && !stopping &&
		live != nil && live.Held != nil
	if willHold {
		// A takeover keeps the deadline the first worker set; a fresh turn starts its
		// TTL now that the result is out.
		holdUntil = active.HeldUntil
		if holdUntil.IsZero() {
			ttl := active.FinalizerTTL
			if ttl == 0 {
				ttl = DefaultFinalizerTTL
			}
			holdUntil = time.Now().Add(ttl)
		}
		holdFor = time.Until(holdUntil)
		willHold = holdFor > 0
	}
	var finalizer *FinalizerRecord
	if active.Finalizer != "" && result.Err == nil && !cancelled && !timedOut && !stopping &&
		(status == StatusCompleted || status == StatusIncomplete) {
		state := FinalizerStateExpired
		if willHold {
			state = FinalizerStateHeld
		}
		finalizer = &FinalizerRecord{Name: active.Finalizer, State: state}
	}
	// Saved before the session says the turn ended: a host that sees it resting can
	// read the result. Closing done tells a waiting cancel that it is there.
	saved := turnResultOf(active, result, status, kind, finalizer)
	var receipt *CompletionReceipt
	if !compact && (status == StatusCompleted || status == StatusFailed) {
		receipt = &CompletionReceipt{ManagedID: w.id, Engine: session.Engine,
			NativeID: firstOf(result.NativeID, session.NativeID), Title: firstOf(session.Name, session.Title),
			TurnID: saved.ID, Status: saved.Status, FinishedAt: saved.Finished}
	}
	if err := appendWorkerResult(w.root, w.id, saved, receipt); err != nil {
		fmt.Fprintln(w.stderr, "save turn result:", err)
	}
	// A cancelled turn still has an endpoint. Finish before the worker can
	// start another turn, even when its execution context was cancelled.
	if review != nil {
		if err := review.Finish(context.WithoutCancel(ctx)); err != nil {
			fmt.Fprintln(w.stderr, "finish turn review:", err)
		}
	}
	var hold *heldTurn
	if willHold {
		hold = &heldTurn{turnID: active.ID, cli: live.Held, holdUntil: holdUntil, done: make(chan struct{}), release: make(chan struct{})}
		w.mu.Lock()
		w.held = hold
		w.mu.Unlock()
		w.save("hold this turn", func(s *Session) {
			s.Status = StatusHeld
			if s.Active != nil {
				s.Active.Held = true
				s.Active.HeldUntil = holdUntil
			}
		})
	}
	w.mu.Lock()
	w.turnDone = nil
	w.mu.Unlock()
	close(done)
	if result.Err != nil && !stopping && !cancelled && !timedOut {
		w.logMu.Lock()
		if message := result.Err.Error(); message != w.lastParsedError {
			w.writeLocked(engine.Event{Type: engine.TypeError, Text: message})
		}
		w.logMu.Unlock()
	}
	if hold != nil {
		w.waitHold(ctx, hold, holdFor)
	}
	var used string
	w.save("end this turn", func(s *Session) {
		s.Active = nil
		if result.Err == nil && !compact {
			used = s.noteUsed(session.Model, session.Effort, result)
		}
	})
	if used != "" {
		w.event(engine.Event{Type: engine.TypeNotice, Text: used})
	}
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(w.stderr, "clean up this turn's files:", err)
	}
}

func (w *worker) start(ctx context.Context, active ActiveTurn, compact bool, req engine.Request, sink engine.Sink) (*engine.Turn, error) {
	if compact {
		compactor, ok := w.engine.(engine.Compactor)
		if !ok {
			return nil, fmt.Errorf("%s does not support compaction", w.engine.ID())
		}
		return compactor.Compact(ctx, req, sink)
	}
	if w.engine.ID() != "codex" || req.Adopt != nil {
		return w.engine.Start(ctx, req, sink)
	}

	const retryWindow = time.Minute
	started := active.Started
	if started.IsZero() {
		started = time.Now()
	}
	retryUntil := started.Add(retryWindow)
	retryDelay := 2 * time.Second
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if active.WaitingForWriter && !time.Now().Before(retryUntil) {
			return nil, fmt.Errorf("等待 Codex 释放写入权超时，消息未发送: %w", engine.ErrSessionBusy)
		}
		turn, err := w.engine.Start(ctx, req, sink)
		if err == nil && active.WaitingForWriter {
			w.event(engine.Event{Type: engine.TypeNotice, Text: "Codex 已释放写入权，消息已自动发送。"})
		}
		// Codex returns this only for a rejected thread/resume, before turn/start.
		if !errors.Is(err, engine.ErrSessionBusy) || ctx.Err() != nil {
			return turn, err
		}
		if !active.WaitingForWriter {
			w.event(engine.Event{
				Type: engine.TypeNotice, Kind: engine.NoticeWriterBusy,
				Text: fmt.Sprintf("Codex 持有此会话的写入权，正在重试（最多 %d 秒）。", int(retryWindow/time.Second)),
			})
		}
		// The rejected app-server has exited. A replacement worker can safely
		// retry with no process to adopt until the next app-server starts.
		_, err = update(w.root, w.id, func(s *Session) error {
			if s.Active == nil || s.Active.ID != active.ID {
				return context.Canceled
			}
			s.Active.Proc = engine.Proc{}
			s.Active.WaitingForWriter = true
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("save turn waiting for Codex: %w", err)
		}
		active.WaitingForWriter = true
		timer := time.NewTimer(min(retryDelay, time.Until(retryUntil)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		retryDelay = min(2*retryDelay, 15*time.Second)
	}
}

func (w *worker) takeLogged(text string) bool {
	w.logMu.Lock()
	defer w.logMu.Unlock()
	if w.logged[text] == 0 {
		return false
	}
	w.logged[text]--
	return true
}

func (w *worker) markLogged(text string) {
	w.logMu.Lock()
	defer w.logMu.Unlock()
	if w.logged == nil {
		w.logged = map[string]int{}
	}
	w.logged[text]++
}

func (w *worker) save(what string, change func(*Session)) {
	_, err := update(w.root, w.id, func(s *Session) error {
		change(s)
		return nil
	})
	if err != nil {
		fmt.Fprintln(w.stderr, what+":", err)
	}
}

// parsedEvent numbers a CLI event and skips those an earlier worker already wrote.
// Delta events are live-only: they belong to no transcript and take no Seq. They go to
// the hosts following this worker, if any.
func (w *worker) parsedEvent(event engine.Event) {
	switch event.Type {
	case engine.TypeAssistantDelta, engine.TypeThinkingDelta:
		w.logMu.Lock()
		event.Time = time.Now().UTC()
		event.Turn, event.TurnID = w.turn, w.turnID
		w.logMu.Unlock()
		w.publish(event)
		return
	}
	w.logMu.Lock()
	defer w.logMu.Unlock()
	if event.Type == engine.TypeError {
		w.lastParsedError = event.Text
	}
	w.seq++
	if w.seq <= w.skip {
		return
	}
	event.Seq = w.seq
	w.writeLocked(event)
}

// event writes an entry that does not come from parsing CLI output.
func (w *worker) event(event engine.Event) {
	w.logMu.Lock()
	defer w.logMu.Unlock()
	w.writeLocked(event)
}

// writeLocked appends to the transcript. A write failure must not end a running turn.
func (w *worker) writeLocked(event engine.Event) {
	event.Time = time.Now().UTC()
	event.Turn, event.TurnID = w.turn, w.turnID
	data, err := json.Marshal(engine.Trim(event))
	if err != nil {
		fmt.Fprintln(w.stderr, "encode event:", err)
		return
	}
	if _, err = w.log.Write(append(data, '\n')); err != nil {
		fmt.Fprintln(w.stderr, "write event:", err)
		return
	}
	if event.StreamID != "" && (event.Type == engine.TypeAssistant || event.Type == engine.TypeThinking) {
		w.subMu.Lock()
		w.drafts = slices.DeleteFunc(w.drafts, func(draft engine.Event) bool { return draft.StreamID == event.StreamID })
		w.subMu.Unlock()
	}
}

func (w *worker) stop() {
	w.mu.Lock()
	w.stopping = true
	w.mu.Unlock()
	w.cancel()
}

func (w *worker) handle(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	var req message
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return
	}
	var resp reply
	switch req.Type {
	case "input":
		resp = w.input(req)
	case "cancel":
		resp = w.cancelTurn(req.TurnID)
	case "reply_action":
		resp = w.replyAction(req)
	case "boundary":
		resp = w.boundaryTurn(req.TurnID)
	case "compact":
		resp = w.compactTurn(req.TurnID)
	case "release":
		resp = w.releaseTurn(req.TurnID)
	case "follow":
		// The connection stays open: the reply, then one event per line until the
		// worker or the host closes it.
		w.follow(conn, req)
		return
	case "stop":
		w.stop()
		select {
		case <-w.done:
		case <-time.After(stopWait):
			resp.Error = "stop has not finished; run show later"
		}
		if session, err := readSession(w.root, w.id); err == nil {
			resp.Session = &session
		}
	default:
		resp.Error = "unsupported control message"
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_ = json.NewEncoder(conn).Encode(resp)
}

// follow streams this worker's live delta events to one host. The subscription starts
// with the reply, so a host that missed the reply still gets every event after it. A
// turn ID narrows it to that turn; an empty one follows every turn until the worker
// exits.
func (w *worker) follow(conn net.Conn, req message) {
	sub := &deltaSub{turnID: req.TurnID, ch: make(chan engine.Event, 256)}
	w.subMu.Lock()
	if w.subs == nil {
		w.subs = map[*deltaSub]struct{}{}
	}
	w.subs[sub] = struct{}{}
	if req.DraftSnapshot {
		for _, event := range w.drafts {
			if req.TurnID == "" || event.TurnID == req.TurnID {
				sub.ch <- event
			}
		}
	}
	w.subMu.Unlock()
	defer func() {
		w.subMu.Lock()
		delete(w.subs, sub)
		w.subMu.Unlock()
	}()
	_ = conn.SetDeadline(time.Time{})
	encode := json.NewEncoder(conn)
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := encode.Encode(reply{Mode: "follow"}); err != nil {
		return
	}
	disconnected := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, conn)
		close(disconnected)
	}()
	for {
		select {
		case <-w.done:
			return
		case <-disconnected:
			return
		case event := <-sub.ch:
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := encode.Encode(event); err != nil {
				return
			}
		}
	}
}

// publish hands a delta to every follower that asked for its turn. A follower that
// cannot keep up loses deltas rather than stalling the CLI: they are live-only, and
// the complete event that follows replaces them.
func (w *worker) publish(event engine.Event) {
	w.subMu.Lock()
	defer w.subMu.Unlock()
	if event.StreamID != "" {
		if len(w.drafts) > 0 && w.drafts[0].TurnID != event.TurnID {
			w.drafts = nil
		}
		index := slices.IndexFunc(w.drafts, func(draft engine.Event) bool { return draft.StreamID == event.StreamID })
		if index < 0 {
			if len(w.drafts) >= 8 {
				w.drafts = w.drafts[1:]
			}
			snapshot := event
			snapshot.DeltaSnapshot = true
			snapshot.Text = snapshot.Text[:min(len(snapshot.Text), 32<<10)]
			w.drafts = append(w.drafts, snapshot)
		} else if remaining := 32<<10 - len(w.drafts[index].Text); remaining > 0 {
			w.drafts[index].Text += event.Text[:min(len(event.Text), remaining)]
		}
	}
	for sub := range w.subs {
		if sub.turnID != "" && sub.turnID != event.TurnID {
			continue
		}
		select {
		case sub.ch <- event:
		default:
		}
	}
}

func (w *worker) input(req message) reply {
	turnID := req.TurnID
	if req.FromQueue {
		w.queueSteer.Lock()
		defer w.queueSteer.Unlock()
		s, err := readSession(w.root, w.id)
		if err != nil {
			return reply{Error: err.Error()}
		}
		var job *Job
		for i := range s.Queue {
			if s.Queue[i].TurnID == turnID {
				job = &s.Queue[i]
				break
			}
		}
		if job == nil {
			return reply{Error: "this message is no longer queued"}
		}
		if !job.steerable() {
			return reply{Error: "this message needs a turn of its own"}
		}
		req.Kind, req.TurnSpec = job.Kind, job.TurnSpec
	}
	if turnID == "" {
		turnID = newTurnID()
	}
	w.mu.Lock()
	if w.closing {
		w.mu.Unlock()
		return reply{Retry: true}
	}
	turn, activeID := w.active, w.activeID
	w.mu.Unlock()
	logged := false
	// A steered message joins the process already running, so anything that belongs to
	// its turn alone cannot take effect; such a message waits for a turn of its own.
	// A message cannot join the turn it already is: that is a steer of a queued
	// message that has since started, and joining it would run the prompt twice.
	if turn != nil && turn.Steer != nil && !req.Queue && req.Kind != JobCompact &&
		req.TurnSpec.Steerable() && turnID != activeID {
		// Record it first, or the CLI's answer can land in the transcript before it.
		w.event(engine.Event{Type: engine.TypeUser, Text: req.Prompt})
		logged = true
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := turn.Steer(ctx, req.Prompt)
		cancel()
		if err == nil {
			// The message now belongs to the running turn; its own queue entry,
			// if it was queued, must not run a second time.
			_, _ = update(w.root, w.id, func(s *Session) error {
				for i, job := range s.Queue {
					if job.TurnID == turnID {
						s.Queue = append(s.Queue[:i], s.Queue[i+1:]...)
						break
					}
				}
				return nil
			})
			return reply{Mode: "steered", TurnID: activeID}
		}
	}
	// Steering failed or is unsupported: this becomes the next turn. A turn ID that
	// already has its result is a retry of a message whose answer was lost; queueing it
	// again would run it twice.
	if w.savedTurn(turnID) != nil {
		return reply{Mode: "done", TurnID: turnID}
	}
	// Queueing must be atomic with next() looking for work: next() holds queueSteer
	// while it checks the queue and decides to close, so taking the same lock here
	// means this message either lands before that check and the same worker runs it,
	// or the check has already closed the worker and Retry makes the sender start a
	// new one. Without it, a message appended just after the check would wait in the
	// queue with no worker left to run it. A FromQueue input already holds the lock.
	if !req.FromQueue {
		w.queueSteer.Lock()
		defer w.queueSteer.Unlock()
	}
	w.mu.Lock()
	if w.closing {
		w.mu.Unlock()
		return reply{Retry: true}
	}
	hold := w.held
	if logged {
		w.markLogged(req.Prompt)
	}
	w.mu.Unlock()
	if req.FromQueue {
		return reply{Mode: "queued", TurnID: turnID}
	}
	queued := false
	if _, err := update(w.root, w.id, func(s *Session) error {
		// A turn ID the session already runs or holds is the same message again, not a
		// second turn: the sender may have missed the earlier answer.
		if s.Active != nil && s.Active.ID == turnID || hasQueuedTurn(s.Queue, turnID) {
			queued = true
			return nil
		}
		s.Queue = append(s.Queue, Job{
			TurnID: turnID, Kind: req.Kind, SeparateTurn: req.SeparateTurn, TurnSpec: req.TurnSpec,
		})
		return nil
	}); err != nil {
		return reply{Error: err.Error()}
	}
	if queued {
		return reply{Mode: "queued", TurnID: turnID}
	}
	// A message for a held turn takes the session on: the CLI is let go, and this
	// message runs next. A compaction in progress finishes first, which can take
	// minutes, so the sender is answered now: the message is queued either way, and
	// Manager.enqueue recognises a turn ID it already has if the reply is lost.
	if hold != nil {
		go w.dropHold(hold)
	}
	return reply{Mode: "queued", TurnID: turnID}
}

// cancelTurn ends one turn: the running one, or one still in the queue. The session
// keeps running, and the turns after it still run. It answers with the saved result.
func (w *worker) cancelTurn(turnID string) reply {
	if turnID == "" {
		return reply{Error: "a turn ID is required"}
	}
	w.mu.Lock()
	if w.closing {
		w.mu.Unlock()
		return reply{Retry: true}
	}
	// A held turn already has its result; cancelling it ends the hold, not the result.
	if h := w.held; h != nil && h.turnID == turnID {
		w.mu.Unlock()
		w.dropHold(h)
		select {
		case <-h.done:
		case <-time.After(stopWait):
		}
		return reply{Turn: w.savedTurn(turnID)}
	}
	running := w.activeID == turnID && w.turnDone != nil
	cancel, done := w.turnCancel, w.turnDone
	if running {
		w.cancelled = turnID
	}
	w.mu.Unlock()
	if running {
		if cancel != nil {
			cancel()
		}
		select {
		case <-done:
		case <-time.After(stopWait):
			return reply{Error: "the turn has not stopped yet; read it later"}
		}
		return reply{Turn: w.savedTurn(turnID)}
	}
	// Not running: it may still be waiting in the queue.
	var removed bool
	var result TurnResult
	session, err := update(w.root, w.id, func(s *Session) error {
		for i, job := range s.Queue {
			if job.TurnID == turnID {
				s.Queue = append(s.Queue[:i], s.Queue[i+1:]...)
				removed = true
				result = TurnResult{ID: turnID, Status: StatusCancelled, Finished: time.Now().UTC(), Labels: job.Labels}
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return reply{Error: err.Error()}
	}
	if !removed {
		// It may have finished just before this arrived; cancelling it twice is not an
		// error if its result is there.
		if result := w.savedTurn(turnID); result != nil {
			return reply{Turn: result}
		}
		return reply{Error: "no running or queued turn " + turnID}
	}
	if err := appendTurnResult(w.root, w.id, result); err != nil {
		return reply{Error: err.Error()}
	}
	return reply{Turn: &result, Session: &session}
}

// waitHold keeps the CLI alive for the host's finalizer, then ends it. Whoever gets
// here first decides the outcome: a handler that compacted or released marks hostDone;
// a TTL or a takeover that gave up marks the turn expired.
func (w *worker) waitHold(ctx context.Context, h *heldTurn, d time.Duration) {
	// A message that arrived just before the hold was set has no handler to drop the
	// hold for it: take the session on instead of waiting out the TTL.
	if session, err := readSession(w.root, w.id); err == nil && len(session.Queue) > 0 {
		w.dropHold(h)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-h.release:
	case <-ctx.Done():
	case <-timer.C:
		w.mu.Lock()
		compacting, end := h.compacting, h.compactEnd
		w.mu.Unlock()
		if compacting {
			// A compaction already owns the connection; let it finish.
			<-end
		}
	}
	expired := false
	w.mu.Lock()
	if !h.hostDone && !h.expired {
		h.expired, expired = true, true
	}
	w.mu.Unlock()
	if expired {
		w.expireTurnResult(h.turnID)
	}
	h.cli.Close()
	w.save("end the hold", func(s *Session) {
		if s.Status == StatusHeld {
			s.Status = StatusInProgress
		}
		if s.Active != nil {
			s.Active.Held = false
		}
	})
	w.mu.Lock()
	w.held = nil
	w.mu.Unlock()
	close(h.done)
}

// expireTurnResult records that the CLI went before the host ran the finalizer, so the
// next reconciliation pass sees it and can compact as a new turn.
func (w *worker) expireTurnResult(turnID string) {
	if err := updateTurnResult(w.root, w.id, turnID, func(r *TurnResult) {
		if r.Finalizer != nil {
			r.Finalizer.State = FinalizerStateExpired
		}
	}); err != nil {
		fmt.Fprintln(w.stderr, "save expired finalizer:", err)
	}
}

// dropHold ends a hold the host did not finish: a message took the session on, or the
// turn was cancelled. A compaction in progress finishes first.
func (w *worker) dropHold(h *heldTurn) {
	w.mu.Lock()
	if h.compacting {
		end := h.compactEnd
		w.mu.Unlock()
		<-end
		return
	}
	if h.hostDone || h.expired {
		w.mu.Unlock()
		h.signalRelease()
		return
	}
	h.expired = true
	w.mu.Unlock()
	w.expireTurnResult(h.turnID)
	h.signalRelease()
}

// heldTurn returns the turn whose CLI is held, or nil.
func (w *worker) heldTurn() *heldTurn {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.held
}

// notHeld answers a finalizer request for a turn that is no longer held: finishing a
// finalizer twice is not an error, so it returns the saved record. A turn that is still
// running is different: its CLI is not held yet.
func (w *worker) notHeld(turnID string) reply {
	w.mu.Lock()
	running := w.activeID == turnID
	w.mu.Unlock()
	if running {
		return reply{Error: "the turn is not held"}
	}
	if result := w.savedTurn(turnID); result != nil {
		if result.Finalizer != nil && result.Finalizer.State == FinalizerStateHeld {
			// The result is out but this worker has not taken the turn over yet, so
			// its CLI is not held here. The host reconciles again in a moment.
			return reply{Error: "the turn is not held yet"}
		}
		session, _ := readSession(w.root, w.id)
		return reply{Mode: "done", Turn: result, Session: &session}
	}
	return reply{Error: "the turn is not held"}
}

// boundaryTurn answers what a held turn's CLI knows about its own state.
func (w *worker) boundaryTurn(turnID string) reply {
	h := w.heldTurn()
	if h == nil || h.turnID != turnID {
		return reply{Error: "the turn is not held"}
	}
	// The engine fills the boundary even when it reports an error, marking it Busy.
	boundary, _ := h.cli.Boundary(context.Background())
	return reply{Boundary: &boundary}
}

// compactTurn compacts on the held connection and records the outcome with the turn.
// The hold ends when the CLI confirms the compaction or fails. A compaction that runs
// too long is cut off and recorded as expired, so a CLI that hangs cannot keep the turn
// held forever and the host can retry later. A second request waits for the first.
func (w *worker) compactTurn(turnID string) reply {
	for {
		w.mu.Lock()
		h := w.held
		if h == nil || h.turnID != turnID || h.hostDone || h.expired {
			w.mu.Unlock()
			return w.notHeld(turnID)
		}
		if h.compacting {
			end := h.compactEnd
			w.mu.Unlock()
			<-end
			continue
		}
		h.compacting = true
		h.compactEnd = make(chan struct{})
		end := h.compactEnd
		limit := compactDeadline(h.holdUntil, compactLimit)
		w.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), limit)
		outcome := h.cli.Compact(ctx, func() error { return nil })
		timedOut := ctx.Err() != nil
		cancel()
		if timedOut && outcome.Failure == "" {
			outcome.Failure = "the compaction did not finish in time"
		}
		record := compactRecordOf(outcome)
		state := FinalizerStateDone
		if timedOut {
			// The CLI did not confirm, so the host finishes the turn later, as a new
			// compaction turn.
			state = FinalizerStateExpired
		}
		if err := updateTurnResult(w.root, w.id, turnID, func(r *TurnResult) {
			r.Compact = &record
			if r.Finalizer != nil {
				r.Finalizer.State = state
			}
		}); err != nil {
			fmt.Fprintln(w.stderr, "save compaction:", err)
		}
		w.mu.Lock()
		h.compacting = false
		h.hostDone = !timedOut
		h.expired = timedOut
		w.mu.Unlock()
		close(end)
		h.signalRelease()
		select {
		case <-h.done:
		case <-time.After(stopWait):
		}
		if timedOut {
			return reply{Error: outcome.Failure}
		}
		session, _ := readSession(w.root, w.id)
		return reply{Compact: &outcome, Session: &session, Turn: w.savedTurn(turnID)}
	}
}

// releaseTurn lets the held CLI exit and answers once it is gone. A second request, or
// one after the finalizer expired, returns the saved record.
func (w *worker) releaseTurn(turnID string) reply {
	for {
		w.mu.Lock()
		h := w.held
		if h == nil || h.turnID != turnID || h.hostDone || h.expired {
			w.mu.Unlock()
			return w.notHeld(turnID)
		}
		if h.compacting {
			end := h.compactEnd
			w.mu.Unlock()
			<-end
			continue
		}
		h.hostDone = true
		w.mu.Unlock()
		if err := updateTurnResult(w.root, w.id, turnID, func(r *TurnResult) {
			if r.Finalizer != nil {
				r.Finalizer.State = FinalizerStateDone
			}
		}); err != nil {
			fmt.Fprintln(w.stderr, "save finalizer:", err)
		}
		h.signalRelease()
		select {
		case <-h.done:
		case <-time.After(stopWait):
		}
		session, _ := readSession(w.root, w.id)
		return reply{Session: &session, Turn: w.savedTurn(turnID)}
	}
}

// savedTurn reads back a result that was just written.
func (w *worker) savedTurn(turnID string) *TurnResult {
	results, err := readTurnResults(w.root, w.id)
	if err != nil {
		return nil
	}
	for i := len(results) - 1; i >= 0; i-- {
		if results[i].ID == turnID {
			return &results[i]
		}
	}
	return nil
}
