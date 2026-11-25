//go:build darwin || linux

package session

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// A message that arrives as the worker finishes its last turn must not be appended
// after next() has decided to exit: it would wait in the queue with no worker left
// to run it. input takes queueSteer for the append, so it waits for that decision
// and, finding the worker closed, answers Retry for the sender to start a new one.
func TestInputWaitsForTheWorkerExitDecision(t *testing.T) {
	m, err := NewManager(Options{StateDir: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	session := Session{Engine: "claude", CWD: "/work", Status: StatusInProgress, Phase: PhaseStarting}
	if err = createSession(m.root, &session); err != nil {
		t.Fatal(err)
	}
	dir, err := sessionDir(m.root, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	w := &worker{root: m.root, id: session.ID, dir: dir, stderr: io.Discard}

	// Hold the lock next() takes for its check, as if it were deciding right now.
	w.queueSteer.Lock()
	done := make(chan reply, 1)
	go func() {
		done <- w.input(message{Type: "input", TurnID: newTurnID(), TurnSpec: TurnSpec{Prompt: "late"}})
	}()
	time.Sleep(200 * time.Millisecond)
	if got, err := readSession(m.root, session.ID); err != nil {
		t.Fatal(err)
	} else if len(got.Queue) != 0 {
		t.Fatal("input queued the message while next() was deciding the worker was done")
	}
	// next() finds nothing and closes the worker; the waiting input must not queue.
	w.mu.Lock()
	w.closing = true
	w.mu.Unlock()
	w.queueSteer.Unlock()

	if resp := <-done; !resp.Retry {
		t.Fatalf("reply = %+v, want Retry", resp)
	}
	if got, err := readSession(m.root, session.ID); err != nil {
		t.Fatal(err)
	} else if len(got.Queue) != 0 {
		t.Fatal("a message joined the queue of a closed worker")
	}
}

// Delta events are for the live sink only. If a managed turn ever asks for them, they
// must still take no Seq and stay out of the transcript.
func TestDeltasNeverReachTheTranscript(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "transcript")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	w := &worker{log: file, stderr: io.Discard, turn: 1, turnID: "t1"}

	w.parsedEvent(engine.Event{Type: engine.TypeAssistantDelta, Text: "he", StreamID: "s1"})
	w.parsedEvent(engine.Event{Type: engine.TypeThinkingDelta, Text: "hm", StreamID: "s2"})
	w.parsedEvent(engine.Event{Type: engine.TypeAssistant, Text: "hello", StreamID: "s1"})

	if w.seq != 1 {
		t.Fatalf("seq = %d, want 1: deltas must not take a number", w.seq)
	}
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `"type":"assistant"`) || strings.Contains(lines[0], "delta") {
		t.Fatalf("transcript = %q", data)
	}
}
