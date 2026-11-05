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

func (h *harness) argvLines() []string {
	h.t.Helper()
	data, err := os.ReadFile(h.args)
	if err != nil {
		h.t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// Transcripts written before the rename stored "text" and "status"; readers see the
// current names without rewriting the file.
func TestOldEventNamesAreReadAsNewOnes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	body := `{"type":"text","text":"hi"}` + "\n" + `{"type":"status","text":"模型: m"}` + "\n" + `{"type":"assistant","text":"again"}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	events, next, err := readEvents(path, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || next != int64(len(body)) {
		t.Fatalf("events = %+v, next = %d", events, next)
	}
	if events[0].Type != engine.TypeAssistant || events[1].Type != engine.TypeNotice || events[2].Type != engine.TypeAssistant {
		t.Fatalf("types = %s %s %s", events[0].Type, events[1].Type, events[2].Type)
	}
}

func statuses(got store.Transcript) []string {
	var texts []string
	for _, e := range got.Events {
		if e.Type == engine.TypeNotice {
			texts = append(texts, e.Text)
		}
	}
	return texts
}

// set changes the next turn without sending anything; the switch shows in the
// transcript once the turn has run with it.
func TestSetChangesTheNextTurn(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	first := h.run("first")
	h.waitFor(first.ID, StatusDone)
	set, err := h.manager.Set(ctx, SetParams{ID: first.ID, Model: "haiku", Effort: "minimal"})
	if err != nil || set.Model != "haiku" || set.Effort != "minimal" {
		t.Fatalf("set: %+v %v", set, err)
	}
	if got := h.argvLines(); len(got) != 1 {
		t.Fatalf("set must not run a turn: %q", got)
	}
	if sent, err := h.send(first.ID, "second"); err != nil || sent.Mode != "started" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	h.waitForText(first.ID, "echo second")
	h.waitFor(first.ID, StatusDone)
	lines := h.argvLines()
	// Claude has no minimal, so the effort that ran is the nearest above.
	if len(lines) != 2 || strings.Contains(lines[0], "--model") || !strings.Contains(lines[1], "--model haiku") || !strings.Contains(lines[1], "--effort low") {
		t.Fatalf("argv = %q", lines)
	}
	done := h.waitFor(first.ID, StatusDone)
	if done.ModelUsed != "haiku" || done.EffortUsed != "low" {
		t.Fatalf("session = %+v", done)
	}
	if got := statuses(h.transcript(first.ID)); len(got) != 1 || got[0] != "model: haiku, effort: low (requested minimal)" {
		t.Fatalf("status events = %q", got)
	}
}

func TestSetRefusals(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	first := h.run("hang")
	h.waitFor(first.ID, StatusWorking)
	for name, p := range map[string]SetParams{
		"nothing":     {ID: first.ID},
		"bad effort":  {ID: first.ID, Effort: "extreme"},
		"off":         {ID: first.ID, Effort: "off"}, // claude cannot turn thinking off
		"dash model":  {ID: first.ID, Model: "-x"},
		"missing one": {ID: strings.Repeat("a", 24), Model: "m"},
	} {
		if _, err := h.manager.Set(ctx, p); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if got, _ := h.manager.Get(ctx, first.ID); got.Model != "" || got.Effort != "" {
		t.Fatalf("a refused set changed the session: %+v", got)
	}
	if _, err := h.manager.Stop(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.manager.Set(ctx, SetParams{ID: first.ID, Model: "m"}); !errors.Is(err, ErrStopped) {
		t.Fatalf("set after stop: %v", err)
	}
}

// A message that switches model cannot join the running turn, even where the CLI
// could steer: it is queued for the turn that has the new model.
func TestSendWithSwitchIsQueuedNotSteered(t *testing.T) {
	h := newHarness(t)
	session := h.runEngine("codex", testBinary(t), nil, "hang")
	h.waitForText(session.ID, "ready")
	time.Sleep(500 * time.Millisecond)
	sent, err := h.send2(SendParams{ID: session.ID, Text: "go on", Model: "gpt-x"})
	if err != nil || sent.Mode != "queued" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	if got, _ := h.manager.Get(context.Background(), session.ID); got.Model != "gpt-x" {
		t.Fatalf("session = %+v", got)
	}
	// Without a switch the same turn still takes steering.
	if sent, err = h.send(session.ID, "now"); err != nil || sent.Mode != "steered" {
		t.Fatalf("plain send: %+v %v", sent, err)
	}
	h.waitFor(session.ID, StatusDone)
	h.waitForText(session.ID, "echo go on")
	if !strings.Contains(h.calls(), "thread/resume") {
		t.Fatalf("the queued turn did not resume the thread:\n%s", h.calls())
	}
}

func (h *harness) send2(p SendParams) (SendResult, error) {
	return h.manager.Send(context.Background(), p)
}

func TestCompactRunsAsAJobOfItsOwn(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	first := h.run("first")
	h.waitFor(first.ID, StatusDone)
	queued, err := h.manager.Compact(ctx, first.ID)
	if err != nil || queued.Mode != "started" {
		t.Fatalf("compact: %+v %v", queued, err)
	}
	h.waitForText(first.ID, "compacted: 900 → 90 tokens")
	finished := h.waitFor(first.ID, StatusDone)
	if len(finished.Queue) != 0 || finished.Active != nil {
		t.Fatalf("session = %+v", finished)
	}
	lines := h.argvLines()
	if len(lines) != 2 || !strings.Contains(lines[1], "--resume native-1") {
		t.Fatalf("argv = %q", lines)
	}
	got := h.transcript(first.ID)
	var texts []string
	for _, e := range got.Events {
		texts = append(texts, e.Type+":"+e.Text)
	}
	// The compaction is not a message from the user; its result is a notice event.
	if want := "user:first,assistant:echo first,notice:compacted: 900 → 90 tokens"; strings.Join(texts, ",") != want {
		t.Fatalf("events = %q, want %q", texts, want)
	}
}

// While a turn runs, compaction waits for it: the CLI is never asked to do both.
func TestCompactWaitsForTheRunningTurn(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	slow := h.run("slow")
	h.waitFor(slow.ID, StatusWorking)
	// The worker listens, and the CLI has told its session ID.
	for i := 0; i < 500; i++ {
		if got := h.waitFor(slow.ID, StatusWorking); got.WorkerPID != 0 && got.NativeID != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	queued, err := h.manager.Compact(ctx, slow.ID)
	if err != nil || queued.Mode != "queued" {
		t.Fatalf("compact: %+v %v", queued, err)
	}
	h.waitForText(slow.ID, "compacted: 900 → 90 tokens")
	var order []string
	for _, e := range h.transcript(slow.ID).Events {
		order = append(order, e.Text)
	}
	if want := "slow,part one,part two,compacted: 900 → 90 tokens"; strings.Join(order, ",") != want {
		t.Fatalf("order = %q", order)
	}
}

func TestCompactRefusals(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	create := func(s Session) string {
		t.Helper()
		if err := createSession(h.manager.root, &s); err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	if _, err := h.manager.Compact(ctx, create(Session{Engine: "claude", Status: StatusDone})); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no native ID: %v", err)
	}
	if _, err := h.manager.Compact(ctx, create(Session{Engine: "agy", NativeID: "x", Status: StatusDone})); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an engine that cannot compact: %v", err)
	}
	if _, err := h.manager.Compact(ctx, create(Session{Engine: "claude", NativeID: "x", Status: StatusStopped})); !errors.Is(err, ErrStopped) {
		t.Fatalf("stopped: %v", err)
	}
	if _, err := h.manager.Compact(ctx, strings.Repeat("b", 24)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}
