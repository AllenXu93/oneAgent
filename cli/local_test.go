//go:build darwin || linux

package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/store"
)

const collectedSample = `{"type":"user","timestamp":"2024-01-01T10:00:00Z","cwd":"/work/app","message":{"content":"Fix the login bug"}}
{"type":"assistant","timestamp":"2024-01-01T10:00:05Z","cwd":"/work/app","message":{"model":"claude-haiku","stop_reason":"end_turn","content":[{"type":"text","text":"Fixed"}]}}
`

// A machine's own home, so the commands read nothing of the real one.
func withHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("ONEAGENT_DATABASE_URL", "")
	t.Setenv("ONEAGENT_MACHINE", "m")
	path := filepath.Join(home, ".claude", "projects", "p", "abc.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(collectedSample), 0600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestListAllShowsCollectedSessions(t *testing.T) {
	withHome(t)
	h := newHarness(t)
	out, code := h.cli("session", "list", "--all")
	if code != 0 || !strings.Contains(out, `"native_id":"abc"`) || !strings.Contains(out, `"status":"done"`) ||
		!strings.Contains(out, `"model":"claude-haiku"`) || !strings.Contains(out, `"cwd":"/work/app"`) {
		t.Fatalf("list --all: %d %s", code, out)
	}
	// The same pass collected it into <state>/oneagent.db, and a managed session joins it.
	if _, err := os.Stat(filepath.Join(h.state, "oneagent.db")); err != nil {
		t.Fatal(err)
	}
	started := h.run("hello")
	h.waitFor(started.ID, "done")
	if out, code = h.cli("session", "list", "--all"); code != 0 || !strings.Contains(out, started.ID) || !strings.Contains(out, `"native_id":"abc"`) {
		t.Fatalf("list --all with a managed session: %d %s", code, out)
	}
	if out, code = h.main("session", "list", "--all", "--remote"); code == 0 {
		t.Fatalf("--all with --remote accepted: %s", out)
	}
}

func TestShowAndReadByEngineAndNativeID(t *testing.T) {
	withHome(t)
	h := newHarness(t)
	out, code := h.cli("session", "show", "claude:abc")
	if code != 0 || !strings.Contains(out, `"title":"Fix the login bug"`) {
		t.Fatalf("show: %d %s", code, out)
	}
	out, code = h.cli("session", "read", "claude:abc")
	if code != 0 || !strings.Contains(out, `"text":"Fix the login bug"`) || !strings.Contains(out, `"text":"Fixed"`) || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("read: %d %s", code, out)
	}
	out, code = h.main("session", "read", "--chat", "--state-dir", h.state, "claude:abc")
	if code != 0 || !strings.Contains(out, "user  Fix the login bug") || !strings.Contains(out, "assistant  Fixed") {
		t.Fatalf("read --chat: %d %s", code, out)
	}
	if out, code = h.cli("session", "read", "claude:nope"); code == 0 {
		t.Fatalf("missing session read: %s", out)
	}
	if out, code = h.cli("session", "read", "nope:abc"); code == 0 {
		t.Fatalf("unknown engine read: %s", out)
	}
}

func TestSyncWithoutDatabaseStaysLocal(t *testing.T) {
	withHome(t)
	h := newHarness(t)
	out, code := h.main("sync", "--state-dir", h.state)
	if code != 0 || !strings.Contains(out, "已采集到本地库") {
		t.Fatalf("sync: %d %s", code, out)
	}
	// Collected already, so a reader finds it without another pass.
	if out, code = h.cli("session", "read", "claude:abc"); code != 0 || !strings.Contains(out, "Fixed") {
		t.Fatalf("read: %d %s", code, out)
	}
}

func TestSyncUploadsToTheDatabase(t *testing.T) {
	home := withHome(t)
	h := newHarness(t)
	db := memstore.New()
	useStore(t, db, "postgres://example/db")
	out, code := h.main("sync", "--state-dir", h.state)
	if code != 0 || !strings.Contains(out, "已采集并上传") {
		t.Fatalf("sync: %d %s", code, out)
	}
	got, _, err := db.ReadEvents(context.Background(), store.Ref{Machine: "m", Engine: "claude", NativeID: "abc"}, 0, 0)
	if err != nil || len(got) != 3 {
		t.Fatalf("uploaded events = %+v, %v", got, err)
	}
	// The daemon of an earlier version left a progress file, which is now removed.
	old := filepath.Join(h.state, "collect.json")
	if err = os.WriteFile(old, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if out, code = h.main("sync", "--state-dir", h.state); code != 0 {
		t.Fatalf("second sync: %s", out)
	}
	if _, err = os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("collect.json remains: %v", err)
	}
	_ = home
}

func TestCLIListRemote(t *testing.T) {
	withHome(t)
	h := newHarness(t)
	db := memstore.New()
	info := store.MachineInfo{
		CLIs:   []store.CLI{{CLI: "claude", Name: "Claude Code", Installed: true, Path: "/bin/claude", Version: "2.1"}},
		Models: map[string]engine.Catalog{"claude": {Source: "builtin", Models: []engine.Model{{ID: "haiku"}, {ID: "opus"}}}},
	}
	if err := db.WriteMachine(context.Background(), "far", info); err != nil {
		t.Fatal(err)
	}
	useStore(t, db, "postgres://example/db")
	out, code := h.main("cli", "list", "--remote", "--machine", "far")
	if code != 0 || !strings.Contains(out, "claude") || !strings.Contains(out, "2.1") || !strings.Contains(out, "2 (builtin)") {
		t.Fatalf("cli list --remote: %d %s", code, out)
	}
	out, code = h.main("cli", "list", "--remote", "--machine", "far", "--json")
	if code != 0 || !strings.Contains(out, `"id":"opus"`) {
		t.Fatalf("--json: %d %s", code, out)
	}
	if out, code = h.main("cli", "list", "--remote", "--machine", "nobody"); code == 0 || !strings.Contains(out, "没有机器") {
		t.Fatalf("unknown machine: %d %s", code, out)
	}
	if out, code = h.main("cli", "list", "--remote"); code == 0 {
		t.Fatalf("--remote without --machine: %s", out)
	}
}
