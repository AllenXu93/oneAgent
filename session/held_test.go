//go:build darwin || linux

package session

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// runFinalizer starts a session whose first turn keeps its CLI alive for its finalizer.
func (h *harness) runFinalizer(prompt string, ttl time.Duration) Session {
	h.t.Helper()
	session, err := h.manager.Run(context.Background(), RunParams{
		Engine: "claude", Bin: h.fake, CWD: filepath.Dir(h.fake),
		Turn: TurnSpec{
			Prompt: prompt, Finalizer: "test/compact", FinalizerTTL: ttl,
			Labels: map[string]string{"dispatch": "d-1"},
		},
	})
	if err != nil {
		h.t.Fatalf("run: %v", err)
	}
	return session
}

// receive waits for one value on a channel, failing the test if it does not come.
func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(20 * time.Second):
		t.Fatalf("%s never came", what)
	}
	var zero T
	return zero
}

// waitForFile waits for a marker the fake CLI writes when it starts compacting.
func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", path)
}

// waitForPending polls Pending until it has at least one turn.
func (h *harness) waitForPending(m *Manager, opts PendingOptions) *HeldTurn {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		pending, err := m.Pending(context.Background(), opts)
		if err != nil {
			h.t.Fatalf("pending: %v", err)
		}
		if len(pending) > 0 {
			return pending[0]
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatal("no pending turn appeared")
	return nil
}

// A turn with a finalizer stays pending until the host compacts it, and the compaction
// is saved with the turn.
func TestFinalizerPendingThenCompact(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	started := h.runFinalizer("first", 30*time.Second)
	held := h.waitForPending(h.manager, PendingOptions{Finalizer: "test/compact", Labels: map[string]string{"dispatch": "d-1"}})
	if held.TurnID() != started.TurnID {
		t.Fatalf("turn ID = %q, started was %q", held.TurnID(), started.TurnID)
	}
	if other, err := h.manager.Pending(ctx, PendingOptions{Labels: map[string]string{"dispatch": "d-2"}}); err != nil || len(other) != 0 {
		t.Fatalf("other dispatch = %+v %v", other, err)
	}
	if boundary, err := held.Boundary(ctx); err != nil || boundary.Session != "native-1" {
		t.Fatalf("boundary = %+v %v", boundary, err)
	}
	record, err := held.Compact(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if record.Failure != "" || record.ItemID != "cb-1" || record.Status != "completed" {
		t.Fatalf("record = %+v", record)
	}
	h.waitFor(started.ID, StatusCompleted)
	result, err := h.manager.Turn(ctx, started.ID, started.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StatusCompleted || result.Finalizer == nil || result.Finalizer.State != FinalizerStateDone {
		t.Fatalf("result = %+v", result)
	}
	if result.Compact == nil || result.Compact.Failure != "" || result.Compact.ItemID != "cb-1" {
		t.Fatalf("compact = %+v", result.Compact)
	}
	if pending, err := h.manager.Pending(ctx, PendingOptions{}); err != nil || len(pending) != 0 {
		t.Fatalf("still pending = %+v %v", pending, err)
	}
}

// A finalizer can be finished by releasing the CLI instead of compacting it.
func TestFinalizerRelease(t *testing.T) {
	h := newHarness(t)
	started := h.runFinalizer("first", 30*time.Second)
	held := h.waitForPending(h.manager, PendingOptions{})
	if err := held.Release(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitFor(started.ID, StatusCompleted)
	sent, err := h.send(started.ID, "second")
	if err != nil || sent.Mode != "started" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	h.waitForText(started.ID, "echo second")
	h.waitFor(started.ID, StatusCompleted)
	result, err := h.manager.Turn(context.Background(), started.ID, started.TurnID)
	if err != nil || result.Finalizer == nil || result.Finalizer.State != FinalizerStateDone {
		t.Fatalf("result = %+v %v", result, err)
	}
}

// A finalizer the host does not finish expires: the CLI goes, the turn records that it
// was not handled, and the session takes the next message.
func TestFinalizerExpires(t *testing.T) {
	h := newHarness(t)
	started := h.runFinalizer("first", 500*time.Millisecond)
	h.waitFor(started.ID, StatusHeld)
	finished := h.waitFor(started.ID, StatusCompleted)
	if finished.Active != nil {
		t.Fatalf("active = %+v", finished.Active)
	}
	result, err := h.manager.Turn(context.Background(), started.ID, started.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StatusCompleted || result.Finalizer == nil || result.Finalizer.State != FinalizerStateExpired {
		t.Fatalf("result = %+v", result)
	}
	if pending, err := h.manager.Pending(context.Background(), PendingOptions{}); err != nil || len(pending) != 0 {
		t.Fatalf("still pending = %+v %v", pending, err)
	}
	sent, err := h.send(started.ID, "second")
	if err != nil || sent.Mode != "started" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	h.waitForText(started.ID, "echo second")
}

// The host process can restart and find the turn from the state alone: Pending lists
// it and Compact works from the new Manager.
func TestFinalizerSurvivesAHostRestart(t *testing.T) {
	h := newHarness(t)
	started := h.runFinalizer("first", 30*time.Second)
	h.waitForPending(h.manager, PendingOptions{})
	_, err := NewManager(Options{StateDir: h.state})
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := NewManager(Options{StateDir: h.state})
	if err != nil {
		t.Fatal(err)
	}
	held := h.waitForPending(restarted, PendingOptions{Finalizer: "test/compact"})
	if held.TurnID() != started.TurnID {
		t.Fatalf("turn ID = %q, started was %q", held.TurnID(), started.TurnID)
	}
	record, err := held.Compact(context.Background())
	if err != nil || record.Failure != "" || record.ItemID != "cb-1" {
		t.Fatalf("compact = %+v %v", record, err)
	}
	h.waitFor(started.ID, StatusCompleted)
}

// Two hosts may reconcile the same turn: the first compacts, the second gets the saved
// record, and the CLI is compacted once.
func TestFinalizerIsFinishedOnce(t *testing.T) {
	h := newHarness(t)
	marker := filepath.Join(t.TempDir(), "compacted")
	t.Setenv("FAKE_COMPACT_STARTED", marker)
	t.Setenv("FAKE_COMPACT_SLEEP", "1")
	started := h.runFinalizer("first", 30*time.Second)
	held := h.waitForPending(h.manager, PendingOptions{})
	records := make(chan CompactRecord, 2)
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			record, err := held.Compact(context.Background())
			records <- record
			errs <- err
		}()
	}
	waitForFile(t, marker)
	wg.Wait()
	close(records)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	for record := range records {
		if record.Failure != "" || record.ItemID != "cb-1" {
			t.Fatalf("record = %+v", record)
		}
	}
	h.waitFor(started.ID, StatusCompleted)
	result, err := h.manager.Turn(context.Background(), started.ID, started.TurnID)
	if err != nil || result.Compact == nil || result.Compact.ItemID != "cb-1" {
		t.Fatalf("saved = %+v %v", result, err)
	}
}

// A message for a held turn takes the session on: the finalizer is recorded as expired
// and the message runs.
func TestFinalizerYieldsToAMessage(t *testing.T) {
	h := newHarness(t)
	started := h.runFinalizer("first", 30*time.Second)
	h.waitForPending(h.manager, PendingOptions{})
	sent, err := h.send(started.ID, "second")
	if err != nil || sent.Mode != "queued" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	h.waitForText(started.ID, "echo second")
	h.waitFor(started.ID, StatusCompleted)
	result, err := h.manager.Turn(context.Background(), started.ID, started.TurnID)
	if err != nil || result.Finalizer == nil || result.Finalizer.State != FinalizerStateExpired {
		t.Fatalf("result = %+v %v", result, err)
	}
}

// A held turn whose worker is killed is taken over by one that keeps holding the CLI,
// so the host can still compact it.
func TestFinalizerSurvivesAWorkerKill(t *testing.T) {
	h := newHarness(t)
	started := h.runFinalizer("first", 30*time.Second)
	held := h.waitForPending(h.manager, PendingOptions{})
	// The worker's death would close the CLI's stdin and let it exit. Keep the FIFO
	// open so this test exercises a CLI that is still there to be adopted; the other
	// outcome, a CLI that is gone, is recorded as expired by the takeover worker.
	dir, err := sessionDir(h.manager.root, started.ID)
	if err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "turns", fmt.Sprint(held.Result().N), "stdin.fifo")
	keep, err := os.OpenFile(fifo, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer keep.Close()
	h.killWorker(started.ID)
	restarted, err := NewManager(Options{StateDir: h.state})
	if err != nil {
		t.Fatal(err)
	}
	held = h.waitForPending(restarted, PendingOptions{})
	// The new worker may still be starting: retry until it answers.
	var record CompactRecord
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		record, err = held.Compact(context.Background())
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("compact: %v", err)
		}
	}
	if record.Failure != "" || record.ItemID != "cb-1" {
		t.Fatalf("record = %+v", record)
	}
	h.waitFor(started.ID, StatusCompleted)
	result, err := h.manager.Turn(context.Background(), started.ID, started.TurnID)
	if err != nil || result.Finalizer == nil || result.Finalizer.State != FinalizerStateDone {
		t.Fatalf("saved = %+v %v", result, err)
	}
}

// Notify wakes a reconciliation loop when a turn starts waiting, without polling
// Pending itself.
func TestNotifySignalsANewPendingTurn(t *testing.T) {
	h := newHarness(t)
	h.manager.notifyEvery = 20 * time.Millisecond
	notify := h.manager.Notify(context.Background())
	started := h.runFinalizer("first", 30*time.Second)
	receive(t, notify, "a notification")
	held := h.waitForPending(h.manager, PendingOptions{})
	if err := held.Release(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitFor(started.ID, StatusCompleted)
}

// Notify's watcher stops with its context, so a Manager that is no longer used stops
// reading the session files. Notifying again starts a new watcher.
func TestNotifyStopsWithItsContext(t *testing.T) {
	h := newHarness(t)
	h.manager.notifyEvery = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	notify := h.manager.Notify(ctx)
	cancel()
	waitForNotifyStopped(t, h.manager)
	// A signal the watcher sent before it noticed is drained.
	select {
	case <-notify:
	default:
	}
	started := h.runFinalizer("first", 30*time.Second)
	h.waitFor(started.ID, StatusHeld)
	select {
	case <-notify:
		t.Fatal("the watcher ran after its context ended")
	case <-time.After(200 * time.Millisecond):
	}
	// A new context starts the watcher again, and it finds the turn already waiting.
	h.manager.Notify(context.Background())
	receive(t, notify, "a notification after restarting the watcher")
}

// waitForNotifyStopped waits until Notify's watcher has exited, so a test can be sure
// no further signal will come.
func waitForNotifyStopped(t *testing.T, m *Manager) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m.notifyMu.Lock()
		running := m.notifyRunning
		m.notifyMu.Unlock()
		if !running {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the Notify watcher did not stop")
}

// A finalizer that expired before the host ran it is still returned, and compacting it
// runs the compaction as a new turn of the session.
func TestExpiredFinalizerCanBeCompacted(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	started := h.runFinalizer("first", 300*time.Millisecond)
	h.waitFor(started.ID, StatusCompleted)
	// The CLI is gone, so there is nothing on a held connection.
	if pending, err := h.manager.Pending(ctx, PendingOptions{}); err != nil || len(pending) != 0 {
		t.Fatalf("held only = %+v %v", pending, err)
	}
	held := h.waitForPending(h.manager, PendingOptions{IncludeExpired: true, Finalizer: "test/compact", Labels: map[string]string{"dispatch": "d-1"}})
	if held.TurnID() != started.TurnID || held.Result().Finalizer == nil || held.Result().Finalizer.State != FinalizerStateExpired {
		t.Fatalf("held = %+v %+v", held.TurnID(), held.Result().Finalizer)
	}
	record, err := held.Compact(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if record.Failure != "" || record.Status != StatusCompleted || record.Finished.IsZero() {
		t.Fatalf("record = %+v", record)
	}
	saved, err := h.manager.Turn(ctx, started.ID, started.TurnID)
	if err != nil || saved.Finalizer == nil || saved.Finalizer.State != FinalizerStateDone {
		t.Fatalf("saved = %+v %v", saved, err)
	}
	if saved.Compact == nil || saved.Compact.Failure != "" || saved.Compact.Status != StatusCompleted {
		t.Fatalf("compact = %+v", saved.Compact)
	}
	// The record is on disk: neither this Manager nor a new one lists it again.
	if pending, err := h.manager.Pending(ctx, PendingOptions{IncludeExpired: true}); err != nil || len(pending) != 0 {
		t.Fatalf("still pending = %+v %v", pending, err)
	}
	restarted, err := NewManager(Options{StateDir: h.state})
	if err != nil {
		t.Fatal(err)
	}
	if pending, err := restarted.Pending(ctx, PendingOptions{IncludeExpired: true}); err != nil || len(pending) != 0 {
		t.Fatalf("pending after a restart = %+v %v", pending, err)
	}
	h.waitForText(started.ID, "compacted: 900 → 90 tokens")
}

// Two hosts may reconcile an expired finalizer at once: one schedules the compaction,
// the other waits for the same turn, and the session is compacted once.
func TestExpiredFinalizerIsCompactedOnce(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	started := h.runFinalizer("first", 300*time.Millisecond)
	h.waitFor(started.ID, StatusCompleted)
	held := h.waitForPending(h.manager, PendingOptions{IncludeExpired: true})
	records := make(chan CompactRecord, 2)
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			record, err := held.Compact(ctx)
			records <- record
			errs <- err
		}()
	}
	wg.Wait()
	close(records)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	for record := range records {
		if record.Failure != "" || record.Status != StatusCompleted {
			t.Fatalf("record = %+v", record)
		}
	}
	compactions := 0
	for _, event := range h.transcript(started.ID).Events {
		if strings.Contains(event.Text, "compacted:") {
			compactions++
		}
	}
	if compactions != 1 {
		t.Fatalf("the session was compacted %d times", compactions)
	}
	saved, err := h.manager.Turn(ctx, started.ID, started.TurnID)
	if err != nil || saved.Finalizer == nil || saved.Finalizer.State != FinalizerStateDone {
		t.Fatalf("saved = %+v %v", saved, err)
	}
	if saved.Finalizer.CompactTurn == "" || saved.Compact == nil {
		t.Fatalf("saved = %+v", saved)
	}
}

// A host that stops waiting while the compaction runs leaves the claim behind, so the
// next attempt waits for the same compaction instead of scheduling another.
func TestExpiredCompactionSurvivesACancelledWait(t *testing.T) {
	h := newHarness(t)
	marker := filepath.Join(t.TempDir(), "compacting")
	t.Setenv("FAKE_COMPACT_STARTED", marker)
	t.Setenv("FAKE_COMPACT_SLEEP", "1")
	started := h.runFinalizer("first", 300*time.Millisecond)
	h.waitFor(started.ID, StatusCompleted)
	held := h.waitForPending(h.manager, PendingOptions{IncludeExpired: true})
	ctx, cancel := context.WithCancel(context.Background())
	compacted := make(chan error, 1)
	go func() {
		_, err := held.Compact(ctx)
		compacted <- err
	}()
	waitForFile(t, marker)
	cancel()
	if err := <-compacted; err == nil {
		t.Fatal("a cancelled wait reported success")
	}
	pending, err := h.manager.Pending(context.Background(), PendingOptions{IncludeExpired: true})
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending after the cancelled wait = %+v %v", pending, err)
	}
	if finalizer := pending[0].Result().Finalizer; finalizer == nil || finalizer.State != FinalizerStateCompacting {
		t.Fatalf("finalizer = %+v", finalizer)
	}
	record, err := held.Compact(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if record.Failure != "" || record.Status != StatusCompleted {
		t.Fatalf("record = %+v", record)
	}
	compactions := 0
	for _, event := range h.transcript(started.ID).Events {
		if strings.Contains(event.Text, "compacted:") {
			compactions++
		}
	}
	if compactions != 1 {
		t.Fatalf("the session was compacted %d times", compactions)
	}
}

// Releasing an expired finalizer records that the host did not need a compaction.
func TestExpiredFinalizerCanBeReleased(t *testing.T) {
	h := newHarness(t)
	started := h.runFinalizer("first", 300*time.Millisecond)
	h.waitFor(started.ID, StatusCompleted)
	held := h.waitForPending(h.manager, PendingOptions{IncludeExpired: true})
	if err := held.Release(context.Background()); err != nil {
		t.Fatal(err)
	}
	saved, err := h.manager.Turn(context.Background(), started.ID, started.TurnID)
	if err != nil || saved.Finalizer == nil || saved.Finalizer.State != FinalizerStateDone {
		t.Fatalf("saved = %+v %v", saved, err)
	}
	if saved.Compact != nil {
		t.Fatalf("compact = %+v", saved.Compact)
	}
	if pending, err := h.manager.Pending(context.Background(), PendingOptions{IncludeExpired: true}); err != nil || len(pending) != 0 {
		t.Fatalf("still pending = %+v %v", pending, err)
	}
	if err := held.Release(context.Background()); err != nil {
		t.Fatalf("a second release: %v", err)
	}
}

// A message sent while the held turn is compacting is answered at once, and it runs
// once even though the sender's own request deadline passes before the compaction ends.
func TestMessageSentDuringACompactionRunsOnce(t *testing.T) {
	h := newHarness(t)
	marker := filepath.Join(t.TempDir(), "compacting")
	t.Setenv("FAKE_COMPACT_STARTED", marker)
	t.Setenv("FAKE_COMPACT_SLEEP", "2")
	previous := requestWait
	requestWait = 500 * time.Millisecond
	defer func() { requestWait = previous }()
	started := h.runFinalizer("first", 30*time.Second)
	held := h.waitForPending(h.manager, PendingOptions{})
	compacted := make(chan error, 1)
	go func() {
		_, err := held.Compact(context.Background())
		compacted <- err
	}()
	waitForFile(t, marker)
	sent, err := h.send(started.ID, "second")
	if err != nil || sent.Mode != "queued" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	if err = <-compacted; err != nil {
		t.Fatal(err)
	}
	h.waitForText(started.ID, "echo second")
	h.waitFor(started.ID, StatusCompleted)
	counts := map[string]int{}
	for _, event := range h.transcript(started.ID).Events {
		counts[event.Text]++
	}
	if counts["second"] != 1 || counts["echo second"] != 1 {
		t.Fatalf("transcript = %v", counts)
	}
}

// A message whose turn is already queued or already ran is not added again: a worker
// can die between writing the queue and answering, and a retried message must still run
// once.
func TestEnqueueDoesNotRepeatATurn(t *testing.T) {
	h := newHarness(t)
	turnID := "turn_" + strings.Repeat("a", 24)
	session := Session{
		Engine: "claude", Binary: h.fake, CWD: filepath.Dir(h.fake), NativeID: "native-1",
		Status: StatusInProgress, Phase: PhaseStarting,
		Queue: []Job{{TurnID: turnID, TurnSpec: TurnSpec{Prompt: "waiting"}}},
	}
	if err := createSession(h.manager.root, &session); err != nil {
		t.Fatal(err)
	}
	sent, err := h.manager.enqueue(session.ID, Job{TurnID: turnID, TurnSpec: TurnSpec{Prompt: "waiting"}}, true)
	if err != nil || sent.Mode != "queued" {
		t.Fatalf("enqueue = %+v %v", sent, err)
	}
	h.waitForText(session.ID, "echo waiting")
	h.waitFor(session.ID, StatusCompleted)
	counts := map[string]int{}
	for _, event := range h.transcript(session.ID).Events {
		counts[event.Text]++
	}
	if counts["waiting"] != 1 || counts["echo waiting"] != 1 {
		t.Fatalf("transcript = %v", counts)
	}
	// A turn that already finished is answered as done, with nothing queued.
	done, err := h.manager.enqueue(session.ID, Job{TurnID: turnID, TurnSpec: TurnSpec{Prompt: "waiting"}}, true)
	if err != nil || done.Mode != "done" || done.TurnID != turnID {
		t.Fatalf("enqueue of a finished turn = %+v %v", done, err)
	}
}

// A compaction gets the rest of the TTL, but always at least the fixed bound, so one
// that starts just before the TTL runs out is not cut off at once and one that hangs is
// still bounded.
func TestCompactDeadline(t *testing.T) {
	limit := 5 * time.Minute
	if got := compactDeadline(time.Now().Add(500*time.Millisecond), limit); got != limit {
		t.Fatalf("a nearly expired hold: %v", got)
	}
	if got := compactDeadline(time.Now().Add(time.Hour), limit); got < 59*time.Minute {
		t.Fatalf("a long TTL: %v", got)
	}
	if got := compactDeadline(time.Time{}, limit); got != limit {
		t.Fatalf("no hold time: %v", got)
	}
}

// A CLI that cannot compact cannot keep a turn open for a finalizer, and is refused
// before the turn starts.
func TestFinalizerIsRefusedWithoutCompaction(t *testing.T) {
	err := (RunParams{Engine: "agy", Turn: TurnSpec{Prompt: "x", Finalizer: "test/compact"}}).Validate()
	if err == nil || !strings.Contains(err.Error(), "holding this turn open") {
		t.Fatalf("agy accepted a finalizer: %v", err)
	}
	if err := (RunParams{Engine: "claude", Turn: TurnSpec{Prompt: "x", FinalizerTTL: -time.Second}}).Validate(); err == nil {
		t.Fatal("a negative TTL was accepted")
	}
	if err := (RunParams{Engine: "claude", Turn: TurnSpec{Prompt: "x", FinalizerTTL: time.Minute}}).Validate(); err == nil {
		t.Fatal("a TTL without a finalizer was accepted")
	}
	if got := finalizerTTL("test/compact", 0); got != DefaultFinalizerTTL {
		t.Fatalf("default TTL = %v", got)
	}
}
