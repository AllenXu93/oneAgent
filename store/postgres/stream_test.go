package postgres_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
)

func TestLongSessionRefNotifiesResultAndRevision(t *testing.T) {
	db, _ := storetest.Postgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ref := store.Ref{Machine: "gpu:zone", Engine: "claude", NativeID: strings.Repeat("界", 400)}
	at := time.Now().UTC()
	const turn = "turn_linked"
	row := store.Session{Ref: ref, Updated: at}
	if err := db.WriteBatch(ctx, row, []store.Event{{Offset: 1, Event: engine.Event{Type: engine.TypeUser, Time: at}}}); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteCompletion(ctx, store.TurnCompletion{Session: ref.String(), Machine: ref.Machine, TurnID: turn, Status: store.StatusCompleted, FinishedAt: at}); err != nil {
		t.Fatal(err)
	}

	notices := make(chan store.StreamNotice, 3)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = db.WatchStreams(ctx, func(n store.StreamNotice) { notices <- n })
	}()
	defer func() { cancel(); <-done }()
	expectRefresh := func(operation string) {
		t.Helper()
		select {
		case got := <-notices:
			if got != (store.StreamNotice{}) {
				t.Fatalf("%s: expected refresh notice, got %+v", operation, got)
			}
		case <-ctx.Done():
			t.Fatalf("%s: missing refresh notice", operation)
		}
	}
	expectRefresh("initial listener")
	if err := db.PutTurnSummary(ctx, ref, turn, turnresult.Reply{}); err != nil {
		t.Fatal(err)
	}
	expectRefresh("result summary")
	links := store.CompletionLinks{Ref: ref, Items: []store.CompletionLink{{Offset: 1, TurnID: turn, Turn: 1}}}
	if err := db.LinkCompletionEvents(ctx, links); err != nil {
		t.Fatal(err)
	}
	expectRefresh("completion link")
}
