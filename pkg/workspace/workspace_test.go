//go:build darwin || linux

package workspace

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	resolver := registry.Resolver()
	if got := resolver.Lookup(nested); got.IsWorktree || got.ID != created.ID {
		t.Fatalf("main checkout: %+v", got)
	}
	for _, dir := range []string{linked, filepath.Join(linked, "src")} {
		if got := resolver.Lookup(dir); !got.IsWorktree || got.ID != created.ID {
			t.Fatalf("linked checkout %s: %+v", dir, got)
		}
	}
	if _, err = registry.Create("again", linked); err == nil {
		t.Fatal("a second workspace for the same repository was accepted")
	}

	worktree, err := created.CreateWorktree(filepath.Join(state, "worktrees"), "feature")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(state, "worktrees", shortHash(created.ID), "feature"); worktree != want {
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

func TestEditWorkspaceDirectoriesKeepsItsIdentity(t *testing.T) {
	state, first, second, third := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	registry, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := registry.Create("project", first)
	if err != nil {
		t.Fatal(err)
	}
	fromAnotherWindow, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fromAnotherWindow.Create("other", t.TempDir()); err != nil {
		t.Fatal(err)
	}

	if err = registry.SetDirectories("project", []string{second, third}); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Get("project")
	if err != nil || got.ID != legacy.ID || got.Created != legacy.Created || got.Path != realPath(t, second) {
		t.Fatalf("updated workspace = %+v, %v", got, err)
	}
	want := []Directory{{Path: realPath(t, second)}, {Path: realPath(t, third)}}
	if !slices.Equal(got.Directories(), want) {
		t.Fatalf("saved directories = %+v, want %+v", got.Directories(), want)
	}
	other, err := reopened.Get("other")
	if err != nil {
		t.Fatal(err)
	}
	if err = reopened.SetDirectories("project", []string{first, other.Path}); err == nil {
		t.Fatal("another workspace's directory was accepted")
	}
	if err = reopened.SetDirectories("project", []string{second, second}); err == nil {
		t.Fatal("duplicate directories were accepted")
	}
	if reopened.Resolve(first) != "" || reopened.Resolve(second) != "project" || reopened.Resolve(third) != "project" {
		t.Fatal("directory membership changed after an invalid edit")
	}
}

func TestWorkspaceIDIsTheRepositoryRemote(t *testing.T) {
	git := requireGit(t)
	state, repo := t.TempDir(), t.TempDir()
	runGit(t, git, repo, "init")
	runGit(t, git, repo, "remote", "add", "origin", "git@github.com:AllenXu93/oneAgent.git")

	registry, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	created, err := registry.Create("repo", repo)
	if err != nil {
		t.Fatal(err)
	}
	if want := "git:github.com/AllenXu93/oneAgent"; created.ID != want {
		t.Fatalf("id = %q, want %q", created.ID, want)
	}
	// The ID, not the local path, is what another machine sees.
	if got := registry.ID("repo"); got != created.ID {
		t.Fatalf("registry id = %q, want %q", got, created.ID)
	}
	if got := registry.Resolver().ID(repo); got != created.ID {
		t.Fatalf("resolved id = %q, want %q", got, created.ID)
	}
}

func TestWorkspaceIDFallsBackToName(t *testing.T) {
	state, dir := t.TempDir(), t.TempDir()
	registry, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	created, err := registry.Create("notes", dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := "name:notes"; created.ID != want {
		t.Fatalf("id = %q, want %q", created.ID, want)
	}
	if _, err = registry.CreateWithID("same", t.TempDir(), created.ID); err == nil {
		t.Fatal("a duplicate id was accepted")
	}
	custom, err := registry.CreateWithID("team", t.TempDir(), "team:shared")
	if err != nil || custom.ID != "team:shared" {
		t.Fatalf("custom = %+v, %v", custom, err)
	}
}

func TestOpenGivesVersionOneEntriesAnID(t *testing.T) {
	state, repo := t.TempDir(), t.TempDir()
	runGit(t, requireGit(t), repo, "init")
	runGit(t, requireGit(t), repo, "remote", "add", "origin", "https://github.com/AllenXu93/oneAgent.git")
	old := file{
		Version: 1,
		Workspaces: []Workspace{{
			Name: "repo", Path: realPath(t, repo), Kind: KindGit, Repo: realPath(t, repo),
		}},
	}
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(state, FileName), data, 0600); err != nil {
		t.Fatal(err)
	}

	registry, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	found, err := registry.Get("repo")
	if err != nil {
		t.Fatal(err)
	}
	if want := "git:github.com/AllenXu93/oneAgent"; found.ID != want {
		t.Fatalf("migrated id = %q, want %q", found.ID, want)
	}
	// The upgrade is written, so the next process starts from version 2.
	reopened, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.ID("repo"); got != found.ID {
		t.Fatalf("reloaded id = %q, want %q", got, found.ID)
	}
	saved, err := os.ReadFile(filepath.Join(state, FileName))
	if err != nil {
		t.Fatal(err)
	}
	var got file
	if err = json.Unmarshal(saved, &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != 2 {
		t.Fatalf("saved version = %d, want 2 for single-directory entries", got.Version)
	}
}

func TestNormalizeRemote(t *testing.T) {
	cases := map[string]string{
		"git@github.com:AllenXu93/oneAgent.git":             "github.com/AllenXu93/oneAgent",
		"https://github.com/AllenXu93/oneAgent.git":         "github.com/AllenXu93/oneAgent",
		"https://user:secret@github.com/AllenXu93/oneAgent": "github.com/AllenXu93/oneAgent",
		"ssh://git@github.com:22/AllenXu93/oneAgent.git":    "github.com/AllenXu93/oneAgent",
		"file:///tmp/repo.git":                              "file:/tmp/repo",
		"":                                                  "",
	}
	for remote, want := range cases {
		if got := normalizeRemote(remote); got != want {
			t.Errorf("normalizeRemote(%q) = %q, want %q", remote, got, want)
		}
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

func TestWorktreeUsesShortHashSurvivesRenameAndSafeRemove(t *testing.T) {
	git := requireGit(t)
	state, repo, wtRoot := t.TempDir(), t.TempDir(), t.TempDir()
	runGit(t, git, repo, "init")
	commitFile(t, git, repo)

	registry, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	w, err := registry.Create("orig-name", repo)
	if err != nil {
		t.Fatal(err)
	}
	wtPath, err := w.CreateWorktree(wtRoot, "feat-1")
	if err != nil {
		t.Fatal(err)
	}
	wantSub := filepath.Join(wtRoot, shortHash(w.ID), "feat-1")
	if !samePath(wtPath, wantSub) {
		t.Fatalf("wtPath = %q, want %q", wtPath, wantSub)
	}

	// Renaming the workspace keeps reusing the same worktree directory.
	if err := registry.Rename("orig-name", "renamed-ws"); err != nil {
		t.Fatal(err)
	}
	w2, err := registry.Get("renamed-ws")
	if err != nil {
		t.Fatal(err)
	}
	reused, err := w2.CreateWorktree(wtRoot, "feat-1")
	if err != nil {
		t.Fatal(err)
	}
	if !samePath(reused, wtPath) {
		t.Fatalf("reused = %q, want %q", reused, wtPath)
	}
	// Requesting the same branch from a different worktree root reuses the existing worktree holding that branch.
	reusedElsewhere, err := CreateWorktreeAt(w2.Path, t.TempDir(), "other-key", "", "feat-1")
	if err != nil {
		t.Fatal(err)
	}
	if !samePath(reusedElsewhere, wtPath) {
		t.Fatalf("reusedElsewhere = %q, want %q", reusedElsewhere, wtPath)
	}

	// ListWorktrees reports the managed worktree.
	list, err := ListWorktrees(w2.Path, wtRoot)
	if err != nil {
		t.Fatal(err)
	}
	foundManaged := false
	for _, info := range list {
		if samePath(info.Path, wtPath) && info.Managed && !info.Dirty {
			foundManaged = true
		}
	}
	if !foundManaged {
		t.Fatalf("expected clean managed worktree in %+v", list)
	}

	// Dirty worktree is refused by RemoveWorktree(force=false).
	if err := os.WriteFile(filepath.Join(wtPath, "dirty.txt"), []byte("uncommitted"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveWorktree(w2.Path, wtPath, false); err == nil {
		t.Fatal("expected RemoveWorktree to refuse dirty worktree")
	}

	// Removing untracked file makes it clean and removable.
	if err := os.Remove(filepath.Join(wtPath, "dirty.txt")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveWorktree(w2.Path, wtPath, false); err != nil {
		t.Fatalf("RemoveWorktree clean failed: %v", err)
	}
}

func TestWorkspaceProjectConversionPinningAndMove(t *testing.T) {
	state := t.TempDir()
	d1, d2, d3 := t.TempDir(), t.TempDir(), t.TempDir()
	registry, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	wAlpha, err := registry.Create("alpha", d1)
	if err != nil {
		t.Fatal(err)
	}
	wBeta, err := registry.CreateFromProject("beta", "codex:proj-1", []string{d2, d3})
	if err != nil {
		t.Fatal(err)
	}
	if wBeta.SourceProject != "codex:proj-1" || len(wBeta.Directories()) != 2 {
		t.Fatalf("converted = %+v", wBeta)
	}
	// Repeating conversion returns the existing mapped workspace.
	again, err := registry.CreateFromProject("beta", "codex:proj-1", []string{d2, d3})
	if err != nil || again.ID != wBeta.ID {
		t.Fatalf("repeat convert = %+v, %v", again, err)
	}
	if err := registry.SetPinned(wBeta.Name, true); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	list := reopened.List()
	slices.SortStableFunc(list, CompareOrder)
	if list[0].Name != wBeta.Name || !list[0].Pinned || list[1].Name != wAlpha.Name {
		t.Fatalf("ordered = %+v", list)
	}
	// Unpin both and move beta above alpha.
	if err := reopened.SetPinned(wBeta.Name, false); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Move(wBeta.Name, -1); err != nil {
		t.Fatal(err)
	}
	list = reopened.List()
	slices.SortStableFunc(list, CompareOrder)
	if list[0].Name != wBeta.Name || list[1].Name != wAlpha.Name {
		t.Fatalf("after move ordered = %+v", list)
	}
}
