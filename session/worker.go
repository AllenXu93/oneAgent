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
	"sync"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

const (
	// lockWait covers a previous worker that is finishing its last connections.
	lockWait = 15 * time.Second
	stopWait = 10 * time.Second
)

// newTurnID names a turn the way a session is named: 12 random bytes in hex.
func newTurnID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("turn_%024x", time.Now().UnixNano())
	}
	return "turn_" + hex.EncodeToString(b[:])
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
	// logged counts inputs already in the transcript that became queued turns.
	logged map[string]int

	mu     sync.Mutex
	active *engine.Turn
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
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	last := 0
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var event engine.Event
		if err = json.Unmarshal(line, &event); err != nil {
			return 0, err
		}
		if event.Turn == turn && event.Seq > last {
			last = event.Seq
		}
	}
	return last, nil
}

// next returns the turn to run: one a dead worker left behind, or the next in the
// queue. With nothing left it writes the resting state. It holds w.mu so that input
// either queues before this check or is told to retry after it.
func (w *worker) next() (active *ActiveTurn, current Session, err error) {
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
			switch {
			case w.lastTimeout:
				// The deadline ended the turn; the session itself is still usable.
				s.Status, s.Error, s.IncompleteReason = StatusIncomplete, "", store.ReasonTimeout
			case w.lastErr != nil:
				s.Status, s.Error, s.IncompleteReason = StatusFailed, w.lastErr.Error(), ""
			default:
				s.Status, s.Error, s.IncompleteReason = StatusCompleted, "", ""
			}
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
	env := engine.MergeEnv(engine.AgentEnv(), session.Env, active.Env)
	req := engine.Request{
		Bin: session.Binary, CWD: session.CWD, Model: session.Model, Effort: session.Effort,
		Resume: session.NativeID, Prompt: active.Prompt, Env: env, Dir: dir, Name: session.Name,
		SystemPrompt: session.SystemPrompt, Images: active.Images, NoTools: session.NoTools,
	}
	// A job queued before jobs had a kind still says so with its prompt.
	compact := active.Kind == JobCompact || active.Prompt == compactJob
	switch {
	case compact:
		req.Prompt = ""
	case active.Send != "":
		req.Prompt = active.Send
	}
	// A fork's session has no native ID until its CLI reports the new one, so every
	// turn until then branches from ForkedFrom. A failed first turn therefore forks
	// again instead of resuming, and can never write into the original session.
	if !compact && session.NativeID == "" && session.ForkedFrom != "" {
		req.Resume, req.Fork = session.ForkedFrom, true
	}
	skip := 0
	var err error
	if active.Proc.PID != 0 {
		proc := active.Proc
		req.Adopt = &proc
		skip, err = lastSeq(w.log.Name(), active.N)
	}
	w.logMu.Lock()
	w.turn, w.turnID, w.seq, w.skip = active.N, active.ID, 0, skip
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
	if req.Adopt == nil && !compact && !w.takeLogged(active.Prompt) {
		w.event(engine.Event{Type: engine.TypeUser, Text: active.Prompt})
	}
	if err == nil {
		err = os.MkdirAll(dir, 0700)
	}
	var result engine.Result
	if err != nil {
		result.Err = err
	} else {
		sink := engine.Sink{
			Event: w.parsedEvent,
			NativeID: func(id string) {
				w.save("save native ID", func(s *Session) { s.setNativeID(id) })
			},
			Proc: func(proc engine.Proc) {
				w.save("save process", func(s *Session) {
					if s.Active != nil {
						s.Active.Proc = proc
					}
				})
			},
		}
		turn, err := w.start(turnCtx, compact, req, sink)
		if err != nil {
			result.Err = err
		} else {
			w.mu.Lock()
			w.active = turn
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
	// Neither is one that reached its deadline.
	w.lastErr = result.Err
	w.lastTimeout = timedOut
	if cancelled || timedOut {
		w.lastErr = nil
	}
	w.mu.Unlock()
	// Saved before the session says the turn ended: a host that sees it resting can
	// read the result. Closing done tells a waiting cancel that it is there.
	status, kind := turnStatus(active, result, cancelled, timedOut, stopping)
	w.saveTurnResult(turnResultOf(active, result, status, kind))
	w.mu.Lock()
	w.turnDone = nil
	w.mu.Unlock()
	close(done)
	if result.Err != nil && !stopping && !cancelled && !timedOut {
		w.event(engine.Event{Type: engine.TypeError, Text: result.Err.Error()})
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

// start begins the turn: a compaction, or the model's reply to the prompt.
func (w *worker) start(ctx context.Context, compact bool, req engine.Request, sink engine.Sink) (*engine.Turn, error) {
	if !compact {
		return w.engine.Start(ctx, req, sink)
	}
	compactor, ok := w.engine.(engine.Compactor)
	if !ok {
		return nil, fmt.Errorf("%s does not support compaction", w.engine.ID())
	}
	return compactor.Compact(ctx, req, sink)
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

// saveTurnResult records what a finished turn did, for a host that sent its message.
func (w *worker) saveTurnResult(result TurnResult) {
	if err := appendTurnResult(w.root, w.id, result); err != nil {
		fmt.Fprintln(w.stderr, "save turn result:", err)
	}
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
func (w *worker) parsedEvent(event engine.Event) {
	w.logMu.Lock()
	defer w.logMu.Unlock()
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

func (w *worker) input(req message) reply {
	turnID := req.TurnID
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
	if turn != nil && turn.Steer != nil && !req.Queue && req.Kind != JobCompact && req.TurnSpec.Steerable() {
		// Record it first, or the CLI's answer can land in the transcript before it.
		w.event(engine.Event{Type: engine.TypeUser, Text: req.Prompt})
		logged = true
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := turn.Steer(ctx, req.Prompt)
		cancel()
		if err == nil {
			return reply{Mode: "steered", TurnID: activeID}
		}
	}
	// Steering failed or is unsupported: this becomes the next turn.
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closing {
		return reply{Retry: true}
	}
	if logged {
		w.markLogged(req.Prompt)
	}
	if _, err := update(w.root, w.id, func(s *Session) error {
		s.Queue = append(s.Queue, Job{TurnID: turnID, Kind: req.Kind, TurnSpec: req.TurnSpec})
		return nil
	}); err != nil {
		return reply{Error: err.Error()}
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
