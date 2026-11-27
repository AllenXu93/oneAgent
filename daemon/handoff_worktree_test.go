//go:build darwin || linux

package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
)

func TestDetectSessionWorktreeFindsExternalWorktreeFromEvents(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		out, err := exec.Command(git, append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("-c", "user.email=t@e.com", "-c", "user.name=t", "commit", "--allow-empty", "-m", "init")
	wtPath := filepath.Join(t.TempDir(), "litellm-skip-disabled-stream-usage")
	runGit("worktree", "add", "-b", "fix/skip-disabled-stream-usage", wtPath)

	shim := t.TempDir()
	statusCalls := filepath.Join(shim, "status-calls")
	if err := os.WriteFile(filepath.Join(shim, "git"), []byte(`#!/bin/sh
for arg do
    if [ "$arg" = status ]; then echo status >> "$TEST_GIT_STATUS_CALLS"; fi
done
exec "$TEST_REAL_GIT" "$@"
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_REAL_GIT", git)
	t.Setenv("TEST_GIT_STATUS_CALLS", statusCalls)
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))

	events := []engine.Event{
		{Type: engine.TypeUser, Text: "请修复一下"},
		{Type: engine.TypeToolUse, Tool: "shell", Command: "git -C " + wtPath + " status"},
		{Type: engine.TypeAssistant, Text: "已在 fix/skip-disabled-stream-usage 分支修改完成"},
	}
	branch, path := detectSessionWorktree(repo, events)
	if branch != "fix/skip-disabled-stream-usage" || filepath.Base(path) != "litellm-skip-disabled-stream-usage" {
		t.Fatalf("detectSessionWorktree = (%q, %q), want fix/skip-disabled-stream-usage", branch, path)
	}
	if _, err := os.Stat(statusCalls); !os.IsNotExist(err) {
		t.Fatalf("worktree detection checked Git file status: %v", err)
	}
}
