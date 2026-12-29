//go:build darwin || linux

package cli

import (
	"encoding/json"
	"testing"

	"github.com/AllenXu93/oneAgent/memory"
)

func TestMemoryCommands(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	run := func(args ...string) memory.Book {
		t.Helper()
		out, code := h.cli(append([]string{"memory", "--cwd", dir}, args...)...)
		var b memory.Book
		if code != 0 || json.Unmarshal([]byte(out), &b) != nil || b.Project == "" {
			t.Fatalf("%v: %s", args, out)
		}
		return b
	}
	if run("status").Enabled {
		t.Fatal("default on")
	}
	run("set", "answer", "短回复", "--pin")
	if len(run("recall", "anything").Notes) > 0 {
		t.Fatal("recalled before enable")
	}
	if !run("enable").Enabled || len(run("recall", "anything").Notes) != 1 {
		t.Fatal("missing pin")
	}
	if run("disable").Enabled || len(run("search", "回复").Notes) != 1 {
		t.Fatal("lost note")
	}
	run("forget", "answer")
	if len(run("list").Notes) > 0 {
		t.Fatal("forget failed")
	}
}

func TestMemoryAutoCommands(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	run := func(args ...string) memory.Book {
		t.Helper()
		out, code := h.cli(append([]string{"memory", "--cwd", dir}, args...)...)
		var b memory.Book
		if code != 0 || json.Unmarshal([]byte(out), &b) != nil {
			t.Fatalf("%v: %s", args, out)
		}
		return b
	}
	run("enable")
	if run("auto", "on").AutoSince.IsZero() {
		t.Fatal("not enabled")
	}
	run("drain")
	if run("tidy").LastTidy.IsZero() {
		t.Fatal("did not tidy")
	}
	if b := run("auto", "off"); !b.Enabled || !b.AutoSince.IsZero() {
		t.Fatal(b)
	}
}

func TestMemorySkillTool(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	_, err := memory.Manage(t.Context(), h.state, memory.Action{Kind: "configure", Project: dir, Enabled: true, Policy: memory.Policy{InjectSkill: true, Recall: true, At: "03:00"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_PROJECT_DIR", dir)
	t.Setenv("ONEAGENT_SESSION_ID", "session_source")
	t.Setenv("ONEAGENT_TURN_ID", "turn_source")
	if out, code := h.cli("memory", "--cwd", dir, "learn", "--", "theme", "使用绿色主题"); code != 0 {
		t.Fatal(out)
	}
	out, code := h.cli("memory", "--cwd", dir, "search", "--", "主题")
	var b memory.Book
	if code != 0 || json.Unmarshal([]byte(out), &b) != nil || len(b.Notes) != 1 || b.Notes[0].SourceSession != "session_source" || b.Notes[0].SourceTurn != "turn_source" {
		t.Fatal(out)
	}
}
