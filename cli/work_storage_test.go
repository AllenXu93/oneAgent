//go:build darwin || linux

package cli

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWorkStorageInventoryIsReadOnlyAndScoped(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for path, contents := range map[string]string{
		"project/.git/metadata-private-name":  "ignored-git",
		"project/main.go":                     "package main",
		"project/package.json":                "{}",
		"project/package-lock.json":           "{}",
		"project/node_modules/pkg/cache-data": "cachexxx",
		"project/.env.local":                  "ignored-credential",
		"project/private/hidden-private-name": "ignored-private",
		"archive/record.md":                   "retained",
		"archive/alternate.md":                "retained",
		"archive/same-size.md":                "xxxxxxxy",
	} {
		storageTestFile(t, filepath.Join(root, path), contents)
	}
	storageTestFile(t, filepath.Join(outside, "outside-private-name"), "ignored-outside")
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(root, "archive/record.md"), filepath.Join(root, "archive/hardlink.md")); err != nil {
		t.Fatal(err)
	}

	out, err := executeWorkCLI("", "work", "storage", "--json", root, filepath.Join(root, "project"))
	if err != nil {
		t.Fatalf("storage inventory: %v", err)
	}
	var report struct {
		Roots []struct {
			Path string `json:"path"`
		} `json:"roots"`
		Files           int  `json:"files"`
		LogicalBytes    int  `json:"logical_bytes"`
		HardlinkAliases int  `json:"hardlink_aliases"`
		ReadOnly        bool `json:"read_only"`
		Categories      map[string]struct {
			Files int `json:"files"`
		} `json:"categories"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("decode inventory: %v", err)
	}
	if len(report.Roots) != 1 || report.Roots[0].Path != root || report.Files != 7 || report.LogicalBytes != 48 ||
		report.HardlinkAliases != 1 || !report.ReadOnly {
		t.Fatalf("inventory did not apply scope, hardlink accounting, or read-only semantics: %+v", report)
	}
	for category, files := range map[string]int{"active_workspace": 3, "long_term": 3, "rebuildable_cache": 1} {
		if report.Categories[category].Files != files {
			t.Errorf("category %s count = %d, want %d", category, report.Categories[category].Files, files)
		}
	}
	for _, private := range []string{"metadata-private-name", "outside-private-name", ".env.local", "hidden-private-name", "ignored-", "sha256"} {
		if strings.Contains(out, private) {
			t.Errorf("read-only metadata output exposed %q", private)
		}
	}
	contents, err := os.ReadFile(filepath.Join(root, "project/node_modules/pkg/cache-data"))
	if err != nil || string(contents) != "cachexxx" {
		t.Fatalf("cache contents changed: %v", err)
	}
}

func storageTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWorkStorageVerifiesOnlyDistinctStableContent(t *testing.T) {
	root := t.TempDir()
	content := strings.Repeat("a", 1<<20)
	archive := filepath.Join(root, "archive")
	for name, bytes := range map[string]string{
		"one.zip": content, "two.zip": content, "same-size.zip": strings.Repeat("b", 1<<20),
		"multi.zip": content, ".env": content,
	} {
		path := filepath.Join(archive, name)
		storageTestFile(t, path, bytes)
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(archive, "multi.zip"), filepath.Join(archive, "multi-alias.zip")); err != nil {
		t.Fatal(err)
	}
	for _, verify := range []bool{false, true} {
		args := []string{"work", "storage", "--json", root}
		if verify {
			args = append(args, "--verify-duplicates")
		}
		out, err := executeWorkCLI("", args...)
		if err != nil {
			t.Fatalf("storage duplicates: %v", err)
		}
		var report storageReport
		if err := json.Unmarshal([]byte(out), &report); err != nil {
			t.Fatal(err)
		}
		if report.Duplicates.SizeGroups != 1 || report.HardlinkAliases != 1 {
			t.Fatalf("duplicate sample counts = %+v", report.Duplicates)
		}
		verified := 0
		for _, group := range report.Duplicates.Groups {
			if group.Status == "sha256_verified" {
				verified++
				if len(group.Paths) != 2 || filepath.Base(group.Paths[0]) != "one.zip" || filepath.Base(group.Paths[1]) != "two.zip" {
					t.Fatalf("verified group includes a non-matching or protected path: %+v", group)
				}
			}
		}
		if (!verify && verified != 0) || (verify && (verified != 1 || report.Duplicates.ProtectedFiles != 1)) {
			t.Fatalf("content verification (%t) = %+v", verify, report.Duplicates)
		}
		if strings.Contains(out, ".env") {
			t.Fatal("credentials path was reported")
		}
	}
}

func TestWorkStorageObservesExternalOpenFileAndWorkingDirectory(t *testing.T) {
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("lsof is unavailable")
	}
	root := t.TempDir()
	project := filepath.Join(root, "project")
	storageTestFile(t, filepath.Join(project, ".git"), "gitdir: elsewhere")
	storageTestFile(t, filepath.Join(project, "workspace.go"), "workspace source")
	archive := filepath.Join(root, "archive", "held.zip")
	storageTestFile(t, archive, "held")
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(project, old, old); err != nil {
		t.Fatal(err)
	}
	process := exec.Command("/bin/sh", "-c", "exec 3<\"$1\"; printf 'ready\\n'; read -r ignored", "storage-fixture", archive)
	process.Dir = project
	stdout, err := process.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := process.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		_ = process.Wait()
	}()
	if ready, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || ready != "ready\n" {
		t.Fatalf("fixture did not open its file: %v", err)
	}
	out, err := executeWorkCLI("", "work", "storage", "--json", root)
	if err != nil {
		t.Fatalf("storage activity: %v", err)
	}
	var report storageReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	if report.OpenFiles != 1 {
		t.Fatalf("observed %d open files, want 1", report.OpenFiles)
	}
	if usage := report.Categories["active_workspace"]; usage == nil || usage.Files != 1 {
		t.Fatalf("older checkout with a live process cwd was not flagged: %+v", report.Locations)
	}
}

func TestWorkStorageUsesScopedDefaultRootsAndProtectsGoDependencies(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	for path, contents := range map[string]string{
		"Documents/agent-work/runs/task/Cargo.toml":                 "old manifest",
		"Documents/agent-work/runs/task/Cargo.lock":                 "old lockfile",
		"Documents/agent-work/runs/task/target/past-build":          "archived result",
		"go/src/checkout/.git":                                      "gitdir: elsewhere",
		"go/src/checkout/source.go":                                 "source code",
		"go/pkg/mod/internal-example-module/local.bin":              "module",
		".gvm/pkgsets/go1.26/global/pkg/mod/other-module/local.bin": "another module",
		".codex/worktrees/shared-project/.git":                      "gitdir: elsewhere",
		".codex/worktrees/shared-project/source.go":                 "source code",
		".codex/sessions/dont-scan-name":                            "conversation",
		"Library/Caches/go-build/artifact":                          "rebuildable",
		"Downloads/dont-scan-name":                                  "personal download",
		"outside/dont-scan-name":                                    "outside scope",
	} {
		storageTestFile(t, filepath.Join(home, path), contents)
	}
	if err := os.Symlink(filepath.Join(home, "outside"), filepath.Join(home, ".gvm/pkgsets/symlink")); err != nil {
		t.Fatal(err)
	}
	out, err := executeWorkCLI("", "work", "storage", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var report storageReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	for category, count := range map[string]int{"active_workspace": 2, "dependency_cache": 2, "long_term": 3, "rebuildable_cache": 1} {
		if usage := report.Categories[category]; usage == nil || usage.Files != count {
			t.Errorf("%s = %+v, expected %d files", category, usage, count)
		}
	}
	for _, private := range []string{"internal-example-module", "other-module", "dont-scan-name", "symlink"} {
		if strings.Contains(out, private) {
			t.Errorf("inventory includes private path %q", private)
		}
	}
}

func TestWorkStorageExplicitClassificationsAndEntryLimit(t *testing.T) {
	root := t.TempDir()
	for path, contents := range map[string]string{
		"source/Cargo.toml":       "manifest",
		"source/Cargo.lock":       "lockfile",
		"source/target/generated": "built",
		"runs/task/result.txt":    "retained evidence",
	} {
		storageTestFile(t, filepath.Join(root, path), contents)
	}
	out, err := executeWorkCLI("", "work", "storage", "--json", filepath.Join(root, "source/target"), filepath.Join(root, "runs/task"))
	if err != nil {
		t.Fatal(err)
	}
	var report storageReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	if report.Files != 2 || report.Categories["rebuildable_cache"] == nil || report.Categories["long_term"] == nil {
		t.Fatalf("unexpected explicit-root classifications: %+v", report.Locations)
	}
	out, err = executeWorkCLI("", "work", "storage", "--json", "--max-entries", "1", root)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Roots) != 1 || !report.Roots[0].EntryLimitReached || report.Roots[0].EntriesInspected != 1 || report.Skipped["entry_limit_roots"] != 1 {
		t.Fatalf("inventory did not disclose partial scan: %s", out)
	}
}
