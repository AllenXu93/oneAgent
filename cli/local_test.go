//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/daemon"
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

// The plain list shows managed and collected sessions together, newest first, with the
// name, status and engine up front.
func TestListShowsBothSources(t *testing.T) {
	withHome(t)
	h := newHarness(t)
	started := h.run("hello")
	h.waitFor(started.ID, "completed")

	run := func(args ...string) (string, int) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := Main(append(args, "--state-dir", h.state), &stdout, &stderr)
		return stdout.String() + stderr.String(), code
	}
	out, code := run("session", "list")
	if code != 0 {
		t.Fatalf("list: %s", out)
	}
	header := strings.Fields(strings.Split(out, "\n")[0])
	if len(header) < 3 || header[0] != "NAME" || header[1] != "STATUS" || header[2] != "ENGINE" {
		t.Fatalf("header = %v", header)
	}
	// Both sessions have finished, so the bare list leaves them out and says how to see them.
	if strings.Contains(out, "Fix the login bug") || strings.Contains(out, started.ID) || !strings.Contains(out, "use --all") {
		t.Fatalf("list = %s", out)
	}
	if out, code = run("session", "list", "--all"); code != 0 || !strings.Contains(out, "Fix the login bug") || !strings.Contains(out, started.ID) {
		t.Fatalf("list --all = %s", out)
	}
	if out, code = run("session", "list", "--managed", "--all"); code != 0 || !strings.Contains(out, started.ID) || strings.Contains(out, "Fix the login bug") {
		t.Fatalf("list --managed --all = %s", out)
	}
	if out, code = run("session", "list", "--limit", "0"); code == 0 {
		t.Fatalf("--limit 0 accepted: %s", out)
	}
}

func TestListAllShowsCollectedSessions(t *testing.T) {
	withHome(t)
	h := newHarness(t)
	out, code := h.cli("session", "list", "--all")
	if code != 0 || !strings.Contains(out, `"native_id":"abc"`) || !strings.Contains(out, `"status":"completed"`) ||
		!strings.Contains(out, `"model":"claude-haiku"`) || !strings.Contains(out, `"cwd":"/work/app"`) {
		t.Fatalf("list --all: %d %s", code, out)
	}
	// The same pass collected it into <state>/oneagent.db, and a managed session joins it.
	if _, err := os.Stat(filepath.Join(h.state, "oneagent.db")); err != nil {
		t.Fatal(err)
	}
	started := h.run("hello")
	h.waitFor(started.ID, "completed")
	if out, code = h.cli("session", "list", "--all"); code != 0 || !strings.Contains(out, started.ID) || !strings.Contains(out, `"native_id":"abc"`) {
		t.Fatalf("list --all with a managed session: %d %s", code, out)
	}
}

// Archive hides a session from both the plain and the all-status lists; --archived
// shows it again, and unarchive puts it back.
func TestArchiveAndUnarchive(t *testing.T) {
	withHome(t)
	h := newHarness(t)
	started := h.run("hello")
	h.waitFor(started.ID, "completed")

	put := func(args ...string) string {
		t.Helper()
		out, code := h.cli(args...)
		if code != 0 {
			t.Fatalf("%v: %s", args, out)
		}
		return out
	}
	if out := put("session", "archive", started.ID); !strings.Contains(out, `"archived":true`) {
		t.Fatalf("archive: %s", out)
	}
	if out := put("session", "list", "--all"); strings.Contains(out, started.ID) {
		t.Fatalf("archived session listed: %s", out)
	}
	if out := put("session", "list", "--archived"); !strings.Contains(out, started.ID) {
		t.Fatalf("list --archived: %s", out)
	}
	if out := put("session", "unarchive", started.ID); strings.Contains(out, `"archived":true`) {
		t.Fatalf("unarchive: %s", out)
	}
	if out := put("session", "list", "--all"); !strings.Contains(out, started.ID) {
		t.Fatalf("unarchived session missing: %s", out)
	}

	// The same by native ID, for a session oneagent did not start.
	if out := put("session", "archive", "claude:abc"); !strings.Contains(out, `"archived":true`) {
		t.Fatalf("archive collected: %s", out)
	}
	if out := put("session", "list", "--all"); strings.Contains(out, `"native_id":"abc"`) {
		t.Fatalf("archived collected session listed: %s", out)
	}
	if out := put("session", "list", "--archived"); !strings.Contains(out, `"native_id":"abc"`) {
		t.Fatalf("list --archived collected: %s", out)
	}
	put("session", "unarchive", "claude:abc")
	if out := put("session", "list", "--all"); !strings.Contains(out, `"native_id":"abc"`) {
		t.Fatalf("collected session not restored: %s", out)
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
	if code != 0 || !strings.Contains(out, `"text":"Fix the login bug"`) || !strings.Contains(out, `"text":"Fixed"`) || !strings.Contains(out, `"status":"completed"`) {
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
	if code != 0 || !strings.Contains(out, "collected into the local database") {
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
	if code != 0 || !strings.Contains(out, "collected and uploaded") {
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
	if out, code = h.main("cli", "list", "--remote", "--machine", "nobody"); code == 0 || !strings.Contains(out, "no information for machine") {
		t.Fatalf("unknown machine: %d %s", code, out)
	}
	if out, code = h.main("cli", "list", "--remote"); code == 0 {
		t.Fatalf("--remote without --machine: %s", out)
	}
}

// list and search narrow by directory tree and engine, over what oneagent runs and
// what it collected.
func TestListFiltersAndSearch(t *testing.T) {
	withHome(t)
	h := newHarness(t)
	started := h.run("hello")
	h.waitFor(started.ID, "completed")

	out, code := h.cli("session", "list", "--all", "--cwd", "/work")
	if code != 0 || !strings.Contains(out, `"native_id":"abc"`) || strings.Contains(out, started.ID) {
		t.Fatalf("list --cwd: %d %s", code, out)
	}
	out, code = h.cli("session", "list", "--all", "--engine", "codex")
	if code != 0 || strings.Contains(out, `"native_id":"abc"`) || strings.Contains(out, started.ID) {
		t.Fatalf("list --engine codex: %d %s", code, out)
	}
	out, code = h.cli("session", "list", "--all", "--engine", "claude")
	if code != 0 || !strings.Contains(out, `"native_id":"abc"`) || !strings.Contains(out, started.ID) {
		t.Fatalf("list --engine claude: %d %s", code, out)
	}

	out, code = h.cli("session", "search", "login")
	if code != 0 || !strings.Contains(out, `"native_id":"abc"`) || strings.Contains(out, started.ID) {
		t.Fatalf("search login: %d %s", code, out)
	}
	out, code = h.cli("session", "search", "hello")
	if code != 0 || !strings.Contains(out, started.ID) || strings.Contains(out, `"native_id":"abc"`) {
		t.Fatalf("search hello: %d %s", code, out)
	}
	out, code = h.cli("session", "search", "--engine", "codex", "login")
	if code != 0 || strings.Contains(out, `"native_id":"abc"`) {
		t.Fatalf("search --engine: %d %s", code, out)
	}
	out, code = h.cli("session", "search", "--engine", "claude", "login")
	if code != 0 || !strings.Contains(out, `"native_id":"abc"`) {
		t.Fatalf("search --engine claude: %d %s", code, out)
	}
	out, code = h.cli("session", "search", "--cwd", "/work", "hello")
	if code != 0 || strings.Contains(out, started.ID) {
		t.Fatalf("search --cwd: %d %s", code, out)
	}
	if out, code = h.main("session", "list", "--state-dir", h.state, "--engine", "nope"); code == 0 {
		t.Fatalf("list --engine nope accepted: %s", out)
	}
	if out, code = h.main("session", "search", "--state-dir", h.state); code == 0 {
		t.Fatalf("search without a query accepted: %s", out)
	}
	if out, code = h.main("session", "search", "--state-dir", h.state, "--limit", "0", "x"); code == 0 {
		t.Fatalf("search --limit 0 accepted: %s", out)
	}
}

// A native follow uses the cursor from CLI read and gets the next collected
// message through the daemon socket, without creating a managed worker.
func TestNativeFollowUsesReadCursor(t *testing.T) {
	home := withHome(t)
	h := newHarness(t)
	out, code := h.cli("session", "read", "claude:abc")
	var page store.Transcript
	if err := json.Unmarshal([]byte(out), &page); code != 0 || err != nil {
		t.Fatalf("read = %d %s (%v)", code, out, err)
	}
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	client, err := daemon.ConnectConversations(ctx, daemon.Options{Config: cfg, StateDir: h.state}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	done := errors.New("received native continuation")
	appended := false
	err = client.Follow(ctx, daemon.ConversationFollow{
		ConversationRead: daemon.ConversationRead{ID: "claude:abc", After: page.Next, Raw: true},
	}, func(update daemon.ConversationUpdate) error {
		if !appended {
			if len(update.Events) != 0 || update.Done {
				t.Fatalf("native stream replayed or closed: %+v", update)
			}
			appended = true
			path := filepath.Join(home, ".claude", "projects", "p", "abc.jsonl")
			data := collectedSample + fmt.Sprintf(`{"type":"user","timestamp":%q,"cwd":"/work/app","message":{"content":"native continuation"}}`, time.Now().UTC().Format(time.RFC3339Nano)) + "\n"
			return os.WriteFile(path, []byte(data), 0600)
		}
		// A collected write can be published as a status change before its
		// events are committed, so an empty update may arrive first. It is a
		// valid push of the new state; wait for the one that carries the line.
		if len(update.Events) == 0 && !update.Done {
			return nil
		}
		if len(update.Events) != 1 || update.Events[0].Text != "native continuation" || update.Next <= page.Next {
			t.Fatalf("native continuation: %+v", update)
		}
		return done
	})
	if !errors.Is(err, done) {
		t.Fatal(err)
	}
}
