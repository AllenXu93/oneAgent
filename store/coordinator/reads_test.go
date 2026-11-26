package coordinator

import (
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

func TestReadMarksSurviveReopenAndOnlyMoveForward(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	ref := store.Ref{Machine: "mac", Engine: "claude", NativeID: "n1"}
	newer := time.Now().UTC().Truncate(time.Millisecond)
	older := newer.Add(-time.Hour)
	if err = db.MarkRead(ctx, ref, newer); err != nil {
		t.Fatal(err)
	}
	if err = db.MarkRead(ctx, ref, older); err != nil {
		t.Fatal(err)
	}
	db.Close()

	db, err = Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	marks, err := db.ReadMarks(ctx, []store.Ref{ref, {Machine: "mac", Engine: "codex", NativeID: "n2"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(marks) != 1 || !marks[ref.String()].Equal(newer) {
		t.Fatalf("marks = %v, want only %s at %v", marks, ref, newer)
	}
}
