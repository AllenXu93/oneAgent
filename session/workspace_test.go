//go:build darwin || linux

package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/store"
)

// A session in a workspace's directory belongs to it, whether it was started by
// name or started plainly, and a collected session under the same directory does too.
func TestListMergedByWorkspace(t *testing.T) {
	dir := t.TempDir()
	m, err := NewManager(Options{StateDir: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "repo")
	if err = os.MkdirAll(filepath.Join(root, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	registry, err := workspace.Open(m.Root())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Create("repo", root); err != nil {
		t.Fatal(err)
	}
	managed := []Session{
		{Machine: "m", Origin: originManaged, Engine: "claude", CWD: filepath.Join(root, "sub"), Workspace: "repo", NativeID: "n1", Status: StatusCompleted},
		{Machine: "m", Origin: originManaged, Engine: "claude", CWD: root, NativeID: "n2", Status: StatusCompleted},
		{Machine: "m", Origin: originManaged, Engine: "claude", CWD: filepath.Join(dir, "else"), NativeID: "n3", Status: StatusCompleted},
	}
	for i := range managed {
		if err = createSession(m.Root(), &managed[i]); err != nil {
			t.Fatal(err)
		}
	}
	db := memstore.New()
	now := time.Now().UTC()
	for _, row := range []store.Session{
		{Ref: store.Ref{Machine: "m", Engine: "claude", NativeID: "c1"}, CWD: filepath.Join(root, "sub"), Updated: now},
		{Ref: store.Ref{Machine: "m", Engine: "claude", NativeID: "c2"}, CWD: filepath.Join(dir, "else"), Updated: now},
	} {
		if err = db.WriteBatch(context.Background(), row, nil); err != nil {
			t.Fatal(err)
		}
	}

	rows, total, err := m.ListMerged(context.Background(), db, ListOptions{Limit: 10, Workspace: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(rows) != 3 {
		t.Fatalf("workspace rows = %d of %d: %+v", len(rows), total, rows)
	}
	for _, row := range rows {
		if row.Workspace != "repo" {
			t.Fatalf("row %s has workspace %q", row.NativeID, row.Workspace)
		}
		if row.NativeID == "n3" || row.NativeID == "c2" {
			t.Fatalf("a session outside the workspace was kept: %+v", row)
		}
	}

	if _, _, err = m.ListMerged(context.Background(), db, ListOptions{Limit: 10, Workspace: "missing"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown workspace error = %v, want ErrInvalid", err)
	}
	all, _, err := m.ListMerged(context.Background(), db, ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 5 {
		t.Fatalf("unfiltered rows = %d: %+v", len(all), all)
	}
	for _, row := range all {
		inside := row.NativeID == "n1" || row.NativeID == "n2" || row.NativeID == "c1"
		if inside != (row.Workspace == "repo") {
			t.Fatalf("row %s has workspace %q, inside %v", row.NativeID, row.Workspace, inside)
		}
	}
}

// Registering a workspace or making a worktree happens only once every check that can
// still refuse the run has passed, so a refused run leaves nothing behind.
func TestRunRefusedBeforeWorkspaceSideEffects(t *testing.T) {
	dir := t.TempDir()
	m, err := NewManager(Options{StateDir: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Run(context.Background(), RunParams{
		Engine:          "claude",
		CWD:             dir,
		CreateWorkspace: "proj",
		Worktree:        "feature",
		Turn:            TurnSpec{Prompt: "hi"},
	})
	if err == nil {
		t.Fatal("a worktree of a plain directory was accepted")
	}
	registry, err := workspace.Open(m.Root())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Get("proj"); err == nil {
		t.Fatal("the refused run registered the workspace")
	}
}

func TestAdditionalWorkspaceDirsAndContext(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "repo-a")
	b := filepath.Join(dir, "repo-b")
	c := filepath.Join(dir, "repo-c")
	for _, p := range []string{a, b, c} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	stateDir := filepath.Join(dir, "state")
	registry, err := workspace.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CreateDirectories("multi", []string{a, b, c}); err != nil {
		t.Fatal(err)
	}
	got := additionalWorkspaceDirs(stateDir, "multi", a)
	if len(got) != 2 {
		t.Fatalf("additionalWorkspaceDirs = %v, want 2 dirs", got)
	}
	ctxText := appendAdditionalDirsContext("", got)
	if ctxText == "" || filepath.Base(got[0]) == "" {
		t.Fatalf("expected non-empty runtime context, got %q", ctxText)
	}
	if again := appendAdditionalDirsContext(ctxText, got); again != ctxText {
		t.Fatalf("appendAdditionalDirsContext should be idempotent, got %q", again)
	}
}
