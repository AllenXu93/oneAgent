//go:build darwin || linux

package cli

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

const (
	statusStarting = "starting"
	statusWorking  = "working"
	statusDone     = "done"
	statusFailed   = "failed"
	statusStopped  = "stopped"
	// statusBlocked is reserved for a session waiting on an approval.
	statusBlocked = "blocked"

	originManaged = "managed"

	startingGrace = 15 * time.Second
)

// ActiveTurn is a turn that a worker has taken from the queue.
type ActiveTurn struct {
	N      int         `json:"n"`
	Prompt string      `json:"prompt"`
	Proc   engine.Proc `json:"proc"`
}

// Session is one conversation. The worker process exists only while turns run, so
// a session between turns costs nothing and survives anything but its files being removed.
type Session struct {
	ID          string   `json:"id"`
	Machine     string   `json:"machine"`
	Origin      string   `json:"origin"`
	Name        string   `json:"name,omitempty"`
	Engine      string   `json:"engine"`
	CWD         string   `json:"cwd"`
	Binary      string   `json:"binary"`
	Model       string   `json:"model,omitempty"`
	Effort      string   `json:"effort,omitempty"`
	NativeID    string   `json:"native_id,omitempty"`
	ResumedFrom string   `json:"resumed_from,omitempty"`
	Status      string   `json:"status"`
	Error       string   `json:"error,omitempty"`
	Queue       []string `json:"queue,omitempty"`
	Turns       int      `json:"turns,omitempty"`
	// Active is the turn in progress, saved so a new worker can take over from a
	// killed one. Proc is empty until the CLI has started.
	Active    *ActiveTurn `json:"active,omitempty"`
	WorkerPID int         `json:"worker_pid,omitempty"`
	Created   time.Time   `json:"created_at"`
	Updated   time.Time   `json:"updated_at"`
}

func createSession(root string, session *Session) error {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	session.ID = hex.EncodeToString(b)
	session.Created = time.Now().UTC()
	session.Updated = session.Created
	if err := os.Mkdir(filepath.Join(root, session.ID), 0700); err != nil {
		return err
	}
	return writeSession(root, *session)
}

func writeSession(root string, session Session) error {
	dir, err := sessionDir(root, session.ID)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(session, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".metadata-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(data, '\n')); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, "metadata.json"))
}

func readSession(root, id string) (Session, error) {
	var session Session
	dir, err := sessionDir(root, id)
	if err != nil {
		return session, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "metadata.json"))
	if err != nil {
		return session, err
	}
	if err = json.Unmarshal(data, &session); err != nil {
		return session, err
	}
	if session.ID != id {
		return session, errors.New("Session 元信息 ID 不匹配")
	}
	return session, nil
}

// update serializes read-modify-write between the CLI and the worker.
func update(root, id string, change func(*Session) error) (Session, error) {
	var session Session
	dir, err := sessionDir(root, id)
	if err != nil {
		return session, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "metadata.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return session, err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return session, err
	}
	if session, err = readSession(root, id); err != nil {
		return session, err
	}
	if err = change(&session); err != nil {
		return session, err
	}
	session.Updated = time.Now().UTC()
	return session, writeSession(root, session)
}

// workerLive reports whether a worker holds this session's lock. The kernel drops a
// flock when its holder dies, so this cannot be fooled by a stale PID or socket.
func workerLive(dir string) bool {
	f, err := os.OpenFile(filepath.Join(dir, "worker.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return false
	}
	defer f.Close()
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	return false
}

// inspect returns the session. If its worker died with work left, it starts a new one
// to take over, so any command that looks at a session also recovers it. Duplicates
// are harmless: only one worker can hold the lock.
func inspect(root, id string) (Session, error) {
	session, err := readSession(root, id)
	if err != nil {
		return session, err
	}
	if session.Status != statusWorking && session.Status != statusStarting {
		return session, nil
	}
	dir, err := sessionDir(root, id)
	if err != nil {
		return session, err
	}
	if workerLive(dir) {
		return session, nil
	}
	// A worker finishing normally writes its final state before releasing the lock.
	if session, err = readSession(root, id); err != nil {
		return session, err
	}
	lost := session.Status == statusWorking ||
		(session.Status == statusStarting && time.Since(session.Updated) > startingGrace)
	if lost && (session.Active != nil || len(session.Queue) > 0) && spawnWorker(root, id) == nil {
		session.Status = statusWorking
		return session, nil
	}
	if lost {
		session.Status = statusFailed
		session.Error = "worker 意外退出，查看 worker.log；可用 send 重试"
	}
	return session, nil
}

type message struct {
	Type string `json:"type"` // input, stop
	Text string `json:"text,omitempty"`
}

type reply struct {
	Mode    string   `json:"mode,omitempty"` // steered, queued
	Retry   bool     `json:"retry,omitempty"`
	Error   string   `json:"error,omitempty"`
	Session *Session `json:"session,omitempty"`
}

func request(root, id string, req message) (reply, error) {
	var resp reply
	conn, err := connect(root, id)
	if err != nil {
		return resp, err
	}
	defer conn.Close()
	return exchange(conn, req)
}

func exchange(conn net.Conn, req message) (reply, error) {
	var resp reply
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return resp, err
	}
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return resp, err
	}
	if resp.Error != "" {
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}

type transcript struct {
	Session string         `json:"session"`
	Status  string         `json:"status"`
	Events  []engine.Event `json:"events"`
	Next    int64          `json:"next_cursor"`
}

// readEvents returns complete events after a byte cursor. Only one worker writes the
// log at a time, so a line without its newline is an append still in progress.
func readEvents(path string, after int64, tail int) ([]engine.Event, int64, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) && after == 0 {
		return []engine.Event{}, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	if after < 0 || after > info.Size() {
		return nil, 0, fmt.Errorf("游标超出范围: %d", after)
	}
	data, err := io.ReadAll(io.NewSectionReader(f, after, info.Size()-after))
	if err != nil {
		return nil, 0, err
	}
	end := bytes.LastIndexByte(data, '\n') + 1
	events := []engine.Event{}
	for _, line := range bytes.Split(data[:end], []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var event engine.Event
		if err = json.Unmarshal(line, &event); err != nil {
			return nil, 0, err
		}
		events = append(events, event)
	}
	if tail > 0 && len(events) > tail {
		events = events[len(events)-tail:]
	}
	return events, after + int64(end), nil
}
