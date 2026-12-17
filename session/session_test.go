//go:build darwin || linux

package session

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/store"
)

// A worker is this test binary run again: ServeWorkerIfRequested handles it and exits.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && (os.Args[1] == "app-server" || os.Args[1] == "--version") {
		fakecli.Codex()
		return
	}
	ServeWorkerIfRequested()
	code := m.Run()
	if shared.dir != "" {
		_ = os.RemoveAll(shared.dir)
	}
	os.Exit(code)
}

// shared holds the fake CLIs every test runs. The OS checks a newly written
// executable the first time it runs, which costs more than the turn itself; a path
// that has already run starts at once, and all tests can share it since the scripts
// read their inputs from the environment.
var shared struct {
	once sync.Once
	dir  string
	err  error
}

// sharedCLI writes a fake CLI once and returns its path. name must differ for
// different content.
func sharedCLI(name, script string) string {
	shared.once.Do(func() {
		shared.dir, shared.err = os.MkdirTemp("", "oabin")
	})
	if shared.err != nil {
		panic(shared.err)
	}
	path := filepath.Join(shared.dir, name)
	if _, err := os.Stat(path); err == nil {
		return path
	}
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		panic(err)
	}
	return path
}

// text returns a pointer for a setting change, which nil leaves alone.
func text(value string) *string { return &value }

type harness struct {
	t                *testing.T
	manager          *Manager
	state, args, dir string
	fake             string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	// The socket directory comes from TMPDIR, so keep it short.
	dir, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	h := &harness{t: t, state: filepath.Join(dir, "state"), args: filepath.Join(dir, "args"), dir: dir, fake: sharedCLI("claude", fakecli.Claude)}
	t.Setenv("FAKE_ARGS", h.args)
	if h.manager, err = NewManager(Options{StateDir: h.state}); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *harness) run(prompt string) Session {
	h.t.Helper()
	started, err := h.manager.Run(context.Background(), RunParams{
		Engine: "claude",
		Bin:    h.fake,
		CWD:    h.dir,
		Turn:   TurnSpec{Prompt: prompt},
	})
	if err != nil {
		h.t.Fatalf("run: %v", err)
	}
	return started
}

func (h *harness) send(id, text string) (SendResult, error) {
	return h.manager.Send(context.Background(), SendParams{ID: id, Turn: TurnSpec{Prompt: text}})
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
	finished := h.waitFor(session.ID, StatusCompleted)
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
	if stopped, err := h.manager.Stop(context.Background(), session.ID); err != nil || stopped.Status != StatusCancelled {
		t.Fatalf("stop: %+v %v", stopped, err)
	}
	if proc.Alive() {
		t.Fatal("stop left the CLI running")
	}
}

func TestInspectReportsLostWorker(t *testing.T) {
	h := newHarness(t)
	session := Session{Engine: "claude", Status: StatusInProgress}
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
	if _, err := h.manager.Run(ctx, RunParams{
		Engine: "nope",
		Turn:   TurnSpec{Prompt: "x"},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown engine: %v", err)
	}
	if _, err := h.manager.Run(ctx, RunParams{
		Engine:   "claude",
		Settings: SessionSettings{Effort: "extreme"},
		Turn:     TurnSpec{Prompt: "x"},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad effort: %v", err)
	}
	if _, err := h.send(strings.Repeat("a", 24), " "); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty text: %v", err)
	}
	session := h.run("hang")
	h.waitFor(session.ID, StatusInProgress)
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
	h.waitFor(first.ID, StatusCompleted)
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
	h.waitFor(first.ID, StatusCompleted)
	lines := h.argvLines()
	// Claude has no minimal, so the effort that ran is the nearest above.
	if len(lines) != 2 || strings.Contains(lines[0], "--model") || !strings.Contains(lines[1], "--model haiku") || !strings.Contains(lines[1], "--effort low") {
		t.Fatalf("argv = %q", lines)
	}
	done := h.waitFor(first.ID, StatusCompleted)
	if done.ModelUsed != "haiku" || done.EffortUsed != "low" {
		t.Fatalf("session = %+v", done)
	}
	if got := statuses(h.transcript(first.ID)); len(got) != 1 || got[0] != "model: haiku, effort: low (requested minimal)" {
		t.Fatalf("status events = %q", got)
	}
}

// set --name renames the session. The name is display metadata, so it may change even
// after the session stopped, which a model or effort change may not.
func TestSetRenamesTheSession(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	first := h.run("first")
	h.waitFor(first.ID, StatusCompleted)
	renamed, err := h.manager.Set(ctx, SetParams{ID: first.ID, Name: "  fix   the login bug "})
	if err != nil || renamed.Name != "fix the login bug" {
		t.Fatalf("rename: %+v %v", renamed, err)
	}
	if list, err := h.manager.List(ctx, ListOptions{}); err != nil || len(list) != 1 || list[0].Name != "fix the login bug" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if _, err = h.manager.Set(ctx, SetParams{ID: first.ID, Name: "   "}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty name accepted: %v", err)
	}
	if _, err = h.manager.Stop(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if renamed, err = h.manager.Set(ctx, SetParams{ID: first.ID, Name: "after stop"}); err != nil || renamed.Name != "after stop" {
		t.Fatalf("rename after stop: %+v %v", renamed, err)
	}
}

func TestSetRefusals(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	first := h.run("hang")
	h.waitFor(first.ID, StatusInProgress)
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
	sent, err := h.send2(SendParams{ID: session.ID, Turn: TurnSpec{Prompt: "go on"}, Change: &SettingsChange{Model: text("gpt-x")}})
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
	h.waitFor(session.ID, StatusCompleted)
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
	h.waitFor(first.ID, StatusCompleted)
	queued, err := h.manager.Compact(ctx, first.ID)
	if err != nil || queued.Mode != "started" {
		t.Fatalf("compact: %+v %v", queued, err)
	}
	h.waitForText(first.ID, "compacted: 900 → 90 tokens")
	finished := h.waitFor(first.ID, StatusCompleted)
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
	h.waitFor(slow.ID, StatusInProgress)
	// The worker listens, and the CLI has told its session ID.
	for i := 0; i < 500; i++ {
		if got := h.waitFor(slow.ID, StatusInProgress); got.WorkerPID != 0 && got.NativeID != "" {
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
	if _, err := h.manager.Compact(ctx, create(Session{Engine: "claude", Status: StatusCompleted})); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no native ID: %v", err)
	}
	if _, err := h.manager.Compact(ctx, create(Session{Engine: "agy", NativeID: "x", Status: StatusCompleted})); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an engine that cannot compact: %v", err)
	}
	if _, err := h.manager.Compact(ctx, create(Session{Engine: "claude", NativeID: "x", Status: StatusCancelled})); !errors.Is(err, ErrStopped) {
		t.Fatalf("stopped: %v", err)
	}
	if _, err := h.manager.Compact(ctx, strings.Repeat("b", 24)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

// A turn has an ID of its own: its events carry it, the session exposes the latest,
// and the next turn gets a different one.
func TestTurnIDs(t *testing.T) {
	h := newHarness(t)
	first := h.run("one")
	h.waitFor(first.ID, StatusCompleted)
	before := h.transcript(first.ID)
	if !strings.HasPrefix(before.TurnID, "turn_") || len(before.Events) == 0 {
		t.Fatalf("turn ID = %q, events = %d", before.TurnID, len(before.Events))
	}
	for _, event := range before.Events {
		if event.TurnID != before.TurnID {
			t.Fatalf("event %q has turn %q, want %q", event.Text, event.TurnID, before.TurnID)
		}
	}
	if _, err := h.send(first.ID, "two"); err != nil {
		t.Fatal(err)
	}
	h.waitForText(first.ID, "echo two")
	h.waitFor(first.ID, StatusCompleted)
	after := h.transcript(first.ID)
	if after.TurnID == "" || after.TurnID == before.TurnID {
		t.Fatalf("second turn ID = %q, first = %q", after.TurnID, before.TurnID)
	}
	var old, now int
	for _, event := range after.Events {
		switch event.TurnID {
		case before.TurnID:
			old++
		case after.TurnID:
			now++
		}
	}
	if old == 0 || now == 0 {
		t.Fatalf("turn IDs in the transcript: first %d, second %d", old, now)
	}
}

// Cancel is a no-op once a turn has ended: a finished session stays completed.
func TestStopDoesNotRewriteATerminalStatus(t *testing.T) {
	h := newHarness(t)
	first := h.run("one")
	h.waitFor(first.ID, StatusCompleted)
	stopped, err := h.manager.Stop(context.Background(), first.ID)
	if err != nil || stopped.Status != StatusCompleted {
		t.Fatalf("stop: %+v, %v", stopped, err)
	}
	// A cancelled session is terminal too.
	if got, err := h.manager.Stop(context.Background(), first.ID); err != nil || got.Status != StatusCompleted {
		t.Fatalf("second stop: %+v, %v", got, err)
	}
}

// A metadata file from a newer version is refused instead of being misread.
func TestNewerMetadataIsRefused(t *testing.T) {
	h := newHarness(t)
	old := Session{Machine: "m", Origin: originManaged, Engine: "claude", CWD: "/work", Status: StatusCompleted}
	if err := createSession(h.manager.root, &old); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(h.manager.root, old.ID, "metadata.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte(`"version": 1`), []byte(`"version": 99`), 1)
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = h.manager.Get(context.Background(), old.ID); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("get: %v", err)
	}
}

// The metadata keeps the field names earlier releases wrote, so a session file can be
// read by both, and the JSON a host sees does not change with the Go struct layout.
func TestMetadataKeepsItsFieldNames(t *testing.T) {
	h := newHarness(t)
	saved := Session{
		Machine: "m", Origin: originManaged, Engine: "claude", CWD: "/work", Status: StatusCompleted,
		SessionSettings: SessionSettings{Model: "opus", Env: map[string]string{"A": "1"}, Labels: map[string]string{"agent": "a"}},
		Queue:           []Job{{TurnID: "t1", TurnSpec: TurnSpec{Prompt: "hello", Labels: map[string]string{"dispatch_id": "d1"}}}},
	}
	if err := createSession(h.manager.root, &saved); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(h.manager.root, saved.ID, "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"model"`, `"env"`, `"labels"`, `"queue"`, `"prompt"`, `"turn_id"`} {
		if !bytes.Contains(data, []byte(key)) {
			t.Fatalf("metadata has no %s: %s", key, data)
		}
	}
	for _, key := range []string{`"Model"`, `"Env"`, `"Labels"`} {
		if bytes.Contains(data, []byte(key)) {
			t.Fatalf("metadata uses the Go field name %s: %s", key, data)
		}
	}
}

// A new session can open with another session's conversation. The copied messages
// come first, marked imported, and the target CLI receives them as context.
func TestImportOpensWithAnotherConversation(t *testing.T) {
	h := newHarness(t)
	first := h.run("remember the word pineapple")
	h.waitForText(first.ID, "echo remember the word pineapple")
	h.waitFor(first.ID, StatusCompleted)
	source := h.transcript(first.ID)

	next, err := h.manager.Run(context.Background(), RunParams{
		Engine: "claude",
		Bin:    h.fake,
		CWD:    h.dir,
		Import: &ImportSpec{From: first.ID, Events: source.Events},
		Turn:   TurnSpec{Prompt: "what was the word?"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor(next.ID, StatusCompleted)
	got, err := h.manager.Get(context.Background(), next.ID)
	if err != nil || got.ImportedFrom != first.ID {
		t.Fatalf("imported_from = %q, %v", got.ImportedFrom, err)
	}
	var copied, task, prompt int
	for _, event := range h.transcript(next.ID).Events {
		switch {
		case event.Imported && event.Type != engine.TypeNotice && strings.Contains(event.Text, "pineapple"):
			copied++
		case event.Type == engine.TypeUser && strings.Contains(event.Text, "what was the word?"):
			task++
		case event.Type == engine.TypeAssistant && strings.Contains(event.Text, "Earlier conversation") && strings.Contains(event.Text, "pineapple"):
			prompt++
		}
	}
	if copied == 0 || task == 0 || prompt == 0 {
		t.Fatalf("copied %d, task %d, prompt %d", copied, task, prompt)
	}
}

// Over the import limit nothing is copied, the session still runs, and a notice says
// why. This is the degradation UHP requires.
func TestImportOverTheLimitCopiesNothing(t *testing.T) {
	h := newHarness(t)
	many := make([]engine.Event, 0, MaxImportMessages+1)
	for i := 0; i <= MaxImportMessages; i++ {
		many = append(many, engine.Event{Type: engine.TypeUser, Text: "a message"})
	}
	started, err := h.manager.Run(context.Background(), RunParams{
		Engine: "claude",
		Bin:    h.fake,
		CWD:    h.dir,
		Import: &ImportSpec{From: "old:session", Events: many},
		Turn:   TurnSpec{Prompt: "go"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor(started.ID, StatusCompleted)
	if got, err := h.manager.Get(context.Background(), started.ID); err != nil || got.ImportedFrom != "" {
		t.Fatalf("imported_from = %q, %v", got.ImportedFrom, err)
	}
	var notice bool
	for _, event := range h.transcript(started.ID).Events {
		if event.Imported && event.Type != engine.TypeNotice {
			t.Fatalf("imported event despite the limit: %+v", event)
		}
		if event.Type == engine.TypeNotice && strings.Contains(event.Text, "not imported") {
			notice = true
		}
	}
	if !notice {
		t.Fatal("no notice about the import limit")
	}
}

// A forked session has no native ID of its own until its CLI reports one. If the first
// turn fails before that, the next turn must fork again: resuming the parent without
// --fork-session would write the task into the original conversation.
func TestFailedForkTurnForksAgain(t *testing.T) {
	h := newHarness(t)
	failing := sharedCLI("claude-failing", "#!/bin/sh\necho \"$@\" >> \"$FAKE_ARGS\"\nexit 1\n")
	started, err := h.manager.Run(context.Background(), RunParams{
		Engine: "claude",
		Bin:    failing,
		CWD:    filepath.Dir(failing),
		Resume: "parent-1",
		Fork:   true,
		ForkAt: "message-1",
		Turn:   TurnSpec{Prompt: "first"},
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if started.ForkedFrom != "parent-1" || started.ForkAt != "message-1" || started.NativeID != "" {
		t.Fatalf("fork provenance: %+v", started)
	}
	h.waitFor(started.ID, StatusFailed)

	if _, err = h.send(started.ID, "second"); err != nil {
		t.Fatalf("send: %v", err)
	}
	h.waitFor(started.ID, StatusFailed)

	data, err := os.ReadFile(h.args)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 2 {
		t.Fatalf("argv = %q", lines)
	}
	for _, line := range lines {
		if !strings.Contains(line, "--resume parent-1") || !strings.Contains(line, "--fork-session") ||
			!strings.Contains(line, "--resume-session-at message-1") {
			t.Fatalf("a turn did not branch at the chosen point: %q", lines)
		}
	}
}

// A fork point that names a turn is resolved from the transcript this machine recorded:
// the last message of that turn is where the branch starts.
func TestForkAtTurnResolvesToTheRecordedMessage(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	source, err := h.manager.Run(ctx, RunParams{
		Engine: "claude", Bin: h.fake, CWD: h.dir, Turn: TurnSpec{Prompt: "first"},
	})
	if err != nil {
		t.Fatal(err)
	}
	source = h.waitFor(source.ID, StatusCompleted)
	if source.NativeID == "" {
		t.Fatalf("source has no native ID: %+v", source)
	}

	recorded, err := h.manager.Read(ctx, ReadParams{ID: source.ID, Raw: true})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range recorded.Events {
		if event.Turn == 1 && event.NativeMessageID == "msg-first" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no native message ID in the transcript: %+v", recorded.Events)
	}

	fork, err := h.manager.Run(ctx, RunParams{
		Engine: "claude", Bin: h.fake, CWD: h.dir,
		Resume: source.NativeID, Fork: true, ForkAt: "1", Turn: TurnSpec{Prompt: "again"},
	})
	if err != nil {
		t.Fatalf("fork at turn 1: %v", err)
	}
	h.waitFor(fork.ID, StatusCompleted)
	if fork.ForkAt != "msg-first" || fork.ForkedFrom != source.NativeID {
		t.Fatalf("fork provenance: %+v", fork)
	}
	data, err := os.ReadFile(h.args)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(last, "--resume "+source.NativeID) || !strings.Contains(last, "--fork-session") ||
		!strings.Contains(last, "--resume-session-at msg-first") {
		t.Fatalf("fork argv = %q", last)
	}
}

// A native message ID is passed to the CLI as it is. A turn the source never reached is
// not a fork point: forking there would silently drop the turns in between.
func TestForkAtPassesAMessageIDAndRefusesAMissingTurn(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	source := h.run("first")
	source = h.waitFor(source.ID, StatusCompleted)

	const messageID = "3f2a9c1e-0b7d-4c55-9a1e-8d2f4b6c0a11"
	fork, err := h.manager.Run(ctx, RunParams{
		Engine: "claude", Bin: h.fake, CWD: h.dir,
		Resume: source.NativeID, Fork: true, ForkAt: messageID, Turn: TurnSpec{Prompt: "again"},
	})
	if err != nil {
		t.Fatalf("fork at a message ID: %v", err)
	}
	h.waitFor(fork.ID, StatusCompleted)
	data, err := os.ReadFile(h.args)
	if err != nil {
		t.Fatal(err)
	}
	if last := strings.TrimSpace(string(data)); !strings.Contains(last[strings.LastIndex(last, "\n")+1:], "--resume-session-at "+messageID) {
		t.Fatalf("fork argv = %q", last)
	}

	if _, err := h.manager.Run(ctx, RunParams{
		Engine: "claude", Bin: h.fake, CWD: h.dir,
		Resume: source.NativeID, Fork: true, ForkAt: "turn:9", Turn: TurnSpec{Prompt: "again"},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("fork at a missing turn: %v", err)
	}
	// Choosing a point without the fork it belongs to is refused rather than ignored.
	if _, err := h.manager.Run(ctx, RunParams{
		Engine: "claude", Bin: h.fake, CWD: h.dir,
		Resume: source.NativeID, ForkAt: messageID, Turn: TurnSpec{Prompt: "again"},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("fork point without --fork: %v", err)
	}
}

// A finished session on a native ID must not hide a later one that is still running.
func TestResumeRefusedBehindAFinishedSession(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	params := func(prompt string) RunParams {
		return RunParams{
			Engine: "claude",
			Bin:    h.fake,
			CWD:    h.dir,
			Resume: "native-1",
			Turn:   TurnSpec{Prompt: prompt},
		}
	}
	finished, err := h.manager.Run(ctx, params("first"))
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor(finished.ID, StatusCompleted)
	running, err := h.manager.Run(ctx, params("hang"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = h.manager.Stop(ctx, running.ID) })
	if _, err = h.manager.Run(ctx, params("third")); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v", err)
	}
	// A fork only reads the source, so a running one does not block it.
	fork := params("fork")
	fork.Fork = true
	branched, err := h.manager.Run(ctx, fork)
	if err != nil {
		t.Fatalf("fork of a running source: %v", err)
	}
	t.Cleanup(func() { _, _ = h.manager.Stop(ctx, branched.ID) })
	if branched.ForkedFrom != "native-1" || branched.ResumedFrom != "" {
		t.Fatalf("fork provenance: %+v", branched)
	}
}

// A fork without its own native ID branches again on every turn. The source may be busy
// meanwhile, since branching only reads it.
func TestForkRetryRunsWhileTheSourceIsBusy(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	failing := sharedCLI("claude-failing", "#!/bin/sh\necho \"$@\" >> \"$FAKE_ARGS\"\nexit 1\n")
	fork, err := h.manager.Run(ctx, RunParams{
		Engine: "claude",
		Bin:    failing,
		CWD:    filepath.Dir(failing),
		Resume: "native-1",
		Fork:   true,
		Turn:   TurnSpec{Prompt: "first"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor(fork.ID, StatusFailed)
	running, err := h.manager.Run(ctx, RunParams{
		Engine: "claude",
		Bin:    h.fake,
		CWD:    h.dir,
		Resume: "native-1",
		Turn:   TurnSpec{Prompt: "hang"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = h.manager.Stop(ctx, running.ID) })
	if _, err = h.send(fork.ID, "second"); err != nil {
		t.Fatalf("retry while the source runs: %v", err)
	}
	h.waitFor(fork.ID, StatusFailed)
	if got, err := h.manager.Get(ctx, fork.ID); err != nil || got.NativeID != "" || got.ForkedFrom != "native-1" {
		t.Fatalf("the retry left the fork unlike itself: %+v, %v", got, err)
	}
}

// A message queued into a running fork still branches from the source on its next turn.
// The source may be busy: the branch only reads it. The message's --model switch applies.
func TestQueuedForkTurnBranchesWhileTheSourceIsBusy(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	marker := filepath.Join(filepath.Dir(h.args), "started")
	half := filepath.Join(h.dir, "claude-half")
	script := "#!/bin/sh\necho \"$@\" >> \"$FAKE_ARGS\"\n" +
		"if [ -f \"" + marker + "\" ]; then exec sleep 60; fi\n" +
		"touch \"" + marker + "\"\nexit 1\n"
	if err := os.WriteFile(half, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	fork, err := h.manager.Run(ctx, RunParams{
		Engine: "claude",
		Bin:    half,
		CWD:    filepath.Dir(half),
		Resume: "native-1",
		Fork:   true,
		Turn:   TurnSpec{Prompt: "first"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor(fork.ID, StatusFailed)
	if _, err = h.send(fork.ID, "second"); err != nil {
		t.Fatalf("send: %v", err)
	}
	// Wait for the fork's second invocation, which keeps its worker busy.
	deadline := time.Now().Add(15 * time.Second)
	for {
		data, _ := os.ReadFile(h.args)
		if strings.Count(string(data), "\n") >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the fork's worker did not start its turn")
		}
		time.Sleep(20 * time.Millisecond)
	}
	running, err := h.manager.Run(ctx, RunParams{
		Engine: "claude",
		Bin:    h.fake,
		CWD:    h.dir,
		Resume: "native-1",
		Turn:   TurnSpec{Prompt: "hang"},
	})
	if err != nil {
		t.Fatalf("source: %v", err)
	}
	t.Cleanup(func() {
		_, _ = h.manager.Stop(ctx, running.ID)
		_, _ = h.manager.Stop(ctx, fork.ID)
	})
	if _, err = h.manager.Send(ctx, SendParams{ID: fork.ID, Turn: TurnSpec{Prompt: "third"}, Change: &SettingsChange{Model: text("sonnet")}}); err != nil {
		t.Fatalf("queued send while the source runs: %v", err)
	}
	if got, err := h.manager.Get(ctx, fork.ID); err != nil || got.Model != "sonnet" {
		t.Fatalf("the queued send did not switch the model: %+v, %v", got, err)
	}
}

// A fork never takes its source's ID as its own, whatever a driver reports.
func TestForkIgnoresItsSourcesID(t *testing.T) {
	s := Session{ForkedFrom: "parent"}
	for _, id := range []string{"parent", ""} {
		if s.setNativeID(id); s.NativeID != "" {
			t.Fatalf("after %q: %q", id, s.NativeID)
		}
	}
	if s.setNativeID("own"); s.NativeID != "own" {
		t.Fatalf("own ID not saved: %q", s.NativeID)
	}
	plain := Session{}
	if plain.setNativeID("n"); plain.NativeID != "n" {
		t.Fatalf("plain session: %q", plain.NativeID)
	}
}

func TestArchivePreservesConcurrentWorkerState(t *testing.T) {
	h := newHarness(t)
	s := Session{Engine: "claude"}
	if err := createSession(h.state, &s); err != nil {
		t.Fatal(err)
	}
	locked, release := make(chan struct{}), make(chan struct{})
	worker := make(chan error, 1)
	go func() {
		_, err := update(h.state, s.ID, func(current *Session) error {
			close(locked)
			<-release
			current.Title = "updated by worker"
			return nil
		})
		worker <- err
	}()
	select {
	case <-locked:
	case err := <-worker:
		t.Fatalf("worker did not acquire the lock: %v", err)
	}
	archived := make(chan error, 1)
	go func() {
		_, err := h.manager.Archive(context.Background(), s.ID, true)
		archived <- err
	}()
	finishedEarly := false
	select {
	case err := <-archived:
		finishedEarly = true
		t.Errorf("archive ignored the metadata lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-worker; err != nil {
		t.Fatal(err)
	}
	if !finishedEarly {
		if err := <-archived; err != nil {
			t.Fatal(err)
		}
	}
	got, err := readSession(h.state, s.ID)
	if err != nil || !got.Archived || got.Title != "updated by worker" {
		t.Fatalf("concurrent metadata: %+v, %v", got, err)
	}
	restored, err := h.manager.Archive(context.Background(), s.ID, false)
	if err != nil || restored.Archived || !restored.Updated.Equal(got.Updated) {
		t.Fatalf("archive changed activity time: %+v, %v", restored, err)
	}
}
