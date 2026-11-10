//go:build darwin || linux

package session

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// The transcript records the task as it was given. The rendered history goes to the CLI
// only, or the history would be stored twice and counted twice by the next import.
func TestImportRecordsOnlyTheTask(t *testing.T) {
	h := newHarness(t)
	const task = "what was the word?"
	next, err := h.manager.Run(context.Background(), RunParams{
		Engine: "claude",
		Bin:    h.fake,
		CWD:    filepath.Dir(h.fake),
		Import: &ImportSpec{From: "old:session", Events: []engine.Event{{Type: engine.TypeUser, Text: "the word is pineapple"}}},
		Turn:   TurnSpec{Prompt: task},
	})
	if err != nil {
		t.Fatal(err)
	}
	finished := h.waitFor(next.ID, StatusCompleted)
	if finished.ImportPrompt != "" {
		t.Fatalf("import prompt kept after the first turn: %q", finished.ImportPrompt)
	}
	var users []string
	reached := false
	for _, event := range h.transcript(next.ID).Events {
		if event.Type == engine.TypeUser && !event.Imported {
			users = append(users, event.Text)
		}
		if event.Type == engine.TypeAssistant && strings.Contains(event.Text, "pineapple") {
			reached = true
		}
	}
	if len(users) != 1 || users[0] != task {
		t.Fatalf("user events = %q", users)
	}
	if !reached {
		t.Fatal("the CLI did not receive the imported conversation")
	}
}

// A worker that fails leaves Active in place, so a failed session can hold a live CLI.
func TestStopEndsACLILeftByAFailedWorker(t *testing.T) {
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
	h.killWorker(session.ID)
	if !proc.Alive() {
		t.Fatalf("CLI not running: %+v", proc)
	}
	if _, err := update(h.manager.root, session.ID, func(s *Session) error {
		s.Status, s.Error = StatusFailed, "serve failed"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	stopped, err := h.manager.Stop(context.Background(), session.ID)
	if err != nil || stopped.Status != StatusCancelled || stopped.Active != nil {
		t.Fatalf("stop: %+v %v", stopped, err)
	}
	if proc.Alive() {
		t.Fatal("stop left the CLI running")
	}
}

// An ended turn stays ended: its status does not become cancelled.
func TestStopLeavesAnEndedSessionAlone(t *testing.T) {
	h := newHarness(t)
	for _, status := range []string{StatusCompleted, StatusFailed, StatusIncomplete, StatusCancelled} {
		session := Session{Engine: "claude", Status: status}
		if err := createSession(h.manager.root, &session); err != nil {
			t.Fatal(err)
		}
		stopped, err := h.manager.Stop(context.Background(), session.ID)
		if err != nil || stopped.Status != status {
			t.Fatalf("%s: %+v %v", status, stopped, err)
		}
	}
}

// When a new session cannot start, the caller is told, and nothing may run it later.
func TestFailedLaunchLeavesNothingToRun(t *testing.T) {
	h := newHarness(t)
	session := Session{Engine: "claude", Binary: h.fake, CWD: filepath.Dir(h.fake), Status: StatusInProgress, Phase: PhaseStarting, Queue: []Job{{TurnSpec: TurnSpec{Prompt: "task"}}}, ImportPrompt: "history and task"}
	if err := createSession(h.manager.root, &session); err != nil {
		t.Fatal(err)
	}
	// A directory where the transcript goes makes writing the opening events fail.
	if err := os.Mkdir(filepath.Join(h.manager.root, session.ID, "events.jsonl"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := h.manager.launch(session.ID, []engine.Event{{Type: engine.TypeUser, Text: "old"}}); err == nil {
		t.Fatal("launch reported no error")
	}
	// Age it past the grace period, after which a starting session counts as lost.
	got, err := readSession(h.manager.root, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	got.Updated = got.Updated.Add(-2 * startingGrace)
	if err = writeSession(h.manager.root, got); err != nil {
		t.Fatal(err)
	}
	seen, err := h.manager.Get(context.Background(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Status != StatusFailed || len(seen.Queue) != 0 || seen.ImportPrompt != "" || seen.Error == "" {
		t.Fatalf("session = %+v", seen)
	}
}

// The notice about dropped messages is written before the cancelled status, so a follower
// that sees the status and then reads the transcript finds it.
func checkDroppedNotice(t *testing.T, h *harness, id string, dropped int) {
	t.Helper()
	found := false
	for _, event := range h.transcript(id).Events {
		found = found || event.Type == engine.TypeNotice && event.Text == droppedNotice(dropped)
	}
	if !found {
		t.Fatalf("no notice for %d dropped messages: %+v", dropped, h.transcript(id).Events)
	}
	dir := filepath.Join(h.manager.root, id)
	events, err := os.Stat(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	status, err := os.Stat(filepath.Join(dir, "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	if events.ModTime().After(status.ModTime()) {
		t.Fatalf("transcript written %v after the status", events.ModTime().Sub(status.ModTime()))
	}
}

func TestDroppedNoticeComesBeforeTheStatus(t *testing.T) {
	t.Run("no worker", func(t *testing.T) {
		h := newHarness(t)
		session := Session{Engine: "claude", Status: StatusInProgress, Queue: []Job{{TurnSpec: TurnSpec{Prompt: "a"}}, {TurnSpec: TurnSpec{Prompt: "b"}}}}
		if err := createSession(h.manager.root, &session); err != nil {
			t.Fatal(err)
		}
		if stopped, err := h.manager.Stop(context.Background(), session.ID); err != nil || stopped.Status != StatusCancelled {
			t.Fatalf("stop: %+v %v", stopped, err)
		}
		checkDroppedNotice(t, h, session.ID, 2)
	})
	t.Run("worker", func(t *testing.T) {
		h := newHarness(t)
		session := h.run("hang")
		// Asking for another effort keeps the message out of the running turn.
		if sent, err := h.manager.Send(context.Background(), SendParams{ID: session.ID, Turn: TurnSpec{Prompt: "next"}, Change: &SettingsChange{Effort: text("high")}}); err != nil || sent.Mode != "queued" {
			t.Fatalf("send: %+v %v", sent, err)
		}
		if stopped, err := h.manager.Stop(context.Background(), session.ID); err != nil || stopped.Status != StatusCancelled {
			t.Fatalf("stop: %+v %v", stopped, err)
		}
		checkDroppedNotice(t, h, session.ID, 1)
	})
}

// TestRemoveQueuedTakesBackAWaitingMessage: the window's edit and delete
// remove only a message that has not started, and a queue left empty puts the
// session back at rest instead of leaving it in progress.
func TestRemoveQueuedTakesBackAWaitingMessage(t *testing.T) {
	h := newHarness(t)
	session := Session{Engine: "claude", Status: StatusInProgress, Queue: []Job{
		{TurnID: "t1", TurnSpec: TurnSpec{Prompt: "first"}},
		{TurnID: "t2", TurnSpec: TurnSpec{Prompt: "second"}},
	}}
	if err := createSession(h.manager.root, &session); err != nil {
		t.Fatal(err)
	}
	if err := h.manager.RemoveQueued(context.Background(), session.ID, "t1"); err != nil {
		t.Fatal(err)
	}
	got, err := readSession(h.manager.root, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Queue) != 1 || got.Queue[0].TurnID != "t2" {
		t.Fatalf("queue after removal = %+v, want only t2", got.Queue)
	}
	if got.Status != StatusInProgress {
		t.Fatalf("status with a message left = %q, want in_progress", got.Status)
	}
	if err := h.manager.RemoveQueued(context.Background(), session.ID, "t1"); err == nil {
		t.Fatal("removing an already removed message did not fail")
	}

	if err := h.manager.RemoveQueued(context.Background(), session.ID, "t2"); err != nil {
		t.Fatal(err)
	}
	got, err = readSession(h.manager.root, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Queue) != 0 || got.Status != StatusCompleted {
		t.Fatalf("after removing the last message: queue=%+v status=%q, want empty and completed", got.Queue, got.Status)
	}
}

// The cursor moves past everything read, so a tail after a cursor would lose events.
func TestReadRefusesATailAfterACursor(t *testing.T) {
	h := newHarness(t)
	session := Session{Engine: "claude", Status: StatusCompleted}
	if err := createSession(h.manager.root, &session); err != nil {
		t.Fatal(err)
	}
	if _, err := h.manager.Read(context.Background(), ReadParams{ID: session.ID, After: 1, Tail: 1}); err == nil {
		t.Fatal("a tail after a cursor was accepted")
	}
}
