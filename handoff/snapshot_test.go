package handoff

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestSnapshotScopeAndWorkingDirectory(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	git("init", "-q", "-b", "task/review")
	sub := filepath.Join(repo, "pkg")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(sub, "app")
	if err := os.WriteFile(file, []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("-c", "user.name=review", "-c", "user.email=review@example.invalid", "commit", "-qm", "baseline")
	base := Baseline(ctx, sub)
	revision, err := InspectRevision(ctx, sub)
	if err != nil || revision != (Revision{Branch: "task/review", Head: base}) {
		t.Fatalf("source revision: %+v %v", revision, err)
	}
	s, err := Capture(ctx, sub, base, nil)
	if err != nil || s.Subdir != "pkg" || len(s.Patch) != 0 {
		t.Fatalf("clean scope: %+v %v", s, err)
	}
	cwd, err := s.Restore(ctx, repo, t.TempDir())
	if err != nil || filepath.Base(cwd) != "pkg" {
		t.Fatal("restored cwd", cwd, err)
	}
	restored, err := InspectRevision(ctx, cwd)
	if err != nil || restored != (Revision{Head: base}) {
		t.Fatalf("restored revision: %+v %v", restored, err)
	}
	if err = os.WriteFile(file, []byte("next\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Capture(ctx, sub, base, nil); err == nil {
		t.Fatal("unselected dirty workspace accepted")
	}
	if _, err = Capture(ctx, sub, base, []string{"pkg"}); err == nil {
		t.Fatal("directory accepted as a selected file")
	}
	s, err = Capture(ctx, sub, base, []string{"pkg/app"})
	if err != nil {
		t.Fatal(err)
	}
	s.Patch = nil
	if _, err = s.Restore(ctx, repo, t.TempDir()); err == nil {
		t.Fatal("incomplete snapshot accepted")
	}
}
