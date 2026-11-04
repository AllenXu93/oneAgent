//go:build darwin || linux

package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/store"
)

// A worker is this test binary run again: "__worker --state-dir DIR ID".
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "app-server" {
		fakecli.Codex()
		return
	}
	if len(os.Args) == 5 && os.Args[1] == "__worker" {
		err := ServeWorker(context.Background(), WorkerParams{StateDir: os.Args[3], ID: os.Args[4], Log: os.Stderr})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type harness struct {
	t           *testing.T
	manager     *Manager
	state, args string
	fake        string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	// The socket directory comes from TMPDIR, so keep it short.
	dir, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	h := &harness{t: t, state: filepath.Join(dir, "state"), args: filepath.Join(dir, "args"), fake: filepath.Join(dir, "claude")}
	if err = os.WriteFile(h.fake, []byte(fakecli.Claude), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_ARGS", h.args)
	if h.manager, err = NewManager(Options{StateDir: h.state, WorkerArgs: []string{"__worker"}}); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *harness) run(prompt string) Session {
	h.t.Helper()
	started, err := h.manager.Run(context.Background(), RunParams{Engine: "claude", Bin: h.fake, CWD: filepath.Dir(h.fake), Prompt: prompt})
	if err != nil {
		h.t.Fatalf("run: %v", err)
	}
	return started
}

func (h *harness) send(id, text string) (SendResult, error) {
	return h.manager.Send(context.Background(), SendParams{ID: id, Text: text})
}

func (h *harness) waitFor(id, status string) Session {
	h.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var last Session
	for time.Now().Before(deadline) {
		session, err := h.manager.Get(context.Background(), id)
		if err != nil {
			h.t.Fatalf("show: %v", err)
		}
		if session.Status == status {
			return session
		}
		last = session
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("session never reached %s, last: %+v", status, last)
	return Session{}
}

func (h *harness) transcript(id string) store.Transcript {
	h.t.Helper()
	got, err := h.manager.Read(context.Background(), ReadParams{ID: id})
	if err != nil {
		h.t.Fatalf("read: %v", err)
	}
	return got
}

// waitForText polls until a transcript event carries the text.
func (h *harness) waitForText(id, text string) {
	h.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, event := range h.transcript(id).Events {
			if event.Text == text {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("transcript never showed %q", text)
}

func (h *harness) killWorker(id string) {
	h.t.Helper()
	session, err := readSession(h.manager.root, id)
	if err != nil {
		h.t.Fatal(err)
	}
	if session.WorkerPID == 0 {
		h.t.Fatal("no worker pid recorded")
	}
	if err = syscall.Kill(session.WorkerPID, syscall.SIGKILL); err != nil {
		h.t.Fatal(err)
	}
	dir, err := sessionDir(h.manager.root, id)
	if err != nil {
		h.t.Fatal(err)
	}
	for i := 0; i < 500 && workerLive(dir); i++ {
		time.Sleep(10 * time.Millisecond)
	}
}

func TestKilledWorkerIsTakenOver(t *testing.T) {
	h := newHarness(t)
	session := h.run("slow")
	h.waitForText(session.ID, "part one")
	h.killWorker(session.ID)

	// Get starts the new worker; the CLI finishes under it.
	finished := h.waitFor(session.ID, StatusDone)
	if finished.Active != nil {
		t.Fatalf("active = %+v", finished.Active)
	}
	counts := map[string]int{}
	for _, event := range h.transcript(session.ID).Events {
		counts[event.Text]++
	}
	if counts["slow"] != 1 || counts["part one"] != 1 || counts["part two"] != 1 {
		t.Fatalf("transcript counts = %v", counts)
	}
	args, err := os.ReadFile(h.args)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(args)), "\n"); len(lines) != 1 {
		t.Fatalf("CLI ran %d times: %q", len(lines), args)
	}
}

func TestStopKillsOrphanedCLI(t *testing.T) {
	h := newHarness(t)
	session := h.run("hang")
	var proc engine.Proc
	for i := 0; i < 500 && proc.PID == 0; i++ {
		current, err := readSession(h.manager.root, session.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Active != nil {
			proc = current.Active.Proc
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !proc.Alive() {
		t.Fatalf("CLI not running: %+v", proc)
	}
	h.killWorker(session.ID)
	if !proc.Alive() {
		t.Fatal("CLI should outlive its worker")
	}
	if stopped, err := h.manager.Stop(context.Background(), session.ID); err != nil || stopped.Status != StatusStopped {
		t.Fatalf("stop: %+v %v", stopped, err)
	}
	if proc.Alive() {
		t.Fatal("stop left the CLI running")
	}
}

func TestInspectReportsLostWorker(t *testing.T) {
	h := newHarness(t)
	session := Session{Engine: "claude", Status: StatusWorking}
	if err := createSession(h.manager.root, &session); err != nil {
		t.Fatal(err)
	}
	got, err := h.manager.inspect(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusFailed {
		t.Fatalf("status = %s", got.Status)
	}
}

// The library reports why it failed in a way code can test, and the text stays the
// message the user sees.
func TestErrorKinds(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if _, err := h.manager.Get(ctx, strings.Repeat("a", 24)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing session: %v", err)
	}
	if _, err := h.manager.Get(ctx, "x"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("malformed ID: %v", err)
	}
	if _, err := h.manager.Run(ctx, RunParams{Engine: "nope", Prompt: "x"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown engine: %v", err)
	}
	if _, err := h.manager.Run(ctx, RunParams{Engine: "claude", Effort: "extreme", Prompt: "x"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad effort: %v", err)
	}
	if _, err := h.send(strings.Repeat("a", 24), " "); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty text: %v", err)
	}
	session := h.run("hang")
	h.waitFor(session.ID, StatusWorking)
	if _, err := h.manager.Stop(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.send(session.ID, "more"); !errors.Is(err, ErrStopped) {
		t.Fatalf("send after stop: %v", err)
	}
}
