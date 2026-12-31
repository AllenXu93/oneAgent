//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/AllenXu93/oneAgent/pkg/workspace"
	sess "github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

func realPath(t *testing.T, path string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func TestWorkspaceCommands(t *testing.T) {
	withHome(t)
	h := newHarness(t)
	dir := t.TempDir()

	out, code := h.cli("workspace", "create", "--cwd", dir, "notes")
	if code != 0 {
		t.Fatalf("create: %s", out)
	}
	var created workspace.Workspace
	if err := json.Unmarshal([]byte(out), &created); err != nil {
		t.Fatalf("create output %q: %v", out, err)
	}
	if created.Name != "notes" || created.Path != realPath(t, dir) || created.Kind != workspace.KindDir {
		t.Fatalf("created = %+v", created)
	}

	out, code = h.cli("workspace", "list")
	var entries []workspace.Workspace
	if code != 0 || json.Unmarshal([]byte(out), &entries) != nil || len(entries) != 1 || entries[0].Name != "notes" {
		t.Fatalf("list: %d %s", code, out)
	}
	if out, code = h.cli("workspace", "show", "notes"); code != 0 {
		t.Fatalf("show: %s", out)
	}
	if out, code = h.cli("workspace", "remove", "notes"); code != 0 {
		t.Fatalf("remove: %s", out)
	}
	if out, code = h.cli("workspace", "show", "notes"); code == 0 {
		t.Fatalf("removed workspace still shows: %s", out)
	}
}

func TestNewInWorkspace(t *testing.T) {
	withHome(t)
	h := newHarness(t)
	dir := t.TempDir()
	if out, code := h.cli("workspace", "create", "--cwd", dir, "w"); code != 0 {
		t.Fatalf("create: %s", out)
	}

	out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--workspace", "w", "--", "hello")
	if code != 0 {
		t.Fatalf("new: %s", out)
	}
	var started sess.Session
	if err := json.Unmarshal([]byte(out), &started); err != nil {
		t.Fatalf("new output %q: %v", out, err)
	}
	if started.Workspace != "w" || started.CWD != realPath(t, dir) {
		t.Fatalf("started in %q (workspace %q), want %q in w", started.CWD, started.Workspace, realPath(t, dir))
	}

	out, code = h.cli("session", "list", "--all", "--workspace", "w")
	var rows []store.Session
	if code != 0 || json.Unmarshal([]byte(out), &rows) != nil {
		t.Fatalf("list: %d %s", code, out)
	}
	found := false
	for _, row := range rows {
		if row.ManagedID == started.ID && row.Workspace == "w" {
			found = true
		}
	}
	if !found {
		t.Fatalf("workspace list did not show %s: %+v", started.ID, rows)
	}
	if out, code = h.cli("session", "list", "--workspace", "missing"); code == 0 {
		t.Fatalf("unknown workspace accepted: %s", out)
	}
}

func TestNewInWorktree(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	withHome(t)
	h := newHarness(t)
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init"},
		{"-c", "user.email=test@example.com", "-c", "user.name=test", "commit", "--allow-empty", "-m", "init"},
	} {
		if out, err := exec.Command(git, append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if out, code := h.cli("workspace", "create", "--cwd", repo, "repo"); code != 0 {
		t.Fatalf("create: %s", out)
	}
	out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--workspace", "repo", "--worktree", "feature", "--", "hello")
	if code != 0 {
		t.Fatalf("new: %s", out)
	}
	var started sess.Session
	if err := json.Unmarshal([]byte(out), &started); err != nil {
		t.Fatalf("new output %q: %v", out, err)
	}
	if started.Workspace != "repo" {
		t.Fatalf("workspace = %q", started.Workspace)
	}
	if filepath.Dir(filepath.Dir(started.CWD)) != filepath.Join(h.state, "worktrees") || filepath.Base(started.CWD) != "feature" {
		t.Fatalf("cwd = %q, want under %s/*/feature", started.CWD, filepath.Join(h.state, "worktrees"))
	}
	if _, err = os.Stat(filepath.Join(started.CWD, ".git")); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceMultiDirCLI(t *testing.T) {
	withHome(t)
	h := newHarness(t)
	d1, d2, d3 := t.TempDir(), t.TempDir(), t.TempDir()
	out, code := h.cli("workspace", "create", "multi", "--cwd", d1, "--add-dir", d2)
	if code != 0 {
		t.Fatalf("create multi: %s", out)
	}
	var created workspace.Workspace
	if err := json.Unmarshal([]byte(out), &created); err != nil {
		t.Fatalf("decode created: %v (%s)", err, out)
	}
	if len(created.Directories()) != 2 {
		t.Fatalf("created dirs = %+v, want 2", created.Directories())
	}
	out, code = h.cli("workspace", "dirs", "multi", "--add", d3, "--rm", d2)
	if code != 0 {
		t.Fatalf("dirs update: %s", out)
	}
	var updated workspace.Workspace
	if err := json.Unmarshal([]byte(out), &updated); err != nil {
		t.Fatalf("decode updated: %v (%s)", err, out)
	}
	if len(updated.Directories()) != 2 {
		t.Fatalf("updated dirs = %+v, want 2", updated.Directories())
	}
}
