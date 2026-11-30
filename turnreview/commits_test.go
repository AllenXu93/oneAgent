package turnreview

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReviewFallsBackToCommitsFromTheRecordedTurn(t *testing.T) {
	started := time.Date(2026, 11, 30, 6, 20, 27, 0, time.UTC)
	at := func(seconds int) {
		t.Helper()
		t.Setenv("GIT_COMMITTER_DATE", started.Add(time.Duration(seconds)*time.Second).Format(time.RFC3339))
	}
	at(-20)
	dir, state := repo(t), t.TempDir()
	branch := git(t, dir, "symbolic-ref", "--short", "HEAD")
	git(t, dir, "checkout", "-qb", "feature")
	put(t, filepath.Join(dir, "design"), "existing design\n")
	git(t, dir, "add", "design")
	git(t, dir, "commit", "-qm", "existing design")
	git(t, dir, "checkout", "-q", branch)
	at(1)
	git(t, dir, "checkout", "-q", "feature")
	at(2)
	git(t, dir, "mv", "design", "renamed-design")
	git(t, dir, "commit", "--amend", "-q", "--no-edit")
	at(3)
	put(t, filepath.Join(dir, "keep"), "changed in the turn\n")
	git(t, dir, "commit", "-qam", "implementation")
	at(5)
	put(t, filepath.Join(dir, "keep"), "changed by a later turn\n")
	git(t, dir, "commit", "-qam", "later")
	put(t, filepath.Join(dir, "keep"), "uncommitted work\n")

	ctx := t.Context()
	r, err := discover(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	// Legacy coverage failures predate the explicit StartedAt field.
	value := record{Repo: r, ChangedAt: started, Summary: Summary{Status: StatusUnavailable, Reason: ReasonWorktreeLimit}}
	path := metadata(state, "session", "legacy")
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}

	readFinished := func(q Query, finished time.Time) Reply {
		t.Helper()
		got, err := ReadWithTurnEnd(ctx, state, "session", "legacy", q, func() time.Time { return finished })
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := readFinished(Query{}, time.Time{}); got.Summary != value.Summary {
		t.Fatalf("unfinished turn should keep the snapshot status: %+v", got)
	}
	if got := readFinished(Query{}, started.Add(time.Second)); got.Summary != value.Summary {
		t.Fatalf("turn without confirmed commits should keep the snapshot status: %+v", got)
	}
	finished := started.Add(4 * time.Second)
	got := readFinished(Query{}, finished).Summary
	if got.Status != StatusReady || got.Scope != ScopeWorkspace || got.Reason != ReasonCommitFallback || got.FileCount != 2 {
		t.Fatalf("expected the committed changes: %+v", got)
	}
	page := readFinished(Query{Version: got.Version, List: true, Limit: 1}, finished)
	if len(page.Files) != 1 || page.Files[0].Path != "keep" || !page.HasMore {
		t.Fatalf("first page: %+v", page)
	}
	next := readFinished(Query{Version: got.Version, List: true, Offset: page.NextOffset}, finished)
	if len(next.Files) != 1 || next.Files[0].OldPath != "design" || next.Files[0].Path != "renamed-design" {
		t.Fatalf("amend should compare against the existing design commit: %+v", next)
	}
	patch := readFinished(Query{Version: got.Version, FileID: page.Files[0].ID}, finished).Patch
	if patch == nil || !strings.Contains(patch.Text, "-committed\n+changed in the turn") ||
		strings.Contains(patch.Text, "later turn") || strings.Contains(patch.Text, "uncommitted work") {
		t.Fatalf("patch should only contain committed content from the recorded window: %+v", patch)
	}
}

func TestCommitFallbackRejectsMixedBranchHistories(t *testing.T) {
	start := time.Date(2026, 11, 30, 6, 20, 27, 0, time.UTC)
	t.Setenv("GIT_COMMITTER_DATE", start.Add(-time.Second).Format(time.RFC3339))
	dir := repo(t)
	branch := git(t, dir, "symbolic-ref", "--short", "HEAD")
	git(t, dir, "branch", "other")
	t.Setenv("GIT_COMMITTER_DATE", start.Add(time.Second).Format(time.RFC3339))
	put(t, filepath.Join(dir, "keep"), "on "+branch+"\n")
	git(t, dir, "commit", "-qam", "first")
	t.Setenv("GIT_COMMITTER_DATE", start.Add(2*time.Second).Format(time.RFC3339))
	git(t, dir, "checkout", "-q", "other")
	put(t, filepath.Join(dir, "keep"), "on other\n")
	git(t, dir, "commit", "-qam", "second")
	r, err := discover(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if before, after := commitSpan(t.Context(), r, start.Unix(), start.Unix()+3); before != "" || after != "" {
		t.Fatalf("cannot represent two branch histories in a single diff: %s..%s", before, after)
	}
}

func TestReviewRecoversCommitsWhenSnapshotSkippedTheChangedFile(t *testing.T) {
	dir, state := repo(t), t.TempDir()
	ctx := t.Context()
	file := filepath.Join(dir, "large-binary")
	before := "\x00" + strings.Repeat("a", maxFileBytes)
	put(t, file, before)
	git(t, dir, "add", "large-binary")
	git(t, dir, "commit", "-qm", "large baseline")
	c := capture(t, state, "partial", dir)

	when := c.value.StartedAt.Add(2 * time.Second)
	t.Setenv("GIT_COMMITTER_DATE", when.Format(time.RFC3339))
	put(t, file, before+"b")
	git(t, dir, "commit", "-qam", "large change")
	finish(t, c)

	if s := lookup(t, state, "partial", Query{}).Summary; s.Status != StatusUnavailable || s.Reason != ReasonPartialCoverage {
		t.Fatalf("snapshot should report incomplete coverage: %+v", s)
	}
	readResult := func(q Query) Reply {
		t.Helper()
		got, err := ReadWithTurnEnd(ctx, state, "session", "partial", q, func() time.Time {
			return when.Add(time.Second)
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	s := readResult(Query{}).Summary
	if s.Status != StatusReady || s.Reason != ReasonCommitFallback || s.FileCount != 1 {
		t.Fatalf("expected one committed file: %+v", s)
	}
	got := readResult(Query{Version: s.Version, List: true})
	if len(got.Files) != 1 || got.Files[0].Path != "large-binary" || !got.Files[0].Binary {
		t.Fatalf("expected the committed binary: %+v", got)
	}
}
