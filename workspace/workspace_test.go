//go:build darwin || linux

package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRenameKeepsThePath(t *testing.T) {
	state, root := t.TempDir(), t.TempDir()
	registry, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	created, err := registry.Create("old", root)
	if err != nil {
		t.Fatal(err)
	}
	if err = registry.Rename("old", "new"); err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Get("old"); err == nil {
		t.Fatal("the old name still resolves")
	}
	got, err := registry.Get("new")
	if err != nil || got.Path != created.Path {
		t.Fatalf("renamed = %+v, %v", got, err)
	}
	// The new name is what a later process reads.
	reopened, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	if got, err = reopened.Get("new"); err != nil || got.Path != created.Path {
		t.Fatalf("reloaded = %+v, %v", got, err)
	}
	if err = registry.Rename("new", "old"); err != nil {
		t.Fatal(err)
	}
	if err = registry.Rename("missing", "x"); err == nil {
		t.Fatal("renaming an unknown workspace succeeded")
	}
}

func TestCreateAndResolveDirectory(t *testing.T) {
	state, root := t.TempDir(), t.TempDir()
	sub := filepath.Join(root, "sub", "deeper")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	registry, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	created, err := registry.Create("notes", root)
	if err != nil {
		t.Fatal(err)
	}
	if real := realPath(t, root); created.Kind != KindDir || created.Path != real {
		t.Fatalf("created = %+v, want path %s", created, real)
	}
	// A second Open sees what the first saved.
	if registry, err = Open(state); err != nil {
		t.Fatal(err)
	}
	found, err := registry.Get("notes")
	if err != nil {
		t.Fatal(err)
	}
	if found.Path != realPath(t, root) {
		t.Fatalf("reloaded = %+v", found)
	}
	if name := registry.Resolve(sub); name != "notes" {
		t.Fatalf("resolve %s = %q", sub, name)
	}
	// A directory beside the workspace is outside it. Create it first so both
	// platforms canonicalize the path before comparing.
	sibling := filepath.Join(filepath.Dir(root), "other")
	if err := os.MkdirAll(sibling, 0700); err != nil {
		t.Fatal(err)
	}
	if name := registry.Resolve(sibling); name != "" {
		t.Fatalf("a sibling directory resolved to %q", name)
	}
	if _, err = registry.Create("notes", t.TempDir()); err == nil {
		t.Fatal("a duplicate name was accepted")
	}
	if err = registry.Remove("notes"); err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Get("notes"); err == nil {
		t.Fatal("a removed workspace was found")
	}
}

func TestGitWorkspaceCoversWorktrees(t *testing.T) {
	git := requireGit(t)
	state, repo := t.TempDir(), t.TempDir()
	runGit(t, git, repo, "init")
	commitFile(t, git, repo)

	registry, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	created, err := registry.Create("repo", repo)
	if err != nil {
		t.Fatal(err)
	}
	if real := realPath(t, repo); created.Kind != KindGit || created.Path != real || created.Repo != real {
		t.Fatalf("created = %+v, want path and repo %s", created, real)
	}
	// A directory inside the repository belongs to it.
	nested := filepath.Join(repo, "nested")
	if err = os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if name := registry.Resolve(nested); name != "repo" {
		t.Fatalf("nested resolve = %q", name)
	}

	linked := filepath.Join(t.TempDir(), "wt")
	runGit(t, git, repo, "worktree", "add", "-b", "side", linked)
	if name := registry.Resolve(linked); name != "repo" {
		t.Fatalf("worktree resolve = %q, want the repository workspace", name)
	}
	if _, err = registry.Create("again", linked); err == nil {
		t.Fatal("a second workspace for the same repository was accepted")
	}

	worktree, err := created.CreateWorktree(filepath.Join(state, "worktrees"), "feature")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(state, "worktrees", "repo", "feature"); worktree != want {
		t.Fatalf("worktree = %q, want %q", worktree, want)
	}
	if info, err := os.Stat(worktree); err != nil || !info.IsDir() {
		t.Fatalf("worktree %s: %v", worktree, err)
	}
	// Asking again reuses it rather than failing on the directory git already made.
	// git reports the physical path, so this also covers a state directory reachable
	// through a symlink.
	if again, err := created.CreateWorktree(filepath.Join(state, "worktrees"), "feature"); err != nil || again != worktree {
		t.Fatalf("second create: %q, %v", again, err)
	}
}

// realPath is what git reports for a temp directory on macOS, where /var links to
// /private/var.
func realPath(t *testing.T, path string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func requireGit(t *testing.T) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	return git
}

func runGit(t *testing.T, git, dir string, args ...string) {
	t.Helper()
	out, err := exec.Command(git, append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func commitFile(t *testing.T, git, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("oneagent\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(t, git, dir, "add", "README")
	runGit(t, git, dir, "-c", "user.email=test@example.com", "-c", "user.name=test", "commit", "-m", "init")
}
