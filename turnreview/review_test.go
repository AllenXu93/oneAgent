package turnreview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.com"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
	return strings.TrimSuffix(string(output), "\n")
}

func put(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func repo(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	git(t, d, "init", "-q")
	put(t, filepath.Join(d, ".gitignore"), "ignored.png\n")
	put(t, filepath.Join(d, "keep"), "committed\n")
	put(t, filepath.Join(d, "before name"), "rename contents\n")
	git(t, d, "add", ".")
	git(t, d, "commit", "-qm", "baseline")
	return d
}

func capture(t *testing.T, state, turn, cwd string) *Capture {
	t.Helper()
	c, err := Begin(context.Background(), state, "session", turn, cwd, false)
	if err != nil || c == nil {
		t.Fatalf("start %s: capture=%#v err=%v", turn, c, err)
	}
	return c
}

func finish(t *testing.T, c *Capture) {
	t.Helper()
	if err := c.Finish(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func lookup(t *testing.T, state, turn string, q Query) Reply {
	t.Helper()
	response, err := Read(context.Background(), state, "session", turn, q)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func TestReviewUsesWorktreeSnapshotsWithoutChangingIndex(t *testing.T) {
	dir, state := repo(t), t.TempDir()
	put(t, filepath.Join(dir, "keep"), "already staged\n")
	git(t, dir, "add", "keep")
	put(t, filepath.Join(dir, "keep"), "dirty before\n")
	put(t, filepath.Join(dir, "ignored.png"), "ignored before\n")
	head := git(t, dir, "rev-parse", "HEAD")
	index, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	old := capture(t, state, "old", dir)
	if pending := lookup(t, state, "old", Query{}).Summary; pending.Status != StatusPending {
		t.Fatalf("pending: %+v", pending)
	}
	put(t, filepath.Join(dir, "keep"), "after\nadded\n")
	put(t, filepath.Join(dir, "ignored.png"), "ignored after\n")
	put(t, filepath.Join(dir, "binary"), "test\x00binary")
	if err := os.Rename(filepath.Join(dir, "before name"), filepath.Join(dir, "after\t写真")); err != nil {
		t.Fatal(err)
	}
	finish(t, old)
	summary := lookup(t, state, "old", Query{}).Summary
	if summary.Status != StatusReady || summary.Scope != ScopeTurn || summary.FileCount != 3 ||
		summary.Added != 2 || summary.Deleted != 1 || summary.Version == "" {
		t.Fatalf("summary: %+v", summary)
	}
	reply := lookup(t, state, "old", Query{List: true, Version: summary.Version, Limit: 1})
	if len(reply.Files) != 1 || !reply.HasMore || reply.NextOffset != 1 ||
		reply.Files[0].OldPath != "before name" || reply.Files[0].Path != "after\t写真" || reply.Files[0].Status != "renamed" {
		t.Fatalf("rename: %+v", reply)
	}
	reply = lookup(t, state, "old", Query{List: true, Version: summary.Version, Offset: reply.NextOffset})
	if len(reply.Files) != 2 || reply.HasMore || !reply.Files[0].Binary {
		t.Fatalf("remaining: %+v", reply)
	}
	if current, err := os.ReadFile(filepath.Join(dir, ".git", "index")); err != nil || !bytes.Equal(index, current) {
		t.Fatalf("index changed: %v", err)
	}
	if got := git(t, dir, "rev-parse", "HEAD"); got != head {
		t.Fatalf("HEAD changed: %s", got)
	}

	// A later working copy change and a repeated invocation cannot replace the saved version.
	put(t, filepath.Join(dir, "keep"), "new workspace contents\n")
	if c, err := Begin(context.Background(), state, "session", "old", dir, false); c != nil || err != nil {
		t.Fatalf("record unexpectedly replaced: %+v %v", c, err)
	}
	diff := lookup(t, state, "old", Query{FileID: reply.Files[1].ID, Version: summary.Version})
	if diff.Patch == nil || !strings.Contains(diff.Patch.Text, "-dirty before\n+after\n+added") ||
		strings.Contains(diff.Patch.Text, "committed") || strings.Contains(diff.Patch.Text, "new workspace contents") {
		t.Fatalf("diff: %+v", diff.Patch)
	}
	if _, err := Read(context.Background(), state, "session", "old", Query{List: true, Version: "stale"}); !errors.Is(err, ErrVersion) {
		t.Fatalf("stale version: %v", err)
	}
	if _, err := Read(context.Background(), state, "session", "old", Query{FileID: "../../credentials", Version: summary.Version}); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("arbitrary path: %v", err)
	}
}

func TestReviewTreatsPathsAsLiteralAndDoesNotInvokeFilters(t *testing.T) {
	dir, state := repo(t), t.TempDir()
	put(t, filepath.Join(dir, ".gitattributes"), "*.filtered filter=sentinel diff=sentinel\n")
	git(t, dir, "config", "filter.sentinel.clean", "touch filter-ran")
	git(t, dir, "config", "diff.sentinel.textconv", "touch diff-ran")
	const literal = ":(glob)*.filtered"
	put(t, filepath.Join(dir, literal), "literal before\n")
	c := capture(t, state, "literal", dir)
	put(t, filepath.Join(dir, literal), "literal after\n")
	put(t, filepath.Join(dir, "another.filtered"), "other contents\n")
	finish(t, c)
	summary := lookup(t, state, "literal", Query{}).Summary
	page := lookup(t, state, "literal", Query{List: true, Version: summary.Version})
	if len(page.Files) != 2 || page.Files[0].Path != literal {
		t.Fatalf("literal filename: %+v", page)
	}
	reply := lookup(t, state, "literal", Query{FileID: page.Files[0].ID, Version: summary.Version})
	if reply.Patch == nil || !strings.Contains(reply.Patch.Text, "-literal before\n+literal after") ||
		strings.Contains(reply.Patch.Text, "other contents") {
		t.Fatalf("literal file matched siblings: %+v", reply)
	}
	for _, marker := range []string{"filter-ran", "diff-ran"} {
		if _, err := os.Stat(filepath.Join(dir, marker)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("external command ran: %s: %v", marker, err)
		}
	}
}

func TestReviewScopeAndRestart(t *testing.T) {
	dir, state := repo(t), t.TempDir()
	first := capture(t, state, "first", dir)
	second := capture(t, state, "second", dir)
	put(t, filepath.Join(dir, "keep"), "overlap\n")
	finish(t, second)
	finish(t, first)
	for _, turn := range []string{"first", "second"} {
		s := lookup(t, state, turn, Query{}).Summary
		if s.Scope != ScopeWorkspace || s.Reason != "overlapping_turns" {
			t.Fatalf("scope of %s: %+v", turn, s)
		}
	}
	third := capture(t, state, "third", dir)
	git(t, dir, "add", "keep")
	git(t, dir, "commit", "-qm", "commit during turn")
	put(t, filepath.Join(dir, "keep"), "after commit\n")
	finish(t, third)
	if s := lookup(t, state, "third", Query{}).Summary; s.Scope != ScopeWorkspace || s.Reason != "git_history_changed" {
		t.Fatalf("history: %+v", s)
	}
	_ = capture(t, state, "lost", dir)
	put(t, filepath.Join(dir, "keep"), "written without a proven end boundary\n")
	if c, err := Begin(context.Background(), state, "session", "lost", dir, true); c != nil || err != nil {
		t.Fatalf("unsafe restart: %+v %v", c, err)
	}
	if s := lookup(t, state, "lost", Query{}).Summary; s.Status != StatusUnavailable || s.Reason != "interrupted_boundary" {
		t.Fatalf("restart: %+v", s)
	}
	if s := lookup(t, state, "native-history", Query{}).Summary; s.Status != StatusUnavailable || s.Reason != "no_baseline" {
		t.Fatalf("history without baseline: %+v", s)
	}
}

func TestReviewCoverageAndPatchBound(t *testing.T) {
	dir, state := repo(t), t.TempDir()
	c := capture(t, state, "empty", dir)
	finish(t, c)
	if s := lookup(t, state, "empty", Query{}).Summary; s.Status != StatusEmpty {
		t.Fatalf("empty: %+v", s)
	}
	c = capture(t, state, "large", dir)
	put(t, filepath.Join(dir, "too-big"), strings.Repeat("x", maxFileBytes+1))
	put(t, filepath.Join(dir, "large-patch"), strings.Repeat("long line creates a bounded patch\n", maxPatch/16))
	finish(t, c)
	s := lookup(t, state, "large", Query{}).Summary
	if !s.Partial || s.FileCount != 1 {
		t.Fatalf("coverage: %+v", s)
	}
	f := lookup(t, state, "large", Query{List: true, Version: s.Version}).Files[0]
	patch := lookup(t, state, "large", Query{FileID: f.ID, Version: s.Version}).Patch
	if patch == nil || !patch.Truncated || len(patch.Text) != maxPatch {
		if patch == nil {
			t.Fatalf("patch was missing: %+v", lookup(t, state, "large", Query{FileID: f.ID, Version: s.Version}))
		}
		t.Fatalf("patch not bounded: truncated=%v bytes=%d start=%q", patch.Truncated, len(patch.Text), patch.Text[:min(100, len(patch.Text))])
	}
}

func TestReviewCapturesEditsAfterLargeUnchangedTrackedFiles(t *testing.T) {
	dir, state := t.TempDir(), t.TempDir()
	git(t, dir, "init", "-q")
	const trackedBytes = 64 << 20
	for i := range trackedBytes / maxFileBytes {
		path := filepath.Join(dir, fmt.Sprintf("tracked-%02d.bin", i))
		put(t, path, "")
		if err := os.Truncate(path, maxFileBytes); err != nil {
			t.Fatal(err)
		}
	}
	const document = "z-design.md"
	put(t, filepath.Join(dir, document), "baseline\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-qm", "large tracked worktree")

	c := capture(t, state, "large-tracked", dir)
	const updated = "updated design\n"
	put(t, filepath.Join(dir, document), updated)
	finish(t, c)
	if c.value.Before.Bytes != 0 || c.value.After.Bytes != int64(len(updated)) {
		t.Errorf("blob input before/after: %d/%d", c.value.Before.Bytes, c.value.After.Bytes)
	}
	summary := lookup(t, state, "large-tracked", Query{}).Summary
	if summary.Status != StatusReady || summary.Partial || summary.FileCount != 1 {
		t.Fatalf("unchanged tracked files consumed the snapshot budget: %+v", summary)
	}
	page := lookup(t, state, "large-tracked", Query{List: true, Version: summary.Version})
	if len(page.Files) != 1 || page.Files[0].Path != document {
		t.Fatalf("file list: %+v", page)
	}
	patch := lookup(t, state, "large-tracked", Query{FileID: page.Files[0].ID, Version: summary.Version}).Patch
	if patch == nil || !strings.Contains(patch.Text, "-baseline\n+updated design") {
		t.Fatalf("patch: %+v", patch)
	}
}

func TestReviewCapturesChangesAbovePreviousSnapshotLimit(t *testing.T) {
	dir, state := repo(t), t.TempDir()
	c := capture(t, state, "large-changes", dir)
	const fileCount = 17
	for i := range fileCount {
		path := filepath.Join(dir, fmt.Sprintf("generated-%02d.bin", i))
		put(t, path, "")
		if err := os.Truncate(path, maxFileBytes); err != nil {
			t.Fatal(err)
		}
	}
	finish(t, c)
	if c.value.After.Bytes != fileCount*maxFileBytes {
		t.Errorf("blob input: got %d bytes, want %d", c.value.After.Bytes, fileCount*maxFileBytes)
	}
	summary := lookup(t, state, "large-changes", Query{}).Summary
	if summary.Status != StatusReady || summary.Partial || summary.FileCount != fileCount {
		t.Fatalf("large changes were not fully captured: %+v", summary)
	}
}

func TestReviewUnbornAndLinkedWorktree(t *testing.T) {
	dir, state := t.TempDir(), t.TempDir()
	git(t, dir, "init", "-q")
	initial := capture(t, state, "unborn", dir)
	put(t, filepath.Join(dir, "first"), "unborn baseline\n")
	finish(t, initial)
	if s := lookup(t, state, "unborn", Query{}).Summary; s.Status != StatusReady || s.FileCount != 1 {
		t.Fatalf("unborn: %+v", s)
	}
	git(t, dir, "add", "first")
	git(t, dir, "commit", "-qm", "initial")
	worktree := filepath.Join(t.TempDir(), "linked")
	git(t, dir, "worktree", "add", "-b", "linked", worktree)
	nested := filepath.Join(worktree, "folder")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	c := capture(t, state, "linked", nested)
	put(t, filepath.Join(nested, "file"), "inside linked worktree\n")
	finish(t, c)
	s := lookup(t, state, "linked", Query{}).Summary
	if s.Status != StatusReady || s.FileCount != 1 {
		t.Fatalf("linked: %+v", s)
	}
	f := lookup(t, state, "linked", Query{List: true, Version: s.Version}).Files[0]
	if f.Path != "folder/file" {
		t.Fatalf("linked path: %+v", f)
	}
}

func TestWorktreeLiveReview(t *testing.T) {
	ctx := context.Background()
	d := repo(t)
	w := filepath.Join(t.TempDir(), "linked")
	git(t, d, "worktree", "add", "-qb", "linked", w)
	w, err := filepath.EvalSymlinks(w)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(d, "unrelated"), "wrong")
	put(t, filepath.Join(w, "keep"), "staged\n")
	git(t, w, "add", "keep")
	put(t, filepath.Join(w, "keep"), "working\n")
	put(t, filepath.Join(w, "ignored.png"), "ignored")
	put(t, filepath.Join(w, "new name"), "line\nsecond")
	put(t, filepath.Join(w, "binary"), "a\x00b")
	before := git(t, w, "status", "--porcelain")
	got, err := ReadWorktree(ctx, d, w)
	if err != nil || got == nil || got.Branch != "linked" || got.Summary.FileCount != 3 || got.Summary.Added != 3 || got.Summary.Deleted != 1 {
		t.Fatalf("bad workspace %+v %v", got, err)
	}
	for _, f := range got.Files {
		if f.Path == "binary" && f.Binary {
			continue
		}
		patch, err := got.Patch(ctx, f.ID)
		if err != nil || !(strings.Contains(patch.Text, "+working") || strings.Contains(patch.Text, "+second")) {
			t.Fatalf("bad patch %v %v", patch, err)
		}
	}
	if git(t, w, "status", "--porcelain") != before {
		t.Fatal("changed worktree")
	}
	if _, err := ReadWorktree(ctx, d, repo(t)); err == nil {
		t.Fatal("followed unrelated worktree")
	}
}

func TestReviewDeletedBinaryUsesBaselineOnly(t *testing.T) {
	dir, state := repo(t), t.TempDir()
	const data = "old\x00image"
	path := filepath.Join(dir, "deleted [a].png")
	put(t, path, data)
	c := capture(t, state, "deleted-image", dir)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	finish(t, c)
	put(t, path, "replacement")
	version := lookup(t, state, "deleted-image", Query{}).Summary.Version
	files := lookup(t, state, "deleted-image", Query{Version: version, List: true})
	if len(files.Files) != 1 || files.Files[0].Status != "deleted" || !files.Files[0].Binary || files.Snapshot != nil {
		t.Fatalf("manifest: %+v", files)
	}
	selected := lookup(t, state, "deleted-image", Query{Version: version, FileID: files.Files[0].ID})
	if selected.Snapshot == nil || string(selected.Snapshot.Data) != data {
		t.Fatalf("wrong deleted blob: %+v", selected)
	}
	encoded, err := json.Marshal(selected)
	if err != nil || bytes.Contains(encoded, []byte("deleted [a].png")) || bytes.Contains(encoded, []byte("Snapshot")) {
		t.Fatalf("private snapshot leaked: %s, %v", encoded, err)
	}
}
