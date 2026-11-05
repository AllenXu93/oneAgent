package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/postgres"
)

// The row carries everything a session has, including what the managed status and the
// owner say, and a second write replaces it. The memory store follows the same rules.
func TestSyncRowFieldsAndMachineInfo(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, url string) {
		ctx := context.Background()
		ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
		row := store.Session{Ref: ref, CWD: "/work", Title: "t", Updated: time.Now().UTC(), Model: "m1", Effort: "high", State: engine.StateDone, Owner: "senate"}
		events := []store.Event{{Event: engine.Event{Type: "tool_result", Output: "boom", IsError: true, OutputBytes: 9000}}}
		if err := db.WriteBatch(ctx, row, events); err != nil {
			t.Fatal(err)
		}
		got, err := db.GetSession(ctx, ref)
		if err != nil || got.Model != "m1" || got.Effort != "high" || got.Owner != "senate" || got.Status != store.StatusCompleted || got.ManagedID != "" {
			t.Fatalf("row = %+v, %v", got, err)
		}
		row.ManagedID, row.Status, row.Owner, row.Model = "m1d", store.StatusInProgress, "", "m2"
		if err = db.WriteBatch(ctx, row, nil); err != nil {
			t.Fatal(err)
		}
		if got, err = db.GetSession(ctx, ref); err != nil || got.ManagedID != "m1d" || got.Status != store.StatusInProgress || got.Owner != "" || got.Model != "m2" {
			t.Fatalf("row = %+v, %v", got, err)
		}
		read, _, err := db.ReadEvents(ctx, ref, 0, 0)
		if err != nil || len(read) != 1 || !read[0].IsError || read[0].OutputBytes != 9000 {
			t.Fatalf("events = %+v, %v", read, err)
		}

		if _, err = db.ReadMachine(ctx, "a"); err == nil {
			t.Fatal("a machine that never reported has info")
		}
		info := store.MachineInfo{CLIs: []store.CLI{{CLI: "claude", Installed: true, Version: "1"}}, Models: map[string]engine.Catalog{"claude": {Source: "builtin", Models: []engine.Model{{ID: "haiku"}}}}}
		if err = db.WriteMachine(ctx, "a", info); err != nil {
			t.Fatal(err)
		}
		info.CLIs[0].Version = "2"
		if err = db.WriteMachine(ctx, "a", info); err != nil {
			t.Fatal(err)
		}
		back, err := db.ReadMachine(ctx, "a")
		if err != nil || back.CLIs[0].Version != "2" || back.Models["claude"].Models[0].ID != "haiku" || back.Updated.IsZero() {
			t.Fatalf("info = %+v, %v", back, err)
		}
	})
}

// The migration can run again and again, as machines start one after another.
func TestSyncOpenIsIdempotent(t *testing.T) {
	_, url := storetest.Postgres(t)
	for i := 0; i < 2; i++ {
		db, err := postgres.Open(context.Background(), url)
		if err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
}
