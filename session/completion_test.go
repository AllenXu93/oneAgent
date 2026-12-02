//go:build darwin || linux

package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The session ends completed after cancellation and after compaction. Only
// the queued messages' individual saved outcomes belong in the outbox.
func TestWorkerCompletionQueue(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	s := h.run("hang")
	h.waitForRunningTurn(s.ID)
	var ids []string
	for _, prompt := range []string{"first", "second", "fail"} {
		r, err := h.send2(SendParams{ID: s.ID, QueueOnly: true, Turn: TurnSpec{Prompt: prompt}})
		if err != nil || r.Mode != "queued" {
			t.Fatalf("queue %+v %v", r, err)
		}
		ids = append(ids, r.TurnID)
	}
	if _, err := h.manager.Cancel(ctx, s.ID, s.TurnID); err != nil {
		t.Fatal(err)
	}
	h.waitFor(s.ID, StatusFailed)
	compact, err := h.manager.Compact(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.manager.WaitTurn(ctx, s.ID, compact.TurnID); err != nil {
		t.Fatal(err)
	}
	var got []CompletionReceipt
	if err = h.manager.DrainCompletions(ctx, func(r CompletionReceipt) error { got = append(got, r); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %+v", got)
	}
	for i, r := range got {
		saved, err := h.manager.Turn(ctx, s.ID, ids[i])
		if err != nil || saved.ID != r.TurnID || r.ManagedID != s.ID || r.Status != saved.Status || !r.FinishedAt.Equal(saved.Finished) {
			t.Fatalf("receipt %+v, saved %+v, %v", r, saved, err)
		}
	}
	if err = h.manager.DrainCompletions(ctx, func(CompletionReceipt) error { return errors.New("duplicate") }); err != nil {
		t.Fatal(err)
	}
}

// Model both process-crash windows on either side of the turns.jsonl rename.
func TestCompletionRecoversOnlyCommittedTurn(t *testing.T) {
	h := newHarness(t)
	const id = "aaaaaaaaaaaaaaaaaaaaaaaa"
	if err := os.Mkdir(filepath.Join(h.state, id), 0700); err != nil {
		t.Fatal(err)
	}
	r := CompletionReceipt{ManagedID: id, TurnID: "turn-1", Status: StatusFailed, FinishedAt: time.Now().UTC()}
	for _, committed := range []bool{false, true} {
		if err := prepareReceipt(h.state, r); err != nil {
			t.Fatal(err)
		}
		if committed {
			err := writeTurnResults(h.state, id, []TurnResult{{ID: r.TurnID, Status: r.Status, Finished: r.FinishedAt}})
			if err != nil {
				t.Fatal(err)
			}
		}
		calls := 0
		if err := h.manager.DrainCompletions(context.Background(), func(got CompletionReceipt) error { calls++; return nil }); err != nil {
			t.Fatal(err)
		}
		if (calls == 1) != committed {
			t.Fatalf("committed=%t, calls=%d", committed, calls)
		}
	}
	// An adopted worker saving the same result, or an old historical file
	// containing a terminal result, must not create a new receipt.
	err := appendWorkerResult(h.state, id, TurnResult{ID: r.TurnID, Status: r.Status, Finished: r.FinishedAt}, &r)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.manager.DrainCompletions(context.Background(), func(CompletionReceipt) error { return errors.New("replayed history") }); err != nil {
		t.Fatal(err)
	}
}

func TestCompletionSpoolFailurePreservesTurn(t *testing.T) {
	h := newHarness(t)
	spool := filepath.Join(h.state, ReceiptsDir)
	if err := os.WriteFile(spool, []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	s := h.run("first")
	h.waitFor(s.ID, StatusCompleted)
	r, err := h.manager.Turn(context.Background(), s.ID, s.TurnID)
	if err != nil || r.Status != StatusCompleted || r.Output != "ok" {
		t.Fatalf("saved %+v %v", r, err)
	}
	if err = os.Remove(spool); err != nil {
		t.Fatal(err)
	}
	if err = h.manager.RestoreCompletionOutbox(s.ID); err != nil {
		t.Fatal(err)
	}
	var receipts []CompletionReceipt
	err = h.manager.DrainCompletions(context.Background(), func(r CompletionReceipt) error { receipts = append(receipts, r); return nil })
	if err != nil || len(receipts) != 1 || receipts[0].TurnID != s.TurnID {
		t.Fatalf("%+v %v", receipts, err)
	}
}

func TestCompletionIgnoresPrunedTurnReplay(t *testing.T) {
	h := newHarness(t)
	const id = "aaaaaaaaaaaaaaaaaaaaaaaa"
	if err := os.Mkdir(filepath.Join(h.state, id), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	saved := make([]TurnResult, maxTurnResults)
	for i := range saved {
		saved[i] = TurnResult{ID: fmt.Sprintf("turn-%d", i+2), N: i + 2, Status: StatusCompleted, Finished: now}
	}
	if err := writeTurnResults(h.state, id, saved); err != nil {
		t.Fatal(err)
	}
	replay := TurnResult{ID: "turn-1", N: 1, Status: StatusFailed, Finished: now.Add(time.Second)}
	receipt := CompletionReceipt{ManagedID: id, TurnID: replay.ID, Status: replay.Status, FinishedAt: replay.Finished}
	if err := appendWorkerResult(h.state, id, replay, &receipt); err != nil {
		t.Fatal(err)
	}
	if hasTurnResult(h.state, id, replay.ID) || !hasTurnResult(h.state, id, saved[0].ID) {
		t.Fatal("stale result rewrote the retained turns")
	}
	// Many cancelled jobs can also leave only results with no ordinal.
	for i := range saved {
		saved[i].N, saved[i].Status = 0, StatusCancelled
	}
	if err := writeSession(h.state, Session{ID: id, Turns: maxTurnResults + 1}); err != nil {
		t.Fatal(err)
	}
	if err := writeTurnResults(h.state, id, saved); err != nil {
		t.Fatal(err)
	}
	if err := appendWorkerResult(h.state, id, replay, &receipt); err != nil {
		t.Fatal(err)
	}
	if hasTurnResult(h.state, id, replay.ID) {
		t.Fatal("stale worker result was appended after queued cancellations")
	}
	if err := h.manager.DrainCompletions(context.Background(), func(CompletionReceipt) error { return errors.New("pruned turn replayed") }); err != nil {
		t.Fatal(err)
	}
}
