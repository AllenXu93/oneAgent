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
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/store"
)

// waitForRunningTurn waits until the session has a turn whose process has started,
// which is when cancel can reach it.
func (h *harness) waitForRunningTurn(id string) Session {
	h.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		s, err := h.manager.Get(context.Background(), id)
		if err == nil && s.Active != nil && s.Active.Proc.PID != 0 {
			return s
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("session %s never started a turn", id)
	return Session{}
}

// Every finished turn leaves a result a host can read back, by the ID the send returned.
func TestTurnResultsAreSaved(t *testing.T) {
	h := newHarness(t)
	started := h.run("first")
	if started.TurnID == "" {
		t.Fatal("run returned no turn ID")
	}
	h.waitForText(started.ID, "echo first")
	h.waitFor(started.ID, StatusCompleted)
	ctx := context.Background()
	result, err := h.manager.Turn(ctx, started.ID, started.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StatusCompleted || result.N != 1 || result.NativeID != "native-1" || result.Output != "ok" {
		t.Fatalf("result = %+v", result)
	}
	// A host that restarted still finds it.
	again, err := NewManager(Options{StateDir: h.state})
	if err != nil {
		t.Fatal(err)
	}
	result, err = again.Turn(ctx, started.ID, started.TurnID)
	if err != nil || result.Status != StatusCompleted || result.Output != "ok" {
		t.Fatalf("after restart: %+v %v", result, err)
	}
}

// Send says which turn the message became, whether it started one or joined one.
func TestSendReturnsTheTurnOfTheMessage(t *testing.T) {
	h := newHarness(t)
	session := h.run("first")
	h.waitFor(session.ID, StatusCompleted)
	sent, err := h.send(session.ID, "second")
	if err != nil || sent.Mode != "started" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	if sent.TurnID == "" || sent.TurnID == session.TurnID {
		t.Fatalf("turn ID = %q, first was %q", sent.TurnID, session.TurnID)
	}
	h.waitForText(session.ID, "echo second")
	h.waitFor(session.ID, StatusCompleted)
	result, err := h.manager.Turn(context.Background(), session.ID, sent.TurnID)
	if err != nil || result.Status != StatusCompleted || result.Output != "ok" {
		t.Fatalf("result = %+v %v", result, err)
	}
}

// A steered message belongs to the turn that was already running.
func TestSteeredMessageReturnsTheRunningTurn(t *testing.T) {
	h := newHarness(t)
	session := h.runEngine("codex", testBinary(t), nil, "hang")
	h.waitForText(session.ID, "ready")
	time.Sleep(500 * time.Millisecond)
	running, err := h.manager.Get(context.Background(), session.ID)
	if err != nil || running.Active == nil {
		t.Fatalf("running = %+v %v", running, err)
	}
	sent, err := h.send(session.ID, "go on")
	if err != nil || sent.Mode != "steered" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	if sent.TurnID != running.Active.ID {
		t.Fatalf("turn ID = %q, running was %q", sent.TurnID, running.Active.ID)
	}
	h.waitFor(session.ID, StatusCompleted)
}

// Cancelling one turn ends it as cancelled and leaves the session ready for the next
// message: this is not Stop.
func TestCancelEndsOneTurnAndKeepsTheSession(t *testing.T) {
	h := newHarness(t)
	session := h.run("hang")
	running := h.waitForRunningTurn(session.ID)
	result, err := h.manager.Cancel(context.Background(), session.ID, running.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StatusCancelled || result.ID != running.TurnID {
		t.Fatalf("result = %+v", result)
	}
	h.waitFor(session.ID, StatusCompleted)
	if got, err := h.manager.Turn(context.Background(), session.ID, running.TurnID); err != nil || got.Status != StatusCancelled {
		t.Fatalf("turn after cancel: %+v %v", got, err)
	}
	sent, err := h.send(session.ID, "after")
	if err != nil || sent.Mode != "started" {
		t.Fatalf("send after cancel: %+v %v", sent, err)
	}
	h.waitForText(session.ID, "echo after")
	h.waitFor(session.ID, StatusCompleted)
	if got, err := h.manager.Turn(context.Background(), session.ID, sent.TurnID); err != nil || got.Status != StatusCompleted {
		t.Fatalf("turn after cancel: %+v %v", got, err)
	}
}

// A killed worker is taken over, and the turn it was running still has a result under
// the ID the host was given.
func TestTurnResultsSurviveATakeover(t *testing.T) {
	h := newHarness(t)
	started := h.run("slow")
	h.waitForText(started.ID, "part one")
	h.killWorker(started.ID)
	finished := h.waitFor(started.ID, StatusCompleted)
	if finished.TurnID != started.TurnID {
		t.Fatalf("turn ID = %q, started was %q", finished.TurnID, started.TurnID)
	}
	result, err := h.manager.Turn(context.Background(), started.ID, started.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StatusCompleted || result.Output != "ok" || result.NativeID != "native-1" {
		t.Fatalf("result = %+v", result)
	}
}

// Cancelling works when the worker that ran the turn was killed: the turn is ended and
// the session takes another message.
func TestCancelAfterATakeover(t *testing.T) {
	h := newHarness(t)
	session := h.run("hang")
	running := h.waitForRunningTurn(session.ID)
	h.killWorker(session.ID)
	result, err := h.manager.Cancel(context.Background(), session.ID, running.TurnID)
	if err != nil || result.Status != StatusCancelled || result.ID != running.TurnID {
		t.Fatalf("cancel: %+v %v", result, err)
	}
	h.waitFor(session.ID, StatusCompleted)
	sent, err := h.send(session.ID, "after")
	if err != nil || sent.Mode != "started" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	h.waitForText(session.ID, "echo after")
	h.waitFor(session.ID, StatusCompleted)
	if got, err := h.manager.Turn(context.Background(), session.ID, sent.TurnID); err != nil || got.Status != StatusCompleted {
		t.Fatalf("turn = %+v %v", got, err)
	}
}

// A queued turn can be cancelled before it starts; it never runs.
func TestCancelDropsAQueuedTurn(t *testing.T) {
	h := newHarness(t)
	session := h.run("hang")
	running := h.waitForRunningTurn(session.ID)
	queued, err := h.send2(SendParams{ID: session.ID, Turn: TurnSpec{Prompt: "never runs", Env: map[string]string{"FAKE_TURN": "q"}}})
	if err != nil || queued.Mode != "queued" {
		t.Fatalf("send: %+v %v", queued, err)
	}
	result, err := h.manager.Cancel(context.Background(), session.ID, queued.TurnID)
	if err != nil || result.Status != StatusCancelled {
		t.Fatalf("cancel: %+v %v", result, err)
	}
	// The running turn is ended so the session can rest; the cancelled one stays unrun.
	if _, err = h.manager.Cancel(context.Background(), session.ID, running.TurnID); err != nil {
		t.Fatal(err)
	}
	h.waitFor(session.ID, StatusCompleted)
	for _, text := range h.texts(session.ID) {
		if text == "echo never runs" {
			t.Fatalf("the cancelled turn ran: %v", h.texts(session.ID))
		}
	}
}

// A message can reach a worker just as it finishes its last turn. If the append loses
// that race, the session rests with the message still queued. Looking at the session
// must start a worker to run it instead of leaving it stranded until the next send.
func TestStrandedQueuedMessageRuns(t *testing.T) {
	h := newHarness(t)
	session := h.run("first")
	h.waitFor(session.ID, StatusCompleted)
	turnID := newTurnID()
	if _, err := update(h.manager.root, session.ID, func(s *Session) error {
		s.Queue = append(s.Queue, Job{TurnID: turnID, Kind: JobMessage, TurnSpec: TurnSpec{Prompt: "late"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Reading the transcript inspects the session, which recovers the stranded work.
	h.waitForText(session.ID, "echo late")
	h.waitFor(session.ID, StatusCompleted)
	result, err := h.manager.Turn(context.Background(), session.ID, turnID)
	if err != nil || result.Status != StatusCompleted {
		t.Fatalf("turn = %+v, %v", result, err)
	}
}

// Labels belong to the host, can be changed, and select sessions in a list.
func TestLabelsAreSetChangedAndListed(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	session, err := h.manager.Run(ctx, RunParams{
		Engine:   "claude",
		Bin:      h.fake,
		CWD:      filepath.Dir(h.fake),
		Settings: SessionSettings{Labels: map[string]string{"host": "senate", "purpose": "chat"}},
		Turn:     TurnSpec{Prompt: "first"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor(session.ID, StatusCompleted)
	found, err := h.manager.List(ctx, ListOptions{Labels: map[string]string{"host": "senate"}})
	if err != nil || len(found) != 1 || found[0].Labels["purpose"] != "chat" {
		t.Fatalf("list = %+v %v", found, err)
	}
	if found, err = h.manager.List(ctx, ListOptions{Labels: map[string]string{"host": "other"}}); err != nil || len(found) != 0 {
		t.Fatalf("other host = %+v %v", found, err)
	}
	changed, err := h.manager.Set(ctx, SetParams{ID: session.ID, Labels: map[string]string{"purpose": "", "scope": "turn"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := changed.Labels["purpose"]; ok || changed.Labels["scope"] != "turn" || changed.Labels["host"] != "senate" {
		t.Fatalf("labels = %+v", changed.Labels)
	}
	rows, _, err := h.manager.ListMerged(ctx, nil, ListOptions{Managed: true, Labels: map[string]string{"scope": "turn"}})
	if err != nil || len(rows) != 1 || rows[0].ManagedID != session.ID {
		t.Fatalf("merged = %+v %v", rows, err)
	}
}

// A system prompt reaches the CLI's process.
func TestSessionRequestFieldsReachTheCLI(t *testing.T) {
	h := newHarness(t)
	session, err := h.manager.Run(context.Background(), RunParams{
		Engine:   "claude",
		Bin:      h.fake,
		CWD:      filepath.Dir(h.fake),
		Settings: SessionSettings{SystemPrompt: "be brief"},
		Turn:     TurnSpec{Prompt: "first"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitForText(session.ID, "echo first")
	h.waitFor(session.ID, StatusCompleted)
	if calls := h.calls(); !strings.Contains(calls, "--system-prompt be brief") {
		t.Fatalf("argv = %s", calls)
	}
}

// What a CLI cannot do is refused when the host asks, not when the turn runs.
func TestUnsupportedRequestIsRefusedUpFront(t *testing.T) {
	if err := (RunParams{
		Engine:   "agy",
		Settings: SessionSettings{SystemPrompt: "be brief"},
		Turn:     TurnSpec{Prompt: "x"},
	}).Validate(); err == nil {
		t.Fatal("agy accepted a system prompt")
	}
	// The same CLI takes one in tool-less mode, through its agent file.
	if err := (RunParams{
		Engine:   "agy",
		Settings: SessionSettings{NoTools: true, SystemPrompt: "be brief"},
		Turn:     TurnSpec{Prompt: "x"},
	}).Validate(); err != nil {
		t.Fatalf("agy refused a tool-less system prompt: %v", err)
	}
	if err := (RunParams{
		Engine:   "agy",
		Settings: SessionSettings{NoTools: true},
		Turn:     TurnSpec{Prompt: "x", Images: []string{"/tmp/a.png"}},
	}).Validate(); err == nil {
		t.Fatal("agy accepted an image in tool-less mode")
	}
	h := newHarness(t)
	session := Session{Engine: "agy", Status: StatusCompleted, SessionSettings: SessionSettings{NoTools: true}}
	if err := createSession(h.manager.root, &session); err != nil {
		t.Fatal(err)
	}
	_, err := h.manager.Send(context.Background(), SendParams{ID: session.ID, Turn: TurnSpec{Prompt: "look", Images: []string{"/tmp/a.png"}}})
	if err == nil || !strings.Contains(err.Error(), "images") {
		t.Fatalf("send: %v", err)
	}
}

// Old metadata, whose queue holds jobs without turn IDs, still runs, and the turn gets
// an ID of its own.
func TestQueueFromAnEarlierVersionGetsTurnIDs(t *testing.T) {
	h := newHarness(t)
	session := Session{Engine: "claude", Binary: h.fake, CWD: filepath.Dir(h.fake), Status: StatusInProgress, Phase: PhaseStarting, Queue: []Job{{TurnSpec: TurnSpec{Prompt: "old"}}}}
	if err := createSession(h.manager.root, &session); err != nil {
		t.Fatal(err)
	}
	if err := h.manager.launch(session.ID, nil); err != nil {
		t.Fatal(err)
	}
	h.waitForText(session.ID, "echo old")
	finished := h.waitFor(session.ID, StatusCompleted)
	if finished.TurnID == "" {
		t.Fatal("the turn got no ID")
	}
	if result, err := h.manager.Turn(context.Background(), session.ID, finished.TurnID); err != nil || result.Status != StatusCompleted {
		t.Fatalf("result = %+v %v", result, err)
	}
}

// A turn's labels are the host's, come back with its result, and a labelled message
// starts a turn of its own rather than steering the running one.
func TestTurnLabelsAreSavedWithTheTurn(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	session, err := h.manager.Run(ctx, RunParams{
		Engine:   "claude",
		Bin:      h.fake,
		CWD:      filepath.Dir(h.fake),
		Settings: SessionSettings{Labels: map[string]string{"host": "senate"}},
		Turn:     TurnSpec{Prompt: "first", Labels: map[string]string{"stage": "one"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor(session.ID, StatusCompleted)
	result, err := h.manager.Turn(ctx, session.ID, session.TurnID)
	if err != nil || result.Labels["stage"] != "one" {
		t.Fatalf("first turn = %+v %v", result, err)
	}
	if got, _ := h.manager.Get(ctx, session.ID); got.Labels["host"] != "senate" {
		t.Fatalf("session labels = %+v", got.Labels)
	}
	// A labelled message does not steer: it becomes the input of its own turn.
	running := h.run("hang")
	h.waitForRunningTurn(running.ID)
	queued, err := h.manager.Send(ctx, SendParams{ID: running.ID, Turn: TurnSpec{Prompt: "later", Labels: map[string]string{"stage": "two"}}})
	if err != nil || queued.Mode != "queued" {
		t.Fatalf("send: %+v %v", queued, err)
	}
	if _, err = h.manager.Cancel(ctx, running.ID, running.TurnID); err != nil {
		t.Fatal(err)
	}
	h.waitForText(running.ID, "echo later")
	result, err = h.manager.WaitTurn(ctx, running.ID, queued.TurnID)
	if err != nil || result.Status != StatusCompleted || result.Labels["stage"] != "two" {
		t.Fatalf("second turn = %+v %v", result, err)
	}
}

// Turn labels belong to the session file, so a killed worker's replacement reports
// them with the turn too.
func TestTurnLabelsSurviveATakeover(t *testing.T) {
	h := newHarness(t)
	session, err := h.manager.Run(context.Background(), RunParams{
		Engine: "claude",
		Bin:    h.fake,
		CWD:    filepath.Dir(h.fake),
		Turn:   TurnSpec{Prompt: "slow", Labels: map[string]string{"stage": "one"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitForText(session.ID, "part one")
	h.killWorker(session.ID)
	result, err := h.manager.WaitTurn(context.Background(), session.ID, session.TurnID)
	if err != nil || result.Status != StatusCompleted || result.Labels["stage"] != "one" {
		t.Fatalf("turn after takeover = %+v %v", result, err)
	}
}

// A send another process refused because it owns the conversation did not run,
// so the session rests incomplete instead of failed and can take the next message.
func TestBusyStartKeepsTheSessionUsable(t *testing.T) {
	status, errText, reason := (&worker{lastBusy: true}).resting()
	if status != StatusIncomplete || errText != "" || reason != store.ReasonBusy {
		t.Fatalf("resting = %q %q %q, want incomplete/busy", status, errText, reason)
	}

	status, kind := turnStatus(ActiveTurn{}, engine.Result{Err: engine.ErrSessionBusy}, false, false, false)
	if status != StatusIncomplete || kind != ErrorKindBusy {
		t.Fatalf("turn = %q %q, want incomplete/busy", status, kind)
	}
}

// A deadline ends the turn as incomplete with a kind the host can act on, and the
// session takes the next message: this is not a failed session.
func TestDeadlineEndsATurnAndKeepsTheSession(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	session, err := h.manager.Run(ctx, RunParams{
		Engine: "claude",
		Bin:    h.fake,
		CWD:    filepath.Dir(h.fake),
		Turn:   TurnSpec{Prompt: "hang", Deadline: time.Now().Add(300 * time.Millisecond)},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := h.manager.WaitTurn(ctx, session.ID, session.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StatusIncomplete || result.ErrorKind != ErrorKindTimeout || result.Error == "" {
		t.Fatalf("turn = %+v", result)
	}
	finished := h.waitFor(session.ID, StatusIncomplete)
	if finished.IncompleteReason != store.ReasonTimeout {
		t.Fatalf("incomplete reason = %q", finished.IncompleteReason)
	}
	sent, err := h.send(session.ID, "after")
	if err != nil || sent.Mode != "started" {
		t.Fatalf("send after the deadline: %+v %v", sent, err)
	}
	h.waitForText(session.ID, "echo after")
	h.waitFor(session.ID, StatusCompleted)
	if got, err := h.manager.Turn(ctx, session.ID, sent.TurnID); err != nil || got.Status != StatusCompleted {
		t.Fatalf("turn after the deadline = %+v %v", got, err)
	}
}

// A deadline sent with a message bounds that message's turn, and it is saved with the
// job so a queued turn measures from when it was sent, not when it started.
func TestDeadlineBoundsTheSentTurn(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	session := h.run("first")
	h.waitFor(session.ID, StatusCompleted)
	sent, err := h.manager.Send(ctx, SendParams{ID: session.ID, Turn: TurnSpec{Prompt: "hang", Deadline: time.Now().Add(300 * time.Millisecond)}})
	if err != nil || sent.Mode != "started" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	result, err := h.manager.WaitTurn(ctx, session.ID, sent.TurnID)
	if err != nil || result.Status != StatusIncomplete || result.ErrorKind != ErrorKindTimeout {
		t.Fatalf("turn = %+v %v", result, err)
	}
}

// WaitTurn returns the saved result without the host polling, and its context ends
// the wait without ending the turn.
func TestWaitTurnReturnsTheResultOrStopsWithItsContext(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	session := h.run("slow")
	result, err := h.manager.WaitTurn(ctx, session.ID, session.TurnID)
	if err != nil || result.Status != StatusCompleted || result.Output != "ok" {
		t.Fatalf("turn = %+v %v", result, err)
	}
	waiting := h.run("hang")
	h.waitForRunningTurn(waiting.ID)
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err = h.manager.WaitTurn(short, waiting.ID, waiting.TurnID); err == nil {
		t.Fatal("WaitTurn outlived its context")
	}
	if got, err := h.manager.Turn(ctx, waiting.ID, waiting.TurnID); err != nil || got.Status != TurnInProgress {
		t.Fatalf("turn = %+v %v", got, err)
	}
	if _, err = h.manager.WaitTurn(ctx, waiting.ID, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown turn: %v", err)
	}
	if _, err = h.manager.Cancel(ctx, waiting.ID, waiting.TurnID); err != nil {
		t.Fatal(err)
	}
	h.waitFor(waiting.ID, StatusCompleted)
}

// Degrade and ToolTimeout are session settings: Degrade lets a CLI without system
// prompts approximate one, and a changed tool timeout applies from its message on.
func TestDegradeAndToolTimeoutFollowTheSession(t *testing.T) {
	if err := (RunParams{
		Engine: "agy", Settings: SessionSettings{SystemPrompt: "be brief", Degrade: true},
		Turn: TurnSpec{Prompt: "x"},
	}).Validate(); err != nil {
		t.Fatalf("agy refused a degraded system prompt: %v", err)
	}
	if err := (RunParams{Engine: "agy", Settings: SessionSettings{ToolTimeout: -time.Second}, Turn: TurnSpec{Prompt: "x"}}).Validate(); err == nil {
		t.Fatal("a negative tool timeout was accepted")
	}
	negative := -time.Second
	if err := (SendParams{
		ID: strings.Repeat("a", 24), Turn: TurnSpec{Prompt: "x"},
		Change: &SettingsChange{ToolTimeout: &negative},
	}).Validate(); err == nil {
		t.Fatal("a negative tool timeout was accepted by send")
	}
	h := newHarness(t)
	bin := filepath.Join(filepath.Dir(h.fake), "agy")
	if err := os.WriteFile(bin, []byte(fakecli.Agy), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	started, err := h.manager.Run(ctx, RunParams{
		Engine: "agy", Bin: bin, CWD: filepath.Dir(h.fake),
		Settings: SessionSettings{SystemPrompt: "be brief", Degrade: true, ToolTimeout: time.Minute},
		Turn:     TurnSpec{Prompt: "first"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor(started.ID, StatusCompleted)
	got, err := h.manager.Get(ctx, started.ID)
	if err != nil || got.ToolTimeout != time.Minute || !got.Degrade {
		t.Fatalf("session = %+v %v", got, err)
	}
	// The system prompt the CLI cannot take is part of the prompt it does take.
	if calls := h.calls(); !strings.Contains(calls, "be brief") {
		t.Fatalf("argv = %q", calls)
	}
	twoMinutes := 2 * time.Minute
	sent, err := h.manager.Send(ctx, SendParams{
		ID: started.ID, Turn: TurnSpec{Prompt: "second"},
		Change: &SettingsChange{ToolTimeout: &twoMinutes},
	})
	if err != nil || sent.Mode != "started" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	h.waitForText(started.ID, "hello")
	h.waitFor(started.ID, StatusCompleted)
	if got, err = h.manager.Get(ctx, started.ID); err != nil || got.ToolTimeout != twoMinutes {
		t.Fatalf("session after send = %+v %v", got, err)
	}
}

func TestUserTranscriptKeepsImageReferences(t *testing.T) {
	h := newHarness(t)
	saved, err := h.manager.Run(context.Background(), RunParams{Engine: "claude", Bin: h.fake, CWD: filepath.Dir(h.fake), Turn: TurnSpec{Prompt: "look", Images: []string{"/tmp/photo.png"}}})
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor(saved.ID, StatusCompleted)
	for _, e := range h.transcript(saved.ID).Events {
		if e.Type == engine.TypeUser {
			if e.Text != engine.MessageWithImages("look", []string{"/tmp/photo.png"}) {
				t.Fatalf("user message lost its image: %q", e.Text)
			}
			return
		}
	}
	t.Fatal("user message disappeared")
}
