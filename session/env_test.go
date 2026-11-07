//go:build darwin || linux

package session

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
