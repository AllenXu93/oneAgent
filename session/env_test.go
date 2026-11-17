//go:build darwin || linux

package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// dumpEnv points the fake CLIs at a file that receives the FAKE_* variables each run
// sees, so a test can read what environment a turn's process actually started with.
func (h *harness) dumpEnv() string {
	path := filepath.Join(filepath.Dir(h.fake), "env")
	h.t.Setenv("FAKE_ENV_DUMP", path)
	return path
}

func readDump(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

// The session's env reaches every turn, and a send's env applies to its own turn only.
func TestEnvReachesEachTurn(t *testing.T) {
	h := newHarness(t)
	dump := h.dumpEnv()
	started, err := h.manager.Run(context.Background(), RunParams{
		Engine:   "claude",
		Bin:      h.fake,
		CWD:      filepath.Dir(h.fake),
		Settings: SessionSettings{Env: map[string]string{"FAKE_BASE": "one"}},
		Turn:     TurnSpec{Prompt: "first"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitForText(started.ID, "echo first")
	h.waitFor(started.ID, StatusCompleted)
	if got := readDump(t, dump); !strings.Contains(got, "FAKE_BASE=one\n") {
		t.Fatalf("first turn env = %q", got)
	}

	// A send's env overrides the session's for the turn it starts.
	_ = os.Remove(dump)
	sent, err := h.send2(SendParams{ID: started.ID, Turn: TurnSpec{Prompt: "second", Env: map[string]string{"FAKE_BASE": "two", "FAKE_TURN": "x"}}})
	if err != nil {
		t.Fatal(err)
	}
	h.waitForText(started.ID, "echo second")
	h.waitFor(started.ID, StatusCompleted)
	got := readDump(t, dump)
	if !strings.Contains(got, "FAKE_BASE=two\n") || !strings.Contains(got, "FAKE_TURN=x\n") || strings.Contains(got, "FAKE_BASE=one") {
		t.Fatalf("second turn env = %q", got)
	}
	if sent.Mode != "started" {
		t.Fatalf("mode = %q", sent.Mode)
	}

	// The override lasted one turn: the session's env is what runs next.
	_ = os.Remove(dump)
	if _, err = h.send(started.ID, "third"); err != nil {
		t.Fatal(err)
	}
	h.waitForText(started.ID, "echo third")
	h.waitFor(started.ID, StatusCompleted)
	got = readDump(t, dump)
	if !strings.Contains(got, "FAKE_BASE=one\n") || strings.Contains(got, "FAKE_TURN") {
		t.Fatalf("third turn env = %q", got)
	}
}

// A message with env cannot join the running turn: its process already has an
// environment. It waits for a turn of its own, which runs with it.
func TestSendWithEnvIsQueuedNotSteered(t *testing.T) {
	h := newHarness(t)
	dump := h.dumpEnv()
	session := h.runEngine("codex", testBinary(t), nil, "hang")
	h.waitForText(session.ID, "ready")
	time.Sleep(500 * time.Millisecond)
	queued, err := h.send2(SendParams{ID: session.ID, Turn: TurnSpec{Prompt: "with env", Env: map[string]string{"FAKE_TURN": "t1"}}})
	if err != nil || queued.Mode != "queued" {
		t.Fatalf("send: %+v %v", queued, err)
	}
	// A plain message still steers, and ends the running turn so the queued one starts.
	if steered, err := h.send(session.ID, "stop"); err != nil || steered.Mode != "steered" {
		t.Fatalf("plain send: %+v %v", steered, err)
	}
	h.waitForText(session.ID, "echo with env")
	h.waitFor(session.ID, StatusCompleted)
	got := readDump(t, dump)
	if !strings.Contains(got, "FAKE_TURN=t1\n") {
		t.Fatalf("queued turn env = %q", got)
	}
}

// A session records the names its filter kept, not their values; a manager without the
// filter applies the record, which is what a takeover from another process does.
func TestWorkerEnvUsesTheRecordedNames(t *testing.T) {
	t.Setenv("SENTA_DAEMON_TOKEN", "daemon")
	t.Setenv("FOO_SECRET", "secret")
	t.Setenv("FOO_KEEP", "keep")
	m := &Manager{}
	env := m.workerEnv(Session{EnvNames: []string{"FOO_KEEP"}})
	if len(env) != 1 || env[0] != "FOO_KEEP=keep" {
		t.Fatalf("recorded names = %q", env)
	}
	// A session from before the field keeps the old default: no service credentials.
	env = m.workerEnv(Session{})
	if containsEnv(env, "SENTA_DAEMON_TOKEN") || !containsEnv(env, "FOO_SECRET") {
		t.Fatalf("default filter = %q", env)
	}
	// A recorded empty list means the session inherits nothing.
	if env = m.workerEnv(Session{EnvNames: []string{}}); len(env) != 0 {
		t.Fatalf("empty record = %q", env)
	}
}

func containsEnv(env []string, name string) bool {
	for _, entry := range env {
		if key, _, ok := strings.Cut(entry, "="); ok && key == name {
			return true
		}
	}
	return false
}

// A host's filter reaches both the worker and its CLIs. A second manager without the
// filter still applies the rule recorded at creation.
func TestEnvFilterReachesWorkerAndCLI(t *testing.T) {
	h := newHarness(t)
	t.Setenv("SENTA_DAEMON_TOKEN", "daemon")
	t.Setenv("FOO_SECRET", "secret")
	t.Setenv("FOO_KEEP", "keep")
	t.Setenv("FAKE_ENV_GREP", "^(FAKE_|SENTA_|FOO_)")
	dump := h.dumpEnv()
	filter := func(env []string) []string {
		var kept []string
		for _, entry := range engine.AgentEnvFrom(env) {
			if name, _, _ := strings.Cut(entry, "="); !strings.HasSuffix(name, "_SECRET") {
				kept = append(kept, entry)
			}
		}
		return kept
	}
	manager, err := NewManager(Options{StateDir: h.state, EnvFilter: filter})
	if err != nil {
		t.Fatal(err)
	}
	h.manager = manager
	started, err := manager.Run(context.Background(), RunParams{
		Engine:   "claude",
		Bin:      h.fake,
		CWD:      filepath.Dir(h.fake),
		Settings: SessionSettings{Env: map[string]string{"FAKE_BASE": "one"}},
		Turn:     TurnSpec{Prompt: "first"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor(started.ID, StatusCompleted)
	recorded, err := manager.Get(context.Background(), started.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"SENTA_DAEMON_TOKEN", "FOO_SECRET"} {
		if containsName(recorded.EnvNames, secret) {
			t.Fatalf("%s was recorded: %q", secret, recorded.EnvNames)
		}
	}
	if !containsName(recorded.EnvNames, "FOO_KEEP") {
		t.Fatalf("FOO_KEEP was not recorded: %q", recorded.EnvNames)
	}
	got := readDump(t, dump)
	if !strings.Contains(got, "FOO_KEEP=keep\n") || !strings.Contains(got, "FAKE_BASE=one\n") {
		t.Fatalf("CLI env = %q", got)
	}
	if strings.Contains(got, "FOO_SECRET") || strings.Contains(got, "SENTA_DAEMON_TOKEN") {
		t.Fatalf("CLI env leaked a secret: %q", got)
	}

	// A manager that has no filter still applies the session's record.
	_ = os.Remove(dump)
	other, err := NewManager(Options{StateDir: h.state})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = other.Send(context.Background(), SendParams{ID: started.ID, Turn: TurnSpec{Prompt: "second"}}); err != nil {
		t.Fatal(err)
	}
	h.waitForText(started.ID, "echo second")
	h.waitFor(started.ID, StatusCompleted)
	got = readDump(t, dump)
	if !strings.Contains(got, "FOO_KEEP=keep\n") {
		t.Fatalf("second turn env = %q", got)
	}
	if strings.Contains(got, "FOO_SECRET") || strings.Contains(got, "SENTA_DAEMON_TOKEN") {
		t.Fatalf("second turn env leaked a secret: %q", got)
	}
}

// A filter can change or remove a value but cannot introduce a variable that was not
// in the environment it was given.
func TestEnvFilterCannotAddVariables(t *testing.T) {
	base := []string{"PATH=/bin", "FOO=one"}
	got := keepEnvNames(base, []string{"FOO=two", "INJECTED=1"})
	if len(got) != 1 || got[0] != "FOO=two" {
		t.Fatalf("filtered = %q", got)
	}
}

// A filter that removes everything would start a CLI with no PATH or HOME, so Run
// refuses it before any session exists.
func TestRunRefusesAnEmptyEnvironment(t *testing.T) {
	h := newHarness(t)
	manager, err := NewManager(Options{StateDir: h.state, EnvFilter: func([]string) []string { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	_, err = manager.Run(context.Background(), RunParams{
		Engine: "claude", Bin: h.fake, CWD: filepath.Dir(h.fake), Turn: TurnSpec{Prompt: "first"},
	})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "environment") {
		t.Fatalf("run = %v", err)
	}
}

func containsName(names []string, name string) bool {
	for _, entry := range names {
		if entry == name {
			return true
		}
	}
	return false
}

// A bad environment is refused before a session is created.
func TestEnvIsChecked(t *testing.T) {
	if err := (RunParams{
		Engine:   "claude",
		Settings: SessionSettings{Env: map[string]string{"A=B": "1"}},
		Turn:     TurnSpec{Prompt: "x"},
	}).Validate(); err == nil {
		t.Fatal("run accepted a name with =")
	}
	if err := (SendParams{ID: "x", Turn: TurnSpec{Prompt: "t", Env: map[string]string{"": "1"}}}).Validate(); err == nil {
		t.Fatal("send accepted an empty name")
	}
}

// A queue entry saved before jobs had an environment reads as a plain prompt.
func TestQueueEntryFromAnEarlierVersion(t *testing.T) {
	var job Job
	if err := job.UnmarshalJSON([]byte(`"task"`)); err != nil || job.Prompt != "task" || job.Env != nil {
		t.Fatalf("job = %+v, %v", job, err)
	}
	if err := job.UnmarshalJSON([]byte(`{"prompt":"task","env":{"A":"1"}}`)); err != nil || job.Prompt != "task" || job.Env["A"] != "1" {
		t.Fatalf("job = %+v, %v", job, err)
	}
}

func TestManagedIdentityEnvironmentCannotBeOverridden(t *testing.T) {
	h := newHarness(t)
	dump := h.dumpEnv()
	t.Setenv("FAKE_ENV_GREP", "^ONEAGENT_")
	started, err := h.manager.Run(context.Background(), RunParams{
		Engine: "claude", Bin: h.fake, CWD: filepath.Dir(h.fake),
		Settings: SessionSettings{Env: map[string]string{SessionIDEnv: "wrong-parent", StateDirEnv: "/wrong"}},
		Turn:     TurnSpec{Prompt: "first", Env: map[string]string{SessionIDEnv: "wrong-turn"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor(started.ID, StatusCompleted)
	for _, want := range []string{SessionIDEnv + "=" + started.ID + "\n", StateDirEnv + "=" + h.manager.Root() + "\n"} {
		if got := readDump(t, dump); !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
}

func TestNotificationDeliveryIsIdempotent(t *testing.T) {
	h := newHarness(t)
	started := h.run("first")
	h.waitFor(started.ID, StatusCompleted)
	first, err := h.manager.SendNotification(context.Background(), started.ID, "watch/key", "done")
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor(started.ID, StatusCompleted)
	second, err := h.manager.SendNotification(context.Background(), started.ID, "watch/key", "done")
	if err != nil || second.TurnID != first.TurnID {
		t.Fatalf("retry: %+v, %v", second, err)
	}
	h.waitFor(started.ID, StatusCompleted)
	count := 0
	for _, event := range h.transcript(started.ID).Events {
		if event.Type == engine.TypeUser && event.Text == "done" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("notification executed %d times", count)
	}
}
