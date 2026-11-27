package engine

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestClaudeArgsIncludesAdditionalDirs(t *testing.T) {
	args := claudeArgs(Request{
		CWD:            "/repo/a",
		AdditionalDirs: []string{"/repo/b", "  ", "/repo/c"},
	})
	idxB := slices.Index(args, "/repo/b")
	idxC := slices.Index(args, "/repo/c")
	if idxB <= 0 || args[idxB-1] != "--add-dir" {
		t.Fatalf("missing --add-dir /repo/b in %v", args)
	}
	if idxC <= 0 || args[idxC-1] != "--add-dir" {
		t.Fatalf("missing --add-dir /repo/c in %v", args)
	}
}

func TestAgyWorkspaceArgsIncludesAdditionalDirsAndRules(t *testing.T) {
	turnDir := t.TempDir()
	// Without rules, additional dirs are still passed.
	args, err := agyWorkspaceArgs(Request{
		AdditionalDirs: []string{"/repo/b"},
	}, []string{"acp"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(args, []string{"acp", "--add-dir", "/repo/b"}) {
		t.Fatalf("args without rules = %v", args)
	}

	// With rules, both additional dirs and workspace-rules dir are passed.
	args, err = agyWorkspaceArgs(Request{
		Dir:            turnDir,
		WorkspaceRules: "rule text",
		AdditionalDirs: []string{"/repo/b", "/repo/c"},
	}, []string{"acp"})
	if err != nil {
		t.Fatal(err)
	}
	rulesDir := filepath.Join(turnDir, "workspace-rules")
	want := []string{"acp", "--add-dir", "/repo/b", "--add-dir", "/repo/c", "--add-dir", rulesDir}
	if !slices.Equal(args, want) {
		t.Fatalf("args with rules = %v, want %v", args, want)
	}
	if _, err := os.Stat(filepath.Join(rulesDir, "AGENTS.md")); err != nil {
		t.Fatalf("expected AGENTS.md in %s: %v", rulesDir, err)
	}
}

func TestAgyUserTextStripsInjectedTaskContext(t *testing.T) {
	raw := "<USER_REQUEST><oneagent-task-context>\n[oneAgent Task Group]\ntask_root: mac:codex:1\n</oneagent-task-context>\n\n确认了两处边界问题</USER_REQUEST><ADDITIONAL_METADATA>cwd: /repo</ADDITIONAL_METADATA>"
	if got := agyUserText(raw); got != "确认了两处边界问题" {
		t.Fatalf("agyUserText = %q, want %q", got, "确认了两处边界问题")
	}
	if got := StripTaskContext("<oneagent-task-context>\nfoo\n</oneagent-task-context>\n\nhello"); got != "hello" {
		t.Fatalf("StripTaskContext = %q, want %q", got, "hello")
	}
}
