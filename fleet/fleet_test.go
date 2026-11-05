package fleet

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

func TestListGetRead(t *testing.T) {
	ctx := context.Background()
	db := memstore.New()
	ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
	row := store.Session{Ref: ref, CWD: "/work", Updated: time.Now()}
	if err := db.WriteBatch(ctx, row, []store.Event{{Event: engine.Event{Type: "user", Text: "hello"}}}); err != nil {
		t.Fatal(err)
	}
	if got, err := List(ctx, db, ListParams{Machine: "b", Limit: 10}); err != nil || len(got) != 0 {
		t.Fatalf("other machine: %+v %v", got, err)
	}
	if got, err := List(ctx, db, ListParams{Limit: 10}); err != nil || len(got) != 1 || got[0].Address != "a:claude:s1" {
		t.Fatalf("list: %+v %v", got, err)
	}
	if got, err := Get(ctx, db, ref); err != nil || got.CWD != "/work" {
		t.Fatalf("get: %+v %v", got, err)
	}
	got, err := Read(ctx, db, ReadParams{Ref: ref})
	if err != nil || got.Session != "a:claude:s1" || len(got.Events) != 1 || got.Events[0].Text != "hello" {
		t.Fatalf("read: %+v %v", got, err)
	}
	if again, _ := Read(ctx, db, ReadParams{Ref: ref, After: got.Next}); len(again.Events) != 0 {
		t.Fatalf("after the cursor: %+v", again)
	}
	if _, err = Read(ctx, db, ReadParams{Ref: store.Ref{Machine: "a", Engine: "claude", NativeID: "none"}}); err == nil {
		t.Fatal("missing session read")
	}
}

func TestDispatchOffline(t *testing.T) {
	_, err := Dispatch(context.Background(), memstore.New(), "gone", store.Command{Kind: "stop", ID: "x"})
	if !errors.Is(err, ErrOffline) {
		t.Fatalf("err = %v", err)
	}
}

// A remote transcript is shown in the same views as a local one.
func TestReadViews(t *testing.T) {
	ctx := context.Background()
	db := memstore.New()
	ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
	events := []store.Event{
		{Index: 0, Event: engine.Event{Type: engine.TypeUser, Text: "go"}},
		{Index: 1, Event: engine.Event{Type: engine.TypeThinking, Text: "hm"}},
		{Index: 2, Event: engine.Event{Type: engine.TypeToolUse, Tool: "Bash", CallID: "t", Input: []byte(`{"command":"ls"}`)}},
		{Index: 3, Event: engine.Event{Type: engine.TypeToolResult, CallID: "t", Output: "files", OutputBytes: 5}},
		{Index: 4, Event: engine.Event{Type: engine.TypeAssistant, Text: "done"}},
	}
	if err := db.WriteBatch(ctx, store.Session{Ref: ref, CWD: "/w", Updated: time.Now()}, events); err != nil {
		t.Fatal(err)
	}
	kinds := func(view session.View) string {
		got, err := Read(ctx, db, ReadParams{Ref: ref, View: view})
		if err != nil {
			t.Fatal(err)
		}
		var parts []string
		for _, e := range got.Events {
			parts = append(parts, e.Type)
		}
		return strings.Join(parts, " ")
	}
	if got := kinds(session.ViewDefault); got != "user tool assistant" {
		t.Fatalf("default = %s", got)
	}
	if got := kinds(session.ViewChat); got != "user assistant" {
		t.Fatalf("chat = %s", got)
	}
	if got := kinds(session.ViewFull); got != "user thinking tool_use tool_result assistant" {
		t.Fatalf("full = %s", got)
	}
}

// Rows written before the rename still read as the current event names.
func TestReadNormalizesOldEventNames(t *testing.T) {
	ctx := context.Background()
	db := memstore.New()
	ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "old"}
	events := []store.Event{
		{Index: 0, Event: engine.Event{Type: "text", Text: "hi"}},
		{Index: 1, Event: engine.Event{Type: "status", Text: "模型: m"}},
	}
	if err := db.WriteBatch(ctx, store.Session{Ref: ref, Updated: time.Now()}, events); err != nil {
		t.Fatal(err)
	}
	got, err := Read(ctx, db, ReadParams{Ref: ref})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Events) != 2 || got.Events[0].Type != engine.TypeAssistant || got.Events[1].Type != engine.TypeNotice {
		t.Fatalf("events = %+v", got.Events)
	}
}
