//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"oneagent/internal/engine"
)

const (
	maxEventText = 64 << 10
	// lockWait covers a previous worker that is finishing its last connections.
	lockWait = 15 * time.Second
	stopWait = 10 * time.Second
)

// worker drains a session's queue, one CLI turn at a time, then exits.
type worker struct {
	root, id string
	stderr   io.Writer
	engine   engine.Engine
	cancel   context.CancelFunc
	done     chan struct{}

	logMu sync.Mutex
	log   *os.File

	mu       sync.Mutex
	turn     *engine.Turn
	stopping bool
	closing  bool
	lastErr  error
}

// agentEnv hides this tool's and Senate's service credentials from agent CLIs.
// CLAUDECODE is dropped because Claude refuses to start inside another Claude.
func agentEnv() []string {
	env := []string{}
	for _, value := range os.Environ() {
		if strings.HasPrefix(value, "SENATE_") || strings.HasPrefix(value, "SENTA_") ||
			strings.HasPrefix(value, "ONEAGENT_") || strings.HasPrefix(value, "CLAUDECODE=") {
			continue
		}
		env = append(env, value)
	}
	return env
}

func runWorker(root, id string, stderr io.Writer) error {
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
	session, err := readSession(root, id)
	if err != nil {
		return err
	}
	eng, err := engine.Lookup(session.Engine)
	if err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(dir, "events.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &worker{root: root, id: id, stderr: stderr, engine: eng, cancel: cancel, done: make(chan struct{}), log: log}

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(signals)
	go func() {
		select {
		case <-signals:
			w.stop()
		case <-w.done:
		}
	}()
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

	if _, err = update(root, id, func(s *Session) error {
		if s.Status != statusStopped {
			s.Status = statusWorking
		}
		return nil
	}); err != nil {
		return err
	}
	for {
		prompt, native, more, err := w.next()
		if err != nil {
			fmt.Fprintln(stderr, "保存状态:", err)
			break
		}
		if !more {
			break
		}
		w.runTurn(ctx, session, native, prompt)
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

// next pops the next prompt, or writes the session's resting state. It holds w.mu so
// that handle either queues input before this check or is told to retry after it.
func (w *worker) next() (prompt, native string, more bool, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err = update(w.root, w.id, func(s *Session) error {
		native = s.NativeID
		if w.stopping || s.Status == statusStopped {
			w.stopping = true
			s.Status = statusStopped
			s.Error = ""
			s.Queue = nil
			return nil
		}
		if len(s.Queue) > 0 {
			prompt, s.Queue = s.Queue[0], s.Queue[1:]
			s.Status = statusWorking
			s.Error = ""
			more = true
			return nil
		}
		if w.lastErr != nil {
			s.Status = statusFailed
			s.Error = w.lastErr.Error()
		} else {
			s.Status = statusIdle
			s.Error = ""
		}
		return nil
	})
	if err != nil {
		return "", "", false, err
	}
	if !more {
		w.closing = true
	}
	return prompt, native, more, nil
}

func (w *worker) runTurn(ctx context.Context, session Session, native, prompt string) {
	w.event(engine.Event{Type: "user", Text: prompt})
	sink := engine.Sink{
		Event: w.event,
		NativeID: func(id string) {
			_, err := update(w.root, w.id, func(s *Session) error {
				s.NativeID = id
				return nil
			})
			if err != nil {
				fmt.Fprintln(w.stderr, "保存原生 ID:", err)
			}
		},
	}
	req := engine.Request{Bin: session.Binary, CWD: session.CWD, Model: session.Model, Resume: native, Prompt: prompt, Env: agentEnv()}
	var result engine.Result
	turn, err := w.engine.Start(ctx, req, sink)
	if err != nil {
		result.Err = err
	} else {
		w.mu.Lock()
		w.turn = turn
		w.mu.Unlock()
		result = <-turn.Done
	}
	w.mu.Lock()
	w.turn = nil
	stopping := w.stopping
	w.lastErr = result.Err
	w.mu.Unlock()
	if result.Err != nil && !stopping {
		w.event(engine.Event{Type: "error", Text: result.Err.Error()})
	}
}

// event appends to the transcript. A write failure must not end a running turn.
func (w *worker) event(event engine.Event) {
	event.Time = time.Now().UTC()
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
	w.logMu.Lock()
	defer w.logMu.Unlock()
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
		resp = w.input(req.Text)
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

func (w *worker) input(text string) reply {
	w.mu.Lock()
	if w.closing {
		w.mu.Unlock()
		return reply{Retry: true}
	}
	turn := w.turn
	w.mu.Unlock()
	if turn != nil && turn.Steer != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := turn.Steer(ctx, text)
		cancel()
		if err == nil {
			w.event(engine.Event{Type: "user", Text: text})
			return reply{Mode: "steered"}
		}
	}
	// Steering failed or is unsupported: this becomes the next turn.
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closing {
		return reply{Retry: true}
	}
	if _, err := update(w.root, w.id, func(s *Session) error {
		s.Queue = append(s.Queue, text)
		return nil
	}); err != nil {
		return reply{Error: err.Error()}
	}
	return reply{Mode: "queued"}
}
