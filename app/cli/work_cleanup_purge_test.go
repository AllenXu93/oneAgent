//go:build darwin || linux

package cli

import (
	"bufio"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
	"golang.org/x/sys/unix"
)

func TestWorkCleanupPurgeRejectsRecentlyRecoveredOldFile(t *testing.T) {
	fixture := newCleanupPurgeFixture(t)
	file := fixture.write("old.log", "old contents")
	old := time.Now().AddDate(-1, 0, 0)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	manifest, digest, journal := fixture.preview(file)
	if _, err := fixture.run("--apply", "--manifest", manifest, "--approve", digest); err != nil {
		t.Fatal(err)
	}
	// Give the batch and its manifest an old mtime too. None of these mtimes
	// establish how long the numbered file has been in recovery.
	for _, path := range []string{journal, filepath.Join(journal, recoveryManifest)} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	want := "30 days"
	if !fixture.supportsRecoveryTime() {
		want = "cannot verify recovery time"
	}
	if _, err := fixture.run("--purge", "--manifest", manifest, "--approve", digest); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("purge of recently recovered file should report %q: %v", want, err)
	}
	fixture.assertContents(filepath.Join(journal, "0001"), "old contents")
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatalf("original path changed: %v", err)
	}
}

func TestWorkCleanupPurgeApprovalAndJournal(t *testing.T) {
	fixture := newCleanupPurgeFixture(t)
	file := fixture.write("approved.log", "approved")
	manifest, digest, journal := fixture.preview(file)
	args := []string{"--manifest", manifest, "--approve", digest}
	for _, flags := range [][]string{
		{"--purge"},
		{"--purge", "--manifest", manifest, "--approve", strings.Repeat("a", 64)},
		append([]string{"--purge", "--apply"}, args...),
		append([]string{"--purge", "--restore"}, args...),
		append([]string{"--purge", "--dry-run"}, args...),
		append([]string{"--purge", "--root", fixture.root}, args...),
		append([]string{"--purge", file}, args...),
		append([]string{"--purge"}, args...), // No recovery record yet.
	} {
		if _, err := fixture.run(flags...); err == nil {
			t.Fatalf("purge accepted %q", flags)
		}
	}
	fixture.assertContents(file, "approved")
	fixture.assertMissing(filepath.Join(fixture.root, recoveryDirectory))
	if _, err := fixture.run(append([]string{"--apply"}, args...)...); err != nil {
		t.Fatal(err)
	}
	fixture.write(filepath.Join(journal, recoveryManifest), "altered recovery record")
	if _, err := fixture.run(append([]string{"--purge"}, args...)...); err == nil || !strings.Contains(err.Error(), "recovery record differs") {
		t.Fatalf("purge accepted an altered recovery record: %v", err)
	}
	fixture.assertContents(filepath.Join(journal, "0001"), "approved")
}

func TestWorkCleanupPurgeRetainsEntireBatchWithRecentEntry(t *testing.T) {
	fixture := newCleanupPurgeFixture(t)
	if !fixture.supportsRecoveryTime() {
		t.Skip("retention boundary requires a filesystem with supported change time")
	}
	first, second := fixture.write("first.log", "first"), fixture.write("second.log", "second")
	old := time.Now().AddDate(-1, 0, 0)
	if err := os.Chtimes(second, old, old); err != nil {
		t.Fatal(err)
	}
	manifest, digest, journal := fixture.preview(first, second)
	// Model a partial apply and a later retry at the retention boundary.
	if err := os.MkdirAll(journal, 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	fixture.write(filepath.Join(journal, recoveryManifest), string(raw))
	savedFirst, savedSecond := filepath.Join(journal, "0001"), filepath.Join(journal, "0002")
	if err := os.Rename(first, savedFirst); err != nil {
		t.Fatal(err)
	}
	var stat unix.Stat_t
	if err := unix.Stat(savedFirst, &stat); err != nil {
		t.Fatal(err)
	}
	firstChanged := time.Unix(stat.Ctim.Sec, stat.Ctim.Nsec)
	time.Sleep(time.Until(firstChanged.Add(2 * time.Second)))
	if err := os.Rename(second, savedSecond); err != nil {
		t.Fatal(err)
	}
	if err := fixture.purgeAt(manifest, digest, firstChanged.Add(720*time.Hour+time.Second)); err == nil ||
		!strings.Contains(err.Error(), second) || !strings.Contains(err.Error(), "30 days") {
		t.Fatalf("partially aged batch did not reject the second entry: %v", err)
	}
	fixture.assertContents(savedFirst, "first")
	fixture.assertContents(savedSecond, "second")
}

func TestWorkCleanupPurgeVerifiesAndRetries(t *testing.T) {
	fixture := newCleanupPurgeFixture(t)
	if !fixture.supportsRecoveryTime() {
		t.Skip("successful purge requires a filesystem with supported change time")
	}
	first, second, third := fixture.write("first.log", "first"), fixture.write("second.log", "second"), fixture.write("third.log", "third")
	manifest, digest, journal := fixture.apply(first, second, third)
	savedFirst, savedSecond, savedThird := filepath.Join(journal, "0001"), filepath.Join(journal, "0002"), filepath.Join(journal, "0003")
	extra := fixture.write(filepath.Join(journal, "0004"), "outside approved entries")
	_, _, other := fixture.apply(fixture.write("unrelated.log", "another batch"))
	future := time.Now().AddDate(0, 0, 31)
	// Replacing an entry with a link must block even the first approved entry.
	moved := filepath.Join(journal, "saved-second")
	if err := os.Rename(savedSecond, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, savedSecond); err != nil {
		t.Fatal(err)
	}
	if err := fixture.purgeAt(manifest, digest, future); err == nil || !strings.Contains(err.Error(), second) {
		t.Fatalf("purge accepted a replaced recovery entry: %v", err)
	}
	fixture.assertContents(savedFirst, "first")
	fixture.assertContents(moved, "second")
	if err := os.Remove(savedSecond); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, savedSecond); err != nil {
		t.Fatal(err)
	}
	// Model a prior partial restore, a prior partial purge, and a new occupant
	// at a recovered file's original path.
	if err := os.Rename(savedFirst, first); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(savedSecond); err != nil {
		t.Fatal(err)
	}
	fixture.write(third, "new occupant")
	for range 2 {
		if err := fixture.purgeAt(manifest, digest, future); err != nil {
			t.Fatalf("could not purge or retry a partial batch: %v", err)
		}
	}
	fixture.assertMissing(savedFirst)
	fixture.assertMissing(savedSecond)
	fixture.assertMissing(savedThird)
	fixture.assertContents(first, "first")
	fixture.assertMissing(second)
	fixture.assertContents(third, "new occupant")
	fixture.assertContents(extra, "outside approved entries")
	fixture.assertContents(filepath.Join(other, "0001"), "another batch")
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	fixture.assertContents(filepath.Join(journal, recoveryManifest), string(raw))
}

func TestWorkCleanupPurgeRejectsInUseAndProtectedEntries(t *testing.T) {
	fixture := newCleanupPurgeFixture(t)
	if !fixture.supportsRecoveryTime() {
		t.Skip("protection checks require a filesystem with supported change time")
	}
	file := fixture.write("work.log", "recoverable")
	manifest, digest, journal := fixture.apply(file)
	saved := filepath.Join(journal, "0001")
	future := time.Now().AddDate(0, 0, 31)
	holder := exec.CommandContext(t.Context(), "/bin/sh", "-c", `exec 3<"$1"; printf 'ready\n'; read keep`, "holder", saved)
	input, err := holder.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	ready, err := holder.StdoutPipe()
	if err != nil || holder.Start() != nil {
		t.Fatal("could not start file holder", err)
	}
	defer func() { _ = input.Close(); _ = holder.Wait() }()
	if line, err := bufio.NewReader(ready).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("holder did not open file: %q %v", line, err)
	}
	if err := fixture.purgeAt(manifest, digest, future); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("purge accepted a recovery file that was open: %v", err)
	}
	_ = input.Close()
	if err := holder.Wait(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatal(err)
		}
	}
	if err := fixture.db.PutWorkFile(t.Context(), store.WorkItem{Origin: "file", ID: "protected", Outputs: []string{file}}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.purgeAt(manifest, digest, future); err == nil || !strings.Contains(err.Error(), "protected") {
		t.Fatalf("purge accepted a newly protected original path: %v", err)
	}
	fixture.assertContents(saved, "recoverable")
}

func TestWorkCleanupPurgeAllowsRemovedOrRecreatedOriginParent(t *testing.T) {
	fixture := newCleanupPurgeFixture(t)
	if !fixture.supportsRecoveryTime() {
		t.Skip("purge parent checks require a filesystem with supported change time")
	}
	removedDir := filepath.Join(fixture.root, "removed-dir")
	recreatedDir := filepath.Join(fixture.root, "recreated-dir")
	renamedDir := filepath.Join(fixture.root, "renamed-dir")
	for _, dir := range []string{removedDir, recreatedDir, renamedDir} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	fileA := fixture.write(filepath.Join(removedDir, "a.log"), "alpha")
	fileB := fixture.write(filepath.Join(recreatedDir, "b.log"), "beta")
	manifest, digest, journal := fixture.apply(fileA, fileB)
	if err := os.Remove(removedDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(recreatedDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(recreatedDir, 0700); err != nil {
		t.Fatal(err)
	}
	future := time.Now().AddDate(0, 0, 31)
	if err := fixture.purgeAt(manifest, digest, future); err != nil {
		t.Fatalf("purge rejected expired entries whose original parent was removed or recreated: %v", err)
	}
	fixture.assertMissing(filepath.Join(journal, "0001"))
	fixture.assertMissing(filepath.Join(journal, "0002"))

	// If the original parent directory itself is renamed and becomes a protected
	// work directory, purge must still block on the recorded parent identity.
	fileC := fixture.write(filepath.Join(renamedDir, "c.log"), "gamma")
	manifestC, digestC, journalC := fixture.apply(fileC)
	protectedDir := filepath.Join(fixture.root, "protected-work")
	if err := os.Rename(renamedDir, protectedDir); err != nil {
		t.Fatal(err)
	}
	report := fixture.write(filepath.Join(protectedDir, "工作记录.md"), "record")
	if err := fixture.db.PutWorkFile(t.Context(), store.WorkItem{Origin: "file", ID: "renamed-parent", Outputs: []string{report}}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.purgeAt(manifestC, digestC, future); err == nil || !strings.Contains(err.Error(), "protected") {
		t.Fatalf("purge accepted an entry whose renamed original parent is now protected: %v", err)
	}
	fixture.assertContents(filepath.Join(journalC, "0001"), "gamma")
}

type cleanupPurgeFixture struct {
	t                *testing.T
	top, root, state string
	cfg              string
	db               *local.WorkStore
}

func newCleanupPurgeFixture(t *testing.T) cleanupPurgeFixture {
	t.Helper()
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("process check requires lsof")
	}
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fixture := cleanupPurgeFixture{t: t, top: top, root: filepath.Join(top, "cleanup"), state: filepath.Join(top, "state"), cfg: filepath.Join(top, "work.toml")}
	if err := os.Mkdir(fixture.root, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := local.OpenWork(fixture.state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fixture.db = db
	fixture.write(fixture.cfg, fmt.Sprintf("[work]\nroots = [%q]\n", fixture.root))
	return fixture
}

func (f cleanupPurgeFixture) run(args ...string) (string, error) {
	return executeWorkCLI("", append([]string{"--config", f.cfg, "--state-dir", f.state, "work", "cleanup"}, args...)...)
}

func (f cleanupPurgeFixture) write(path, data string) string {
	f.t.Helper()
	if !filepath.IsAbs(path) {
		path = filepath.Join(f.root, path)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		f.t.Fatal(err)
	}
	return path
}

func (f cleanupPurgeFixture) preview(paths ...string) (manifest, digest, journal string) {
	f.t.Helper()
	raw, err := f.run(append([]string{"--root", f.root}, paths...)...)
	if err != nil {
		f.t.Fatal(err)
	}
	digest = fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))
	return f.write(filepath.Join(f.top, digest+".json"), raw), digest, filepath.Join(f.root, recoveryDirectory, digest)
}

func (f cleanupPurgeFixture) assertContents(path, want string) {
	f.t.Helper()
	if raw, err := os.ReadFile(path); err != nil || string(raw) != want {
		f.t.Fatalf("%q = %q, %v; want %q", path, raw, err, want)
	}
}

func (f cleanupPurgeFixture) apply(paths ...string) (manifest, digest, journal string) {
	f.t.Helper()
	manifest, digest, journal = f.preview(paths...)
	if _, err := f.run("--apply", "--manifest", manifest, "--approve", digest); err != nil {
		f.t.Fatal(err)
	}
	return manifest, digest, journal
}

func (f cleanupPurgeFixture) supportsRecoveryTime() bool {
	f.t.Helper()
	dir, err := os.Open(f.root)
	if err != nil {
		f.t.Fatal(err)
	}
	defer dir.Close()
	return cleanupRecoveryChangeTime(dir)
}

func (f cleanupPurgeFixture) purgeAt(manifest, digest string, at time.Time) error {
	f.t.Helper()
	plan, raw, err := readCleanupPlan(manifest, digest)
	if err != nil {
		f.t.Fatal(err)
	}
	_, err = executeCleanup(f.t.Context(), &options{config: f.cfg, state: f.state}, plan, raw, digest, cleanupPurge, at)
	return err
}

func (f cleanupPurgeFixture) assertMissing(path string) {
	f.t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		f.t.Fatalf("%q should be absent: %v", path, err)
	}
}
