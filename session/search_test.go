//go:build darwin || linux

package session

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/store"
)

// writeTestEvents appends events to a managed session, as its worker would.
func writeTestEvents(t *testing.T, root, id string, events ...engine.Event) {
	t.Helper()
	dir, err := sessionDir(root, id)
	if err != nil {
		t.Fatal(err)
	}
	var body []byte
	for _, e := range events {
		data, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		body = append(append(body, data...), '\n')
	}
	if err = os.WriteFile(filepath.Join(dir, "events.jsonl"), body, 0600); err != nil {
		t.Fatal(err)
	}
}

// Search looks in both what oneagent runs and what it collected, without case, and the
// same directory and engine filters narrow it.
func TestSearchFindsManagedAndCollectedSessions(t *testing.T) {
	dir, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m, err := NewManager(Options{StateDir: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	hit := Session{Machine: "m", Origin: originManaged, Name: "fix login", Engine: "claude", CWD: "/work/one", Status: StatusCompleted}
	miss := Session{Machine: "m", Origin: originManaged, Name: "other", Engine: "claude", CWD: "/work/two", Status: StatusCompleted}
	for _, s := range []*Session{&hit, &miss} {
		if err = createSession(m.root, s); err != nil {
			t.Fatal(err)
		}
	}
	writeTestEvents(t, m.root, hit.ID, engine.Event{Type: engine.TypeUser, Text: "the Postgres connection times out"})
	writeTestEvents(t, m.root, miss.ID, engine.Event{Type: engine.TypeUser, Text: "something unrelated"})

	db := memstore.New()
	collected := store.Session{
		Ref: store.Ref{Machine: "m", Engine: "codex", NativeID: "n1"}, CWD: "/work/deep", Title: "d",
		State: engine.StateDone,
	}
	events := []store.Event{{Event: engine.Event{Type: engine.TypeUser, Text: "hello", Output: "POSTGRES refused"}}}
	if err = db.WriteBatch(context.Background(), collected, events); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	rows, total, err := m.Search(ctx, db, SearchOptions{Query: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(rows) != 2 {
		t.Fatalf("rows = %+v, total = %d", rows, total)
	}
	ids := map[string]bool{}
	for _, row := range rows {
		ids[row.ManagedID+row.NativeID] = true
	}
	if !ids[hit.ID] || !ids["n1"] {
		t.Fatalf("rows = %+v", rows)
	}
	if rows, total, err = m.Search(ctx, db, SearchOptions{Query: "postgres", Engine: "claude"}); err != nil || total != 1 || rows[0].ManagedID != hit.ID {
		t.Fatalf("engine filter: %+v, %d, %v", rows, total, err)
	}
	if rows, total, err = m.Search(ctx, db, SearchOptions{Query: "postgres", CWD: "/work/one"}); err != nil || total != 1 || rows[0].ManagedID != hit.ID {
		t.Fatalf("directory filter: %+v, %d, %v", rows, total, err)
	}
	if rows, total, err = m.Search(ctx, db, SearchOptions{Query: "postgres", Limit: 1}); err != nil || total != 2 || len(rows) != 1 {
		t.Fatalf("limit: %+v, %d, %v", rows, total, err)
	}
	if _, _, err = m.Search(ctx, db, SearchOptions{Query: " "}); err == nil {
		t.Fatal("an empty search was accepted")
	}
}
