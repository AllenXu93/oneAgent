//go:build darwin || linux

package cli

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestWorkCleanupApprovalRecheckAndRestore(t *testing.T) {
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("process check requires lsof")
	}
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, state := filepath.Join(top, "cleanup"), filepath.Join(top, "state")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := local.OpenWork(state)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := filepath.Join(top, "work.toml")
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(cfg, fmt.Sprintf("[work]\nroots = [%q]\n", root))
	cli := func(args ...string) (string, error) {
		t.Helper()
		return executeWorkCLI("", append([]string{"--config", cfg, "--state-dir", state, "work", "cleanup"}, args...)...)
	}
	itemDir := filepath.Join(root, "active")
	if err := os.Mkdir(itemDir, 0700); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(itemDir, "工作记录.md")
	related := filepath.Join(itemDir, "active-build.log")
	write(report, "record")
	write(related, "related")
	if err := db.PutWorkFile(t.Context(), store.WorkItem{Origin: "file", ID: "active", Outputs: []string{report}}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "scratch.log")
	write(file, "original")
	outside := filepath.Join(top, "outside.log")
	write(outside, "outside")
	link := filepath.Join(root, "outside-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{related, outside, link} {
		if _, err := cli("--dry-run", "--root", root, path); err == nil {
			t.Fatalf("preview accepted %q", path)
		}
	}
	if out, err := cli("--dry-run"); err != nil || !strings.Contains(out, "\"entries\": []") {
		t.Fatalf("default preview %q %v", out, err)
	}
	manifest := filepath.Join(top, "approved.json")
	preview := func() string {
		t.Helper()
		raw, err := cli("--dry-run", "--root", root, file)
		var plan cleanupPlan
		if err != nil || json.Unmarshal([]byte(raw), &plan) != nil || len(plan.Entries) != 1 || plan.Entries[0].Path != file {
			t.Fatalf("preview %q %v", raw, err)
		}
		write(manifest, raw)
		return fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))
	}
	assertOriginal := func(want string) {
		t.Helper()
		if data, err := os.ReadFile(file); err != nil || string(data) != want {
			t.Fatalf("original = %q, %v", data, err)
		}
	}
	digest := preview()
	assertOriginal("original")
	if _, err := cli("--apply"); err == nil {
		t.Fatal("apply accepted without approval")
	}
	if _, err := cli("--apply", "--manifest", manifest, "--approve", strings.Repeat("a", 64)); err == nil {
		t.Fatal("apply accepted a mismatched approval")
	}
	write(file, "changed")
	if _, err := cli("--apply", "--manifest", manifest, "--approve", digest); err == nil {
		t.Fatal("apply moved a changed file")
	}
	assertOriginal("changed")
	digest = preview()
	args := []string{"--manifest", manifest, "--approve", digest}
	holder := exec.CommandContext(t.Context(), "/bin/sh", "-c", "exec 3<\"$1\"; printf 'ready\\n'; read keep", "holder", file)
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
	if _, err := cli(append([]string{"--apply"}, args...)...); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("apply accepted a file opened after approval: %v", err)
	}
	_ = input.Close()
	if err := holder.Wait(); err != nil {
		// The shell read reaches EOF when the pipe is closed.
		if _, ok := err.(*exec.ExitError); !ok {
			t.Fatal(err)
		}
	}
	assertOriginal("changed")
	if _, err := cli(append([]string{"--apply"}, args...)...); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatalf("file still present at original path: %v", err)
	}
	journal := filepath.Join(root, recoveryDirectory, digest)
	approved, err := os.ReadFile(manifest)
	if read, journalErr := os.ReadFile(filepath.Join(journal, recoveryManifest)); err != nil || journalErr != nil || string(read) != string(approved) {
		t.Fatalf("journal mismatched: %v %v", err, journalErr)
	}
	write(file, "new occupant")
	if _, err := cli(append([]string{"--restore"}, args...)...); err == nil {
		t.Fatal("restore would overwrite a new occupant")
	}
	assertOriginal("new occupant")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, err := cli(append([]string{"--restore"}, args...)...); err != nil {
		t.Fatal(err)
	}
	assertOriginal("changed")
	if _, err := os.Stat(filepath.Join(journal, recoveryManifest)); err != nil {
		t.Fatal("restore lost original-path evidence", err)
	}
	// Model a process that stopped after moving only file 1.
	first, second := filepath.Join(root, "part-one.txt"), filepath.Join(root, "part-two.txt")
	write(first, "recover this")
	write(second, "old second")
	raw, err := cli("--dry-run", "--root", root, first, second)
	if err != nil {
		t.Fatal(err)
	}
	partialDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))
	partial := filepath.Join(root, recoveryDirectory, partialDigest)
	if err := os.Mkdir(partial, 0700); err != nil {
		t.Fatal(err)
	}
	savedManifest := filepath.Join(partial, recoveryManifest)
	write(savedManifest, raw)
	if err := os.Rename(first, filepath.Join(partial, "0001")); err != nil {
		t.Fatal(err)
	}
	write(second, "independent new content")
	for range 2 {
		if _, err := cli("--restore", "--manifest", savedManifest, "--approve", partialDigest); err != nil {
			t.Fatalf("could not restore a partial batch: %v", err)
		}
	}
	for path, want := range map[string]string{first: "recover this", second: "independent new content"} {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("%q = %q, %v; want %q", path, data, err, want)
		}
	}

}
