//go:build darwin || linux

package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProjectRootVerifiesWorktree(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main, linked, other := filepath.Join(base, "main"), filepath.Join(base, "linked"), filepath.Join(base, "other")
	admin := filepath.Join(main, ".git", "worktrees", "test")
	for _, p := range []string{admin, filepath.Join(linked, "sub"), other} {
		if err = os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for path, value := range map[string]string{
		filepath.Join(admin, "gitdir"): filepath.Join(linked, ".git"),
		filepath.Join(linked, ".git"):  "gitdir: " + admin,
		filepath.Join(other, ".git"):   "gitdir: " + admin,
	} {
		if err = os.WriteFile(path, []byte(value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for dir, want := range map[string]string{main: main, linked: main, filepath.Join(linked, "sub"): main, other: other, base: base} {
		if got, err := ProjectRoot(dir); err != nil || got != want {
			t.Errorf("%s: %s %v, want %s", dir, got, err, want)
		}
	}
}
