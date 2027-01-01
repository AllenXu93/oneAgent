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
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/pkg/collect"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// A worker started by a session manager is this test binary run again.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "app-server" {
		fakecli.Codex()
		return
	}
	session.ServeWorkerIfRequested()
	os.Exit(m.Run())
}

type machine struct {
	t     *testing.T
	sink  store.Sink // nil: local only
	d     *daemon
	state string
	cfg   config.Config
}

// newDaemon starts a daemon over the machine's state, like a restart.
func (m *machine) newDaemon() *daemon {
	m.t.Helper()
	sessions, err := session.NewManager(session.Options{StateDir: m.state, Config: m.cfg})
	if err != nil {
		m.t.Fatal(err)
	}
	db, err := local.Open(sessions.Root(), m.cfg.Machine)
	if err != nil {
		m.t.Fatal(err)
	}
	m.t.Cleanup(db.Close)
	opts := Options{Config: m.cfg, StateDir: m.state, Log: io.Discard}
	if m.sink != nil {
		opts.Open = func(context.Context) (store.Sink, error) { return keepOpen{m.sink}, nil }
		if f, ok := m.sink.(*flaky); ok {
			opts.Open = f.open
		}
	}
	d := newDaemon(opts, sessions, db)
	d.retryMin, d.retryMax = 0, 0
	return d
}

// keepOpen lets a test sink outlive the daemon, which closes the Sink it opened.
type keepOpen struct{ store.Sink }

func (keepOpen) Close() {}

// Claim and Finish are the CommandSource of the sink that is wrapped, if it has one.
func (k keepOpen) Claim(ctx context.Context, machine string) (int64, []byte, error) {
	return k.Sink.(store.CommandSource).Claim(ctx, machine)
}

func (k keepOpen) Finish(ctx context.Context, id int64, output, failure string) error {
	return k.Sink.(store.CommandSource).Finish(ctx, id, output, failure)
}

func newMachine(t *testing.T, sink store.Sink, name string) *machine {
	t.Helper()
	base, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	var cfg config.Config
	cfg.Machine = name
	cfg.Collect.Dirs = map[string]string{}
	for _, id := range engine.IDs() {
		cfg.Collect.Dirs[id] = filepath.Join(base, id)
	}
	cfg.Collect.ExcludeDirs = []string{"/private-work"}
	cfg.Remote.AcceptCommands = sink != nil
	state := filepath.Join(base, "state")
	m := &machine{t: t, sink: sink, state: state, cfg: cfg}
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

func appendTo(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
}

// sync is one collection pass and one upload pass.
func (m *machine) sync() {
	m.t.Helper()
	ctx := context.Background()
	if err := m.d.collect(ctx); err != nil {
		m.t.Fatal(err)
	}
	if m.sink != nil {
		if err := m.d.upload(ctx); err != nil {
			m.t.Fatal(err)
		}
	}
}

func claudeLine(cwd, text string) string {
	return `{"type":"user","timestamp":"2024-01-01T10:00:00Z","cwd":"` + cwd + `","message":{"content":"` + text + `"}}` + "\n"
}

func eventTexts(t *testing.T, db store.Reader, ref store.Ref) []string {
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

// localRef names a session in the machine's own store, which ignores the machine.
func localRef(id string) store.Ref { return store.Ref{Engine: "claude", NativeID: id} }

func TestCollectFromTwoMachines(t *testing.T) {
	storetest.EachWithCoordinator(t, func(t *testing.T, db store.Store, _ string) { testCollectFromTwoMachines(t, db) })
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
	if _, err = a.d.db.GetSession(ctx, localRef("hidden")); err == nil {
		t.Fatal("excluded session is in the local store")
	}
	if online, err := db.Online(ctx, "a"); err != nil || !online {
		t.Fatalf("online = %v, %v", online, err)
	}
	if online, err := db.Online(ctx, "missing"); err != nil || online {
		t.Fatalf("online = %v, %v", online, err)
	}
}

func TestSyncIsIncrementalAndSurvivesRestart(t *testing.T) {
	storetest.EachWithCoordinator(t, func(t *testing.T, db store.Store, _ string) { testSyncIsIncrementalAndSurvivesRestart(t, db) })
}

func testSyncIsIncrementalAndSurvivesRestart(t *testing.T, db store.Store) {
	a := newMachine(t, db, "a")
	path := a.writeClaude("s1", claudeLine("/work", "one"))
	a.sync()
	ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}

	appendTo(t, path, claudeLine("/work", "two"))
	a.sync()
	a.sync()
	// A restart carries on from the stored offset and uploads nothing twice.
	a.d = a.newDaemon()
	appendTo(t, path, claudeLine("/work", "three"))
	a.sync()
	if got := eventTexts(t, db, ref); strings.Join(got, ",") != "one,two,three" {
		t.Fatalf("events = %v", got)
	}
	if got := eventTexts(t, a.d.db, localRef("s1")); strings.Join(got, ",") != "one,two,three" {
		t.Fatalf("local events = %v", got)
	}
	// Cursors and tail read the same order.
	events, next, err := db.ReadEvents(context.Background(), ref, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Text != "three" {
		t.Fatalf("tail = %+v", events)
	}
	if events, _, err = db.ReadEvents(context.Background(), ref, next, 0); err != nil || len(events) != 0 {
		t.Fatalf("after cursor = %+v, %v", events, err)
	}
}

func TestReplacedFileAndNewExclusionClearRows(t *testing.T) {
	storetest.EachWithCoordinator(t, func(t *testing.T, db store.Store, _ string) { testReplacedFileAndNewExclusionClearRows(t, db) })
}

func testReplacedFileAndNewExclusionClearRows(t *testing.T, db store.Store) {
	a := newMachine(t, db, "a")
	a.writeClaude("s1", claudeLine("/work", "a much longer first version")+claudeLine("/work", "second line"))
	a.sync()
	ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
	// The file shrank: it was replaced, so the old events go locally and remotely.
	a.writeClaude("s1", claudeLine("/work", "new"))
	a.sync()
	if got := eventTexts(t, db, ref); strings.Join(got, ",") != "new" {
		t.Fatalf("events = %v", got)
	}
	if got := eventTexts(t, a.d.db, localRef("s1")); strings.Join(got, ",") != "new" {
		t.Fatalf("local events = %v", got)
	}
	// An excluded directory behaves the same, once the file changes.
	a.cfg.Collect.ExcludeDirs = []string{"/work"}
	a.d.cfg = a.cfg
	appendTo(t, a.writeClaude("s1", claudeLine("/work", "new")), claudeLine("/work", "more"))
	a.sync()
	if got := eventTexts(t, db, ref); len(got) != 0 {
		t.Fatalf("events = %v", got)
	}
	if _, err := db.GetSession(context.Background(), ref); err == nil {
		t.Fatal("session row remains")
	}
	if _, err := a.d.db.GetSession(context.Background(), localRef("s1")); err == nil {
		t.Fatal("local session row remains")
	}
	// Excluded stays excluded when the file grows again, and nothing is uploaded.
	appendTo(t, a.writeClaude("s1", claudeLine("/work", "new")), claudeLine("/work", "yet more"))
	a.sync()
	if got := eventTexts(t, db, ref); len(got) != 0 {
		t.Fatalf("events = %v", got)
	}
}

// A CLI that deletes its old files leaves the stored session alone.
func TestVanishedFileKeepsItsData(t *testing.T) {
	storetest.EachWithCoordinator(t, func(t *testing.T, db store.Store, _ string) {
		a := newMachine(t, db, "a")
		path := a.writeClaude("s1", claudeLine("/work", "one"))
		a.sync()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		a.d = a.newDaemon()
		a.sync()
		ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
		if got := eventTexts(t, db, ref); strings.Join(got, ",") != "one" {
			t.Fatalf("remote events = %v", got)
		}
		if got := eventTexts(t, a.d.db, localRef("s1")); strings.Join(got, ",") != "one" {
			t.Fatalf("local events = %v", got)
		}
	})
}

// A rewrite can preserve the published timestamp and length. The inode change
// timestamp still invalidates the old offset even after a daemon restart.
func TestRewriteWithSameSizeAndModTimeIsCollected(t *testing.T) {
	a := newMachine(t, nil, "a")
	path := a.writeClaude("s1", claudeLine("/work", "one"))
	a.sync()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Restore the original mtime after rewriting the file.
	if err = os.WriteFile(path, []byte(strings.Replace(claudeLine("/work", "one"), "one", "two", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	a.d = a.newDaemon()
	a.sync()
	if got := eventTexts(t, a.d.db, localRef("s1")); strings.Join(got, ",") != "two" {
		t.Fatalf("events = %v", got)
	}
}

// A reparse reads an unchanged file from the start and replaces its events instead of
// appending them, so a change in how a file is interpreted reaches what is stored.
func TestReparseReadsUnchangedFilesAgain(t *testing.T) {
	a := newMachine(t, nil, "a")
	a.writeClaude("s1", claudeLine("/work", "one")+claudeLine("/work", "two"))
	a.sync()
	a.d.reparse = true
	a.sync()
	if got := eventTexts(t, a.d.db, localRef("s1")); strings.Join(got, ",") != "one,two" {
		t.Fatalf("events = %v", got)
	}
	// The state it leaves behind is what an incremental pass expects.
	a.d.reparse = false
	a.sync()
	if got := eventTexts(t, a.d.db, localRef("s1")); strings.Join(got, ",") != "one,two" {
		t.Fatalf("events after incremental pass = %v", got)
	}
}

func TestAgyLegacyToolOutputIsReparsed(t *testing.T) {
	m := newMachine(t, nil, "a")
	ctx := context.Background()
	const output = "Created At: 2026-11-26T09:42:58+08:00\nCompleted At: 2026-11-26T09:43:02+08:00\nCommand exited with code 0.\n\nCommand output:\nold output"
	const wantOutput = "Command exited with code 0.\n\nCommand output:\nold output"
	line, err := json.Marshal(map[string]any{
		"source": "MODEL", "type": "GENERIC", "status": "DONE", "content": output,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err = os.WriteFile(path, append(line, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	key := local.Key{Engine: "agy", NativeID: "old"}
	if err = m.d.db.Commit(ctx, key, local.Step{
		Path: path, Offset: info.Size(), Size: info.Size(), ModTime: info.ModTime(), Complete: true,
		Meta: engine.SessionMeta{CWD: "/work"}, Events: []store.Event{{Event: engine.Event{Type: engine.TypeAssistant, Text: output}}},
	}); err != nil {
		t.Fatal(err)
	}
	sources := []collect.Source{{Engine: "agy", NativeID: key.NativeID, CWD: "/work", Path: path}}
	ref := store.Ref{Engine: "agy", NativeID: key.NativeID}
	for pass := 0; pass < 2; pass++ {
		if err = m.d.collectSources(ctx, sources, true); err != nil {
			t.Fatal(err)
		}
		events, _, err := m.d.db.ReadEvents(ctx, ref, 0, 0)
		if err != nil || len(events) != 1 || events[0].Type != engine.TypeToolResult || events[0].Output != wantOutput {
			t.Fatalf("pass %d: events = %+v, err = %v", pass, events, err)
		}
		progress, _, err := m.d.db.ProgressOf(ctx, key)
		if err != nil || progress.Generation != 1 {
			t.Fatalf("pass %d: generation = %d, err = %v", pass, progress.Generation, err)
		}
	}
}

// Sessions with thousands of lines are stored in batches, and a restart in the middle
// of one carries on from the last committed batch.
func TestLargeFileIsBatched(t *testing.T) {
	a := newMachine(t, nil, "a")
	var content strings.Builder
	const lines = 3*batchLines + 7
	for i := 0; i < lines; i++ {
		content.WriteString(claudeLine("/work", fmt.Sprint("line ", i)))
	}
	path := a.writeClaude("big", content.String())
	// What a daemon killed after its first batch leaves: that batch, not marked complete.
	source := collect.Source{Engine: "claude", NativeID: "big", Path: path}
	var meta collect.Meta
	records, next, err := collect.Read(source, 0, batchLines, &meta)
	if err != nil {
		t.Fatal(err)
	}
	step := local.Step{Path: path, Offset: next, Meta: meta, Updated: time.Now()}
	for _, r := range records {
		step.Events = append(step.Events, store.Event{Offset: r.Offset, Index: r.Index, Event: r.Event})
	}
	if err = a.d.db.Commit(context.Background(), local.Key{Engine: "claude", NativeID: "big"}, step); err != nil {
		t.Fatal(err)
	}
	a.sync()
	events, _, err := a.d.db.ReadEvents(context.Background(), localRef("big"), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != lines {
		t.Fatalf("%d events, want %d", len(events), lines)
	}
	for i, e := range events {
		if e.Text != fmt.Sprint("line ", i) {
			t.Fatalf("event %d = %q", i, e.Text)
		}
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
	storetest.EachWithCoordinator(t, func(t *testing.T, db store.Store, _ string) {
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
			if got.Status == session.StatusCompleted {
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
		// The archive now touches the CLI transcript. Wait for compaction to leave it idle.
		waitCtx, cancelWait := context.WithTimeout(ctx, 15*time.Second)
		defer cancelWait()
		waitFor(t, waitCtx, "compaction completed", func() bool {
			got, err := m.d.sessions.Get(ctx, started.ID)
			return err == nil && got.Active == nil && len(got.Queue) == 0 && session.Terminal(got.Status)
		})
		if out, err = dispatch(store.Command{Kind: "archive", ID: started.ID, Archived: true}); err != nil {
			t.Fatalf("archive: %s %v", out, err)
		}
		if got, err := m.d.sessions.Get(ctx, started.ID); err != nil || !got.Archived {
			t.Fatalf("after archive: %+v %v", got, err)
		}
		if out, err = dispatch(store.Command{Kind: "archive", Archived: true}); err == nil {
			t.Fatalf("archive without a session accepted: %s", out)
		}
		if _, err = dispatch(store.Command{Kind: "send", ID: started.ID, Text: "while archived"}); err == nil {
			t.Fatal("sent to archived transcript")
		}
		if _, err = dispatch(store.Command{Kind: "archive", ID: started.ID, Archived: false}); err != nil {
			t.Fatal(err)
		}
		// A turn that is still running is what stop cancels. The fake CLI's "hang"
		// prompt waits until it is signalled, so the stop cannot race the turn's end.
		if out, err = dispatch(store.Command{Kind: "send", ID: started.ID, Text: "hang"}); err != nil {
			t.Fatalf("send hang: %s %v", out, err)
		}
		if out, err = dispatch(store.Command{Kind: "stop", ID: started.ID}); err != nil || !strings.Contains(out, session.StatusCancelled) {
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
		if !errors.Is(err, fleet.ErrOffline) || !strings.Contains(err.Error(), "offline") {
			t.Fatalf("offline: %v", err)
		}
	})
}

// The daemon uploads the state the driver read, and the listing turns it into a status
// using the file's age. The same holds for the local store.
func TestCollectedStatusReachesTheListing(t *testing.T) {
	storetest.EachWithCoordinator(t, func(t *testing.T, db store.Store, _ string) {
		a := newMachine(t, db, "a")
		const asking = `{"type":"assistant","timestamp":"2024-01-01T10:00:01Z","cwd":"/work","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"q","name":"AskUserQuestion","input":{}}]}}` + "\n"
		const finished = `{"type":"assistant","timestamp":"2024-01-01T10:00:01Z","cwd":"/work","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}` + "\n"
		const running = `{"type":"user","timestamp":"2024-01-01T10:00:01Z","cwd":"/work","message":{"content":"go"}}` + "\n"
		a.writeClaude("asking", asking)
		a.writeClaude("finished", finished)
		a.writeClaude("fresh", running)
		stale := a.writeClaude("stale", running)
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(stale, old, old); err != nil {
			t.Fatal(err)
		}
		a.sync()
		want := map[string]string{"asking": "incomplete", "finished": "completed", "fresh": "in_progress", "stale": "incomplete"}
		for id, status := range want {
			got, err := db.GetSession(context.Background(), store.Ref{Machine: "a", Engine: "claude", NativeID: id})
			if err != nil || got.Status != status {
				t.Errorf("%s: status %q, want %q (%v)", id, got.Status, status, err)
			}
			got, err = a.d.db.GetSession(context.Background(), localRef(id))
			if err != nil || got.Status != status {
				t.Errorf("%s: local status %q, want %q (%v)", id, got.Status, status, err)
			}
		}
	})
}

// A machine can have thousands of session files. Once they are collected, a pass over
// them is a listing and a stat each.
func TestUnchangedPassOverManyFilesIsCheap(t *testing.T) {
	a := newMachine(t, nil, "a")
	const files = 2000
	for i := 0; i < files; i++ {
		a.writeClaude(fmt.Sprint("s", i), claudeLine("/work", fmt.Sprint("session ", i)))
	}
	a.sync()
	rows, err := a.d.db.ListSessions(context.Background(), "", files+1)
	if err != nil || len(rows) != files {
		t.Fatalf("%d sessions, %v", len(rows), err)
	}
	start := time.Now()
	a.sync()
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("an unchanged pass over %d files took %v", files, took)
	}
}

func TestNeedsCodexFastCatalog(t *testing.T) {
	if needsCodexFastCatalog("agy", store.MachineInfo{CommandVersion: 13}) {
		t.Fatal("non-codex CLI should not trigger codex fast catalog refresh")
	}
	if !needsCodexFastCatalog("codex", store.MachineInfo{CommandVersion: store.CommandServiceTierVersion - 1}) {
		t.Fatal("older command version should trigger codex catalog refresh")
	}
	missingDefault := store.MachineInfo{
		CommandVersion: store.CommandServiceTierVersion,
		Models: map[string]engine.Catalog{
			"codex": {Models: []engine.Model{{ID: "gpt-6.2-sol", Fast: true}}},
		},
	}
	if !needsCodexFastCatalog("codex", missingDefault) {
		t.Fatal("codex catalog with Fast models and missing Default should trigger refresh")
	}
	resolved := store.MachineInfo{
		CommandVersion: store.CommandServiceTierVersion,
		Models: map[string]engine.Catalog{
			"codex": {Default: "gpt-6.2-sol", Models: []engine.Model{{ID: "gpt-6.2-sol", Fast: true}}},
		},
	}
	if needsCodexFastCatalog("codex", resolved) {
		t.Fatal("codex catalog with resolved Default should not force refresh")
	}
}

// A historical row may predate checkout detection. The next scan must update
// its marker without replaying the transcript or moving the activity clock.
func TestWorktreeMarkerRefreshAndUpload(t *testing.T) {
	storetest.EachWithCoordinator(t, func(t *testing.T, db store.Store, _ string) {
		a := newMachine(t, db, "a")
		dir := t.TempDir()
		a.writeClaude("s1", claudeLine(dir, "hello"))
		a.sync()
		ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
		ctx := context.Background()
		before, err := db.GetSession(ctx, ref)
		if err != nil || before.IsWorktree {
			t.Fatalf("initial row: %+v, %v", before, err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: ../main/.git/worktrees/feature\n"), 0600); err != nil {
			t.Fatal(err)
		}
		a.sync()
		after, err := db.GetSession(ctx, ref)
		if err != nil || !after.IsWorktree || after.CWD != dir || !after.Updated.Equal(before.Updated) {
			t.Fatalf("refresh: %+v -> %+v, %v", before, after, err)
		}
		if got := eventTexts(t, db, ref); strings.Join(got, ",") != "hello" {
			t.Fatalf("events: %v", got)
		}
	})
}
