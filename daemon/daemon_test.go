//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// A worker started by a session manager is this test binary run again.
func TestMain(m *testing.M) {
	if len(os.Args) == 5 && os.Args[1] == "__worker" {
		err := session.ServeWorker(context.Background(), session.WorkerParams{StateDir: os.Args[3], ID: os.Args[4], Log: os.Stderr})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type machine struct {
	t     *testing.T
	db    store.Store
	d     *daemon
	state string
	cfg   config.Config
}

// newDaemon starts a daemon over the machine's state, like a restart.
func (m *machine) newDaemon() *daemon {
	m.t.Helper()
	sessions, err := session.NewManager(session.Options{StateDir: m.state, WorkerArgs: []string{"__worker"}, Config: m.cfg})
	if err != nil {
		m.t.Fatal(err)
	}
	d, err := newDaemon(Options{Config: m.cfg, StateDir: m.state, WorkerArgs: []string{"__worker"}, Sink: m.db, Log: io.Discard}, sessions)
	if err != nil {
		m.t.Fatal(err)
	}
	return d
}

func newMachine(t *testing.T, db store.Store, name string) *machine {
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
	state := filepath.Join(base, "state")
	m := &machine{t: t, db: db, state: state, cfg: cfg}
	m.d = m.newDaemon()
	return m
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

func eventTexts(t *testing.T, db store.Store, ref store.Ref) []string {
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
	storetest.Each(t, func(t *testing.T, db store.Store, _ string) { testCollectFromTwoMachines(t, db) })
}

func testCollectFromTwoMachines(t *testing.T, db store.Store) {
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
	storetest.Each(t, func(t *testing.T, db store.Store, _ string) { testSyncIsIncrementalAndSurvivesRestart(t, db) })
}

func testSyncIsIncrementalAndSurvivesRestart(t *testing.T, db store.Store) {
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
	restarted := a.newDaemon()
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
	storetest.Each(t, func(t *testing.T, db store.Store, _ string) { testReplacedFileAndNewExclusionClearRows(t, db) })
}

func testReplacedFileAndNewExclusionClearRows(t *testing.T, db store.Store) {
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

// Postgres rejects NUL in text, which is why the real store cleans it.
func TestDirtyTextIsStored(t *testing.T) {
	db, _ := storetest.Postgres(t)
	a := newMachine(t, db, "a")
	a.writeClaude("s1", `{"type":"user","cwd":"/work","message":{"content":"nul\u0000here"}}`+"\n")
	a.sync()
	got := eventTexts(t, db, store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"})
	if len(got) != 1 || got[0] != "nulhere" {
		t.Fatalf("events = %q", got)
	}
}

// Commands from other machines run through the session manager, and the daemon does
// not execute its own binary.
func TestRemoteCommands(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, _ string) {
		fake := filepath.Join(t.TempDir(), "claude")
		if err := os.WriteFile(fake, []byte(fakecli.Claude), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FAKE_ARGS", filepath.Join(t.TempDir(), "args"))
		// The daemon finds "claude" on PATH: remote commands cannot name a binary.
		t.Setenv("PATH", filepath.Dir(fake)+string(os.PathListSeparator)+os.Getenv("PATH"))
		m := newMachine(t, db, "b")
		m.sync()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		stop := make(chan struct{})
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			for {
				select {
				case <-stop:
					return
				case <-time.After(20 * time.Millisecond):
					_ = m.d.commandsOnce(context.Background())
				}
			}
		}()
		defer func() {
			close(stop)
			<-finished
		}()
		dispatch := func(command store.Command) (string, error) { return fleet.Dispatch(ctx, db, "b", command) }

		out, err := dispatch(store.Command{Kind: "run", Engine: "claude", CWD: filepath.Dir(fake), Prompt: "first"})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		var started session.Session
		if err = json.Unmarshal([]byte(out), &started); err != nil {
			t.Fatalf("output %q: %v", out, err)
		}
		if started.Machine != "b" {
			t.Fatalf("machine = %q", started.Machine)
		}
		for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			got, err := m.d.sessions.Get(ctx, started.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status == session.StatusDone {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("never done: %+v", got)
			}
		}
		if out, err = dispatch(store.Command{Kind: "send", ID: started.ID, Text: "second"}); err != nil || !strings.Contains(out, started.ID) {
			t.Fatalf("send: %s %v", out, err)
		}
		if got, err := m.d.sessions.Get(ctx, started.ID); err != nil || got.Model != "" {
			t.Fatalf("before the switch: %+v %v", got, err)
		}
		if out, err = dispatch(store.Command{Kind: "send", ID: started.ID, Text: "third", Model: "haiku", Effort: "high"}); err != nil || !strings.Contains(out, started.ID) {
			t.Fatalf("send with switch: %s %v", out, err)
		}
		if got, err := m.d.sessions.Get(ctx, started.ID); err != nil || got.Model != "haiku" || got.Effort != "high" {
			t.Fatalf("after the switch: %+v %v", got, err)
		}
		if out, err = dispatch(store.Command{Kind: "compact", ID: started.ID}); err != nil || !strings.Contains(out, started.ID) {
			t.Fatalf("compact: %s %v", out, err)
		}
		if out, err = dispatch(store.Command{Kind: "stop", ID: started.ID}); err != nil || !strings.Contains(out, session.StatusStopped) {
			t.Fatalf("stop: %s %v", out, err)
		}
		if out, err = dispatch(store.Command{Kind: "stop", ID: "not-a-valid-id"}); err == nil {
			t.Fatalf("bad id accepted: %s", out)
		}
		if out, err = dispatch(store.Command{Kind: "run", Engine: "claude", Prompt: "x"}); err == nil || !strings.Contains(err.Error(), "--cwd") {
			t.Fatalf("run without cwd: %s %v", out, err)
		}
		if out, err = dispatch(store.Command{Kind: "exec"}); err == nil {
			t.Fatalf("unknown command accepted: %s", out)
		}
		_, err = fleet.Dispatch(ctx, db, "offline", store.Command{Kind: "run", Engine: "claude", CWD: "/", Prompt: "x"})
		if !errors.Is(err, fleet.ErrOffline) || !strings.Contains(err.Error(), "不在线") {
			t.Fatalf("offline: %v", err)
		}
	})
}

// The daemon uploads the state the driver read, and the listing turns it into a status
// using the file's age.
func TestCollectedStatusReachesTheListing(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, _ string) {
		a := newMachine(t, db, "a")
		const asking = `{"type":"assistant","timestamp":"2024-01-01T10:00:01Z","cwd":"/work","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"q","name":"AskUserQuestion","input":{}}]}}` + "\n"
		const finished = `{"type":"assistant","timestamp":"2024-01-01T10:00:01Z","cwd":"/work","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}` + "\n"
		const running = `{"type":"user","timestamp":"2024-01-01T10:00:01Z","cwd":"/work","message":{"content":"go"}}` + "\n"
		a.writeClaude("asking", asking)
		a.writeClaude("finished", finished)
		fresh := a.writeClaude("fresh", running)
		stale := a.writeClaude("stale", running)
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(stale, old, old); err != nil {
			t.Fatal(err)
		}
		_ = fresh
		a.sync()
		want := map[string]string{"asking": "waiting", "finished": "done", "fresh": "working", "stale": "interrupted"}
		for id, status := range want {
			got, err := db.GetSession(context.Background(), store.Ref{Machine: "a", Engine: "claude", NativeID: id})
			if err != nil || got.Status != status {
				t.Errorf("%s: status %q, want %q (%v)", id, got.Status, status, err)
			}
		}
	})
}
