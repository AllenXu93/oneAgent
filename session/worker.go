//go:build darwin || linux

package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

const (
	maxEventText = 64 << 10
	// lockWait covers a previous worker that is finishing its last connections.
	lockWait = 15 * time.Second
	stopWait = 10 * time.Second
)

// worker drains a session's queue, one CLI turn at a time, then exits. It handles no
// signals on purpose: killing it leaves the CLI running for the next worker to take
// over. The only way to end a CLI is the stop command.
type worker struct {
	root, id, dir string
	stderr        io.Writer
	engine        engine.Driver
	cancel        context.CancelFunc
	done          chan struct{}

	logMu sync.Mutex
	log   *os.File
	turn  int
	seq   int
	skip  int
	// logged counts inputs already in the transcript that became queued turns.
	logged map[string]int

	mu       sync.Mutex
	active   *engine.Turn
	ran      bool
	stopping bool
	closing  bool
	lastErr  error
}

// WorkerParams says which session a worker process serves.
type WorkerParams struct {
	StateDir string
	ID       string
	// Log receives the worker's diagnostics.
	Log io.Writer
}

// ServeWorker is the body of a worker process: it runs the session's queued turns and
// returns when the queue is empty. The entry point starts it for the arguments in
// Options.WorkerArgs. A second worker for the same session returns at once.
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
			if s.Status != StatusStopped {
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
			fmt.Fprintln(stderr, "保存状态:", err)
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
		case w.stopping || s.Status == StatusStopped:
			w.stopping = true
			s.Status, s.Error, s.Queue, s.Active = StatusStopped, "", nil, nil
		case s.Active != nil:
			turn := *s.Active
			active = &turn
		case len(s.Queue) > 0:
			s.Turns++
			turn := ActiveTurn{N: s.Turns, Prompt: s.Queue[0]}
			s.Queue = s.Queue[1:]
			s.Active = &turn
			copied := turn
			active = &copied
		case w.ran || s.Status == StatusWorking || s.Status == StatusStarting:
			if w.lastErr != nil {
				s.Status, s.Error = StatusFailed, w.lastErr.Error()
			} else {
				s.Status, s.Error = StatusDone, ""
			}
		}
		if active != nil {
			s.Status, s.Error = StatusWorking, ""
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
	req := engine.Request{Bin: session.Binary, CWD: session.CWD, Model: session.Model, Effort: session.Effort, Resume: session.NativeID, Prompt: active.Prompt, Env: engine.AgentEnv(), Dir: dir}
	compact := active.Prompt == compactJob
	if compact {
		req.Prompt = ""
	}
	skip := 0
	var err error
	if active.Proc.PID != 0 {
		proc := active.Proc
		req.Adopt = &proc
		skip, err = lastSeq(w.log.Name(), active.N)
	}
	w.logMu.Lock()
	w.turn, w.seq, w.skip = active.N, 0, skip
	w.logMu.Unlock()
	if req.Adopt == nil && !compact && !w.takeLogged(active.Prompt) {
		w.event(engine.Event{Type: "user", Text: active.Prompt})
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
				w.save("保存原生 ID", func(s *Session) { s.NativeID = id })
			},
			Proc: func(proc engine.Proc) {
				w.save("保存进程", func(s *Session) {
					if s.Active != nil {
						s.Active.Proc = proc
					}
				})
			},
		}
		turn, err := w.start(ctx, compact, req, sink)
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
	w.active = nil
	w.ran = true
	stopping := w.stopping
	w.lastErr = result.Err
	w.mu.Unlock()
	if result.Err != nil && !stopping {
		w.event(engine.Event{Type: "error", Text: result.Err.Error()})
	}
	var used string
	w.save("结束这一轮", func(s *Session) {
		s.Active = nil
		if result.Err == nil && !compact {
			used = s.noteUsed(session.Model, session.Effort, result)
		}
	})
	if used != "" {
		w.event(engine.Event{Type: "status", Text: used})
	}
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(w.stderr, "清理这一轮的文件:", err)
	}
}

// start begins the turn: a compaction, or the model's reply to the prompt.
func (w *worker) start(ctx context.Context, compact bool, req engine.Request, sink engine.Sink) (*engine.Turn, error) {
	if !compact {
		return w.engine.Start(ctx, req, sink)
	}
	compactor, ok := w.engine.(engine.Compactor)
	if !ok {
		return nil, fmt.Errorf("%s 不支持压缩", w.engine.ID())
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
	event.Turn = w.turn
	event.Text = clip(event.Text)
	event.Output = clip(event.Output)
	if len(event.Input) > maxEventText {
		event.Input = nil
	}
	data, err := json.Marshal(event)
	if err != nil {
		fmt.Fprintln(w.stderr, "编码事件:", err)
		return
	}
	if _, err = w.log.Write(append(data, '\n')); err != nil {
		fmt.Fprintln(w.stderr, "写入事件:", err)
	}
}

func clip(text string) string {
	if len(text) <= maxEventText {
		return text
	}
	return strings.ToValidUTF8(text[:maxEventText], "") + "\n[已截断]"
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
		resp = w.input(req.Text, req.Queue)
	case "stop":
		w.stop()
		select {
		case <-w.done:
		case <-time.After(stopWait):
			resp.Error = "停止尚未完成，请稍后 show"
		}
		if session, err := readSession(w.root, w.id); err == nil {
			resp.Session = &session
		}
	default:
		resp.Error = "不支持的控制消息"
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_ = json.NewEncoder(conn).Encode(resp)
}

func (w *worker) input(text string, queueOnly bool) reply {
	w.mu.Lock()
	if w.closing {
		w.mu.Unlock()
		return reply{Retry: true}
	}
	turn := w.active
	w.mu.Unlock()
	logged := false
	if turn != nil && turn.Steer != nil && !queueOnly {
		// Record it first, or the CLI's answer can land in the transcript before it.
		w.event(engine.Event{Type: "user", Text: text})
		logged = true
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := turn.Steer(ctx, text)
		cancel()
		if err == nil {
			return reply{Mode: "steered"}
		}
	}
	// Steering failed or is unsupported: this becomes the next turn.
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closing {
		return reply{Retry: true}
	}
	if logged {
		w.markLogged(text)
	}
	if _, err := update(w.root, w.id, func(s *Session) error {
		s.Queue = append(s.Queue, text)
		return nil
	}); err != nil {
		return reply{Error: err.Error()}
	}
	return reply{Mode: "queued"}
}
