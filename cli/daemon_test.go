//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/postgres"
)

// These tests need a real Postgres, which CI provides. They reset the database.
func openTestStore(t *testing.T) (*postgres.Store, string) {
	t.Helper()
	url := os.Getenv("ONEAGENT_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("ONEAGENT_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	db, err := postgres.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err = postgres.ResetForTest(ctx, url); err != nil {
		t.Fatal(err)
	}
	if db, err = postgres.Open(ctx, url); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db, url
}

type machine struct {
	t    *testing.T
	d    *daemon
	root string
	cfg  config.Config
}

func newMachine(t *testing.T, db Backend, name string) *machine {
	t.Helper()
	base, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	var cfg config.Config
	cfg.Machine = name
	cfg.Collect.Dirs = map[string]string{"claude": filepath.Join(base, "claude"), "codex": filepath.Join(base, "codex"), "agy": filepath.Join(base, "agy")}
	cfg.Collect.ExcludeDirs = []string{"/private-work"}
	cfg.Remote.AcceptCommands = true
	root, err := stateDir(filepath.Join(base, "state"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := newDaemon(cfg, root, db, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return &machine{t: t, d: d, root: root, cfg: cfg}
}

func (m *machine) writeClaude(id, content string) string {
	m.t.Helper()
	path := filepath.Join(m.cfg.Collect.Dirs["claude"], "projects", "p", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		m.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		m.t.Fatal(err)
	}
	return path
}

func (m *machine) sync() {
	m.t.Helper()
	if err := m.d.syncOnce(context.Background()); err != nil {
		m.t.Fatal(err)
	}
}

func claudeLine(cwd, text string) string {
	return `{"type":"user","timestamp":"2024-01-01T10:00:00Z","cwd":"` + cwd + `","message":{"content":"` + text + `"}}` + "\n"
}

func eventTexts(t *testing.T, db *postgres.Store, ref store.Ref) []string {
	t.Helper()
	events, _, err := db.ReadEvents(context.Background(), ref, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	texts := make([]string, len(events))
	for i, event := range events {
		texts[i] = event.Text
	}
	return texts
}

func TestCollectFromTwoMachines(t *testing.T) {
	db, _ := openTestStore(t)
	ctx := context.Background()
	a, b := newMachine(t, db, "a"), newMachine(t, db, "b")
	a.writeClaude("s1", claudeLine("/work", "from a"))
	b.writeClaude("s1", claudeLine("/work", "from b"))
	a.writeClaude("hidden", claudeLine("/private-work/x", "secret"))
	a.writeClaude("nearby", claudeLine("/private-work-2", "not excluded"))
	a.sync()
	b.sync()

	sessions, err := db.ListSessions(ctx, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 3 {
		t.Fatalf("sessions = %+v", sessions)
	}
	refA := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
	refB := store.Ref{Machine: "b", Engine: "claude", NativeID: "s1"}
	if got := eventTexts(t, db, refA); len(got) != 1 || got[0] != "from a" {
		t.Fatalf("a = %v", got)
	}
	if got := eventTexts(t, db, refB); len(got) != 1 || got[0] != "from b" {
		t.Fatalf("b = %v", got)
	}
	if _, err = db.GetSession(ctx, store.Ref{Machine: "a", Engine: "claude", NativeID: "hidden"}); err == nil {
		t.Fatal("excluded session reached the database")
	}
	if online, err := db.Online(ctx, "a"); err != nil || !online {
		t.Fatalf("online = %v, %v", online, err)
	}
	if online, err := db.Online(ctx, "missing"); err != nil || online {
		t.Fatalf("online = %v, %v", online, err)
	}
}

func TestSyncIsIncrementalAndSurvivesRestart(t *testing.T) {
	db, _ := openTestStore(t)
	a := newMachine(t, db, "a")
	path := a.writeClaude("s1", claudeLine("/work", "one"))
	a.sync()
	ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString(claudeLine("/work", "two")); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	a.sync()
	a.sync()
	// A daemon restarted with an old offset rewrites events; they must not double.
	a.d.files["claude/s1"].Offset = 0
	a.d.files["claude/s1"].Size = 0
	a.sync()
	restarted, err := newDaemon(a.cfg, a.root, db, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if restarted.files["claude/s1"] == nil {
		t.Fatal("state was not saved")
	}
	if got := eventTexts(t, db, ref); strings.Join(got, ",") != "one,two" {
		t.Fatalf("events = %v", got)
	}
	// Cursors and tail read the same order.
	events, next, err := db.ReadEvents(context.Background(), ref, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Text != "two" {
		t.Fatalf("tail = %+v", events)
	}
	if events, _, err = db.ReadEvents(context.Background(), ref, next, 0); err != nil || len(events) != 0 {
		t.Fatalf("after cursor = %+v, %v", events, err)
	}
}

func TestReplacedFileAndNewExclusionClearRows(t *testing.T) {
	db, _ := openTestStore(t)
	a := newMachine(t, db, "a")
	a.writeClaude("s1", claudeLine("/work", "a much longer first version")+claudeLine("/work", "second line"))
	a.sync()
	ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
	a.writeClaude("s1", claudeLine("/work", "new"))
	a.sync()
	if got := eventTexts(t, db, ref); strings.Join(got, ",") != "new" {
		t.Fatalf("events = %v", got)
	}
	a.cfg.Collect.ExcludeDirs = []string{"/work"}
	a.d.cfg = a.cfg
	a.d.files["claude/s1"].Size = 0
	a.sync()
	if got := eventTexts(t, db, ref); len(got) != 0 {
		t.Fatalf("events = %v", got)
	}
	if _, err := db.GetSession(context.Background(), ref); err == nil {
		t.Fatal("session row remains")
	}
}

func TestDirtyTextIsStored(t *testing.T) {
	db, _ := openTestStore(t)
	a := newMachine(t, db, "a")
	a.writeClaude("s1", `{"type":"user","cwd":"/work","message":{"content":"nul\u0000here"}}`+"\n")
	a.sync()
	got := eventTexts(t, db, store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"})
	if len(got) != 1 || got[0] != "nulhere" {
		t.Fatalf("events = %q", got)
	}
}

// runRemote runs a CLI command while a daemon loop serves the commands it enqueues.
func runRemote(t *testing.T, m *machine, url string, args ...string) (string, int) {
	t.Helper()
	t.Setenv("ONEAGENT_DATABASE_URL", url)
	stop := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
				_ = m.d.commandsOnce(context.Background())
			}
		}
	}()
	defer func() {
		close(stop)
		<-finished
	}()
	var stdout, stderr bytes.Buffer
	code := Main(args, &stdout, &stderr)
	return stdout.String() + stderr.String(), code
}

func TestRunOnAnotherMachine(t *testing.T) {
	db, url := openTestStore(t)
	h := newHarness(t)
	// The daemon finds "claude" on PATH: remote commands cannot name a binary.
	t.Setenv("PATH", filepath.Dir(h.fake)+string(os.PathListSeparator)+os.Getenv("PATH"))
	m := newMachine(t, db, "b")
	m.sync()

	out, code := runRemote(t, m, url, "run", "--machine", "b", "--json", "--engine", "claude", "--cwd", filepath.Dir(h.fake), "--", "first")
	if code != 0 {
		t.Fatalf("run: %s", out)
	}
	var session Session
	if err := json.Unmarshal([]byte(out), &session); err != nil {
		t.Fatalf("output %q: %v", out, err)
	}
	waiter := &harness{t: t, state: m.root}
	waiter.waitFor(session.ID, statusDone)

	out, code = runRemote(t, m, url, "session", "send", "--machine", "b", "--json", session.ID, "second")
	if code != 0 || !strings.Contains(out, session.ID) {
		t.Fatalf("send: %s", out)
	}
	out, code = runRemote(t, m, url, "session", "stop", "--machine", "b", "--json", session.ID)
	if code != 0 || !strings.Contains(out, statusStopped) {
		t.Fatalf("stop: %s", out)
	}
	out, code = runRemote(t, m, url, "session", "stop", "--machine", "b", "--json", "not-a-valid-id")
	if code == 0 {
		t.Fatalf("bad id accepted: %s", out)
	}
	out, code = runRemote(t, m, url, "run", "--machine", "b", "--bin", "/bin/sh", "--engine", "claude", "--cwd", "/", "--", "x")
	if code == 0 {
		t.Fatalf("remote --bin accepted: %s", out)
	}
	out, code = runRemote(t, m, url, "session", "list", "--machine", "offline", "--remote", "--json")
	if code != 0 {
		t.Fatalf("list: %s", out)
	}
	out, code = runRemote(t, m, url, "run", "--machine", "offline", "--engine", "claude", "--cwd", "/", "--", "x")
	if code == 0 || !strings.Contains(out, "不在线") {
		t.Fatalf("offline: %s", out)
	}
}

func TestRemoteQueries(t *testing.T) {
	db, url := openTestStore(t)
	a := newMachine(t, db, "a")
	a.writeClaude("s1", claudeLine("/work", "hello"))
	a.sync()
	t.Setenv("ONEAGENT_DATABASE_URL", url)
	call := func(args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := Main(args, &stdout, &stderr); code != 0 {
			t.Fatalf("%v: %s", args, stderr.String())
		}
		return stdout.String()
	}
	if out := call("session", "list", "--remote", "--json"); !strings.Contains(out, `"address":"a:claude:s1"`) {
		t.Fatalf("list: %s", out)
	}
	if out := call("session", "show", "--remote", "--json", "a:claude:s1"); !strings.Contains(out, `"cwd":"/work"`) {
		t.Fatalf("show: %s", out)
	}
	if out := call("session", "read", "--remote", "--json", "a:claude:s1"); !strings.Contains(out, `"text":"hello"`) {
		t.Fatalf("read: %s", out)
	}
}

func TestParseRef(t *testing.T) {
	ref, err := store.ParseRef("host:1:codex:abc")
	if err != nil || ref.Machine != "host:1" || ref.Engine != "codex" || ref.NativeID != "abc" {
		t.Fatalf("ref = %+v, %v", ref, err)
	}
	for _, bad := range []string{"", "a:b", ":b:c", "a::c", "a:b:"} {
		if _, err = store.ParseRef(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}
