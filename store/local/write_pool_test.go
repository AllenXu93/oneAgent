package local

import (
	"context"
	"errors"
	"testing"
	"time"
)

// While a write transaction holds the SQLite writer lock, session list reads
// must go through the WAL read-only pool, a waiting write must honor context
// cancellation, and releasing the transaction must allow writes again.
func TestWriteTxListReadsAndQueuedWriteCancellation(t *testing.T) {
	s := open(t)
	if err := s.Commit(ctx, key, step("/f", 20, true, "before")); err != nil {
		t.Fatal(err)
	}

	writer, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()

	queuedCtx, cancelQueued := context.WithCancel(ctx)
	queuedDone := make(chan error, 1)
	go func() {
		_, err := s.db.ExecContext(queuedCtx, `UPDATE sessions SET custom_title = 'queued' WHERE native_id = 's'`)
		queuedDone <- err
	}()

	// Bounded by context deadline rather than a sleep: a read wrongly queued
	// behind the single write pool would fail once the deadline expires.
	readCtx, cancelRead := context.WithTimeout(ctx, 2*time.Second)
	rows, listErr := s.ListSessions(readCtx, "", 10)
	cancelRead()
	if listErr != nil || len(rows) != 1 {
		t.Fatalf("ListSessions during open write tx: rows=%d err=%v", len(rows), listErr)
	}

	cancelQueued()
	select {
	case err := <-queuedDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("queued write error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued write ignored context cancellation")
	}

	if err := writer.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(ctx, key, step("/f", 40, true, "after")); err != nil {
		t.Fatalf("write after releasing transaction: %v", err)
	}
}
