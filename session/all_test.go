//go:build darwin || linux

package session

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/store"
)

// A native session that oneagent runs is one row, with the managed ID and live status.
func TestListAllMergesManagedAndCollected(t *testing.T) {
	dir, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m, err := NewManager(Options{StateDir: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	managed := Session{Machine: "m", Origin: originManaged, Name: "job", Engine: "claude", CWD: "/work", Model: "haiku", NativeID: "n1", Status: StatusCompleted}
	if err = createSession(m.root, &managed); err != nil {
		t.Fatal(err)
	}
	starting := Session{Machine: "m", Origin: originManaged, Name: "new", Engine: "claude", CWD: "/work", Status: StatusInProgress, Phase: PhaseStarting}
	if err = createSession(m.root, &starting); err != nil {
		t.Fatal(err)
	}
	db := memstore.New()
	now := time.Now().UTC()
	rows := []store.Session{
		{Ref: store.Ref{Machine: "m", Engine: "claude", NativeID: "n1"}, CWD: "/work", Updated: now.Add(-time.Hour), State: engine.StateFailed, Model: "claude-haiku"},
		{Ref: store.Ref{Machine: "m", Engine: "claude", NativeID: "n2"}, CWD: "/other", Updated: now.Add(-2 * time.Hour), State: engine.StateFailed},
	}
	for _, row := range rows {
		if err = db.WriteBatch(context.Background(), row, nil); err != nil {
			t.Fatal(err)
		}
	}
	got, err := m.ListAll(context.Background(), db, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("rows = %+v", got)
	}
	by := map[string]store.Session{}
	for _, row := range got {
		by[row.NativeID+"/"+row.ManagedID] = row
	}
	if row := by["n1/"+managed.ID]; row.Status != StatusCompleted || row.Model != "claude-haiku" || row.Title != "job" {
		t.Fatalf("merged row = %+v", row)
	}
	if row := by["n2/"]; row.Status != store.StatusFailed {
		t.Fatalf("collected row = %+v", row)
	}
	if row := by["/"+starting.ID]; row.Status != StatusInProgress || row.Title != "new" {
		t.Fatalf("managed-only row = %+v", row)
	}
	if got, err = m.ListAll(context.Background(), db, 1); err != nil || len(got) != 1 {
		t.Fatalf("limited = %+v, %v", got, err)
	}
}

// A session saved by an earlier version says "idle" where it now says "completed".
func TestIdleStatusReadsAsCompleted(t *testing.T) {
	dir, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m, err := NewManager(Options{StateDir: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	old := Session{Machine: "m", Origin: originManaged, Engine: "claude", CWD: "/work", NativeID: "n1", Status: StatusCompleted}
	if err = createSession(m.root, &old); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(m.root, old.ID, "metadata.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte(`"status": "completed"`), []byte(`"status": "idle"`), 1)
	if !bytes.Contains(data, []byte(`"idle"`)) {
		t.Fatalf("metadata = %s", data)
	}
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if got, err := m.Get(ctx, old.ID); err != nil || got.Status != StatusCompleted {
		t.Fatalf("get: %+v, %v", got, err)
	}
	if list, err := m.List(ctx); err != nil || len(list) != 1 || list[0].Status != StatusCompleted {
		t.Fatalf("list: %+v, %v", list, err)
	}
	if read, err := m.Read(ctx, ReadParams{ID: old.ID}); err != nil || read.Status != StatusCompleted {
		t.Fatalf("read: %+v, %v", read, err)
	}
	all, err := m.ListAll(ctx, memstore.New(), 10)
	if err != nil || len(all) != 1 || all[0].Status != StatusCompleted {
		t.Fatalf("list --all: %+v, %v", all, err)
	}
}

// ListMerged keeps one engine and one directory tree, judged by the CWD each row records.
func TestListMergedFiltersOnEngineAndDirectory(t *testing.T) {
	dir, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m, err := NewManager(Options{StateDir: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	managed := []Session{
		{Machine: "m", Origin: originManaged, Name: "a", Engine: "claude", CWD: "/work/a", Status: StatusCompleted},
		{Machine: "m", Origin: originManaged, Name: "b", Engine: "codex", CWD: "/work/b", Status: StatusCompleted},
		{Machine: "m", Origin: originManaged, Name: "c", Engine: "claude", CWD: "/other", Status: StatusCompleted},
	}
	for i := range managed {
		if err = createSession(m.root, &managed[i]); err != nil {
			t.Fatal(err)
		}
	}
	db := memstore.New()
	collected := store.Session{
		Ref: store.Ref{Machine: "m", Engine: "claude", NativeID: "n1"}, CWD: "/work/deep", Title: "d",
		Updated: time.Now().UTC(), State: engine.StateDone,
	}
	if err = db.WriteBatch(context.Background(), collected, nil); err != nil {
		t.Fatal(err)
	}
	rows, total, err := m.ListMerged(context.Background(), db, ListOptions{Engine: "claude", CWD: "/work"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(rows) != 2 {
		t.Fatalf("rows = %+v, total = %d", rows, total)
	}
	titles := []string{rows[0].Title, rows[1].Title}
	slices.Sort(titles)
	if titles[0] != "a" || titles[1] != "d" {
		t.Fatalf("titles = %v", titles)
	}
	if rows, _, err = m.ListMerged(context.Background(), db, ListOptions{Managed: true, CWD: "/work"}); err != nil || len(rows) != 2 {
		t.Fatalf("managed rows = %+v, %v", rows, err)
	}
}
