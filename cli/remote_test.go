//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/daemon"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	sess "github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// keepOpen lets every command of a test share one store, which Close would end.
type keepOpen struct{ store.Store }

func (keepOpen) Close() {}

// SearchSessions forwards to the store underneath, which implements Searcher.
func (k keepOpen) SearchSessions(ctx context.Context, opts store.SearchOptions) ([]store.Session, error) {
	searcher, ok := k.Store.(store.Searcher)
	if !ok {
		return nil, errors.New("this store cannot search sessions")
	}
	return searcher.SearchSessions(ctx, opts)
}

// useStore makes the commands under test talk to db.
func useStore(t *testing.T, db store.Store, url string) {
	t.Helper()
	t.Setenv("ONEAGENT_DATABASE_URL", url)
	previous := OpenStore
	OpenStore = func(context.Context, string) (store.Store, error) { return keepOpen{db}, nil }
	t.Cleanup(func() { OpenStore = previous })
}

func TestRemoteQueries(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, url string) {
		ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
		row := store.Session{Ref: ref, CWD: "/work", Status: store.StatusInProgress, Updated: time.Now().UTC()}
		events := []store.Event{{Event: engine.Event{Type: "user", Text: "hello"}}}
		if err := db.WriteBatch(context.Background(), row, events); err != nil {
			t.Fatal(err)
		}
		other := store.Session{Ref: store.Ref{Machine: "a", Engine: "codex", NativeID: "s2"}, CWD: "/elsewhere", Updated: time.Now().UTC()}
		events = []store.Event{{Event: engine.Event{Type: "tool", Output: "Postgres refused"}}}
		if err := db.WriteBatch(context.Background(), other, events); err != nil {
			t.Fatal(err)
		}
		put := store.Session{
			Ref: store.Ref{Machine: "a", Engine: "codex", NativeID: "s3"}, CWD: "/elsewhere",
			Status: store.StatusCompleted, Archived: true, Updated: time.Now().UTC(),
		}
		if err := db.WriteBatch(context.Background(), put, nil); err != nil {
			t.Fatal(err)
		}
		useStore(t, db, url)
		call := func(args ...string) string {
			t.Helper()
			var stdout, stderr bytes.Buffer
			if code := Main(args, &stdout, &stderr); code != 0 {
				t.Fatalf("%v: %s", args, stderr.String())
			}
			return stdout.String()
		}
		// The bare list shows running sessions; --all adds the finished one.
		if out := call("session", "list", "--remote", "--json"); !strings.Contains(out, `"address":"a:claude:s1"`) || strings.Contains(out, `a:codex:s2`) {
			t.Fatalf("list: %s", out)
		}
		if out := call("session", "list", "--remote", "--all", "--json"); !strings.Contains(out, `"address":"a:claude:s1"`) || !strings.Contains(out, `a:codex:s2`) || strings.Contains(out, `a:codex:s3`) {
			t.Fatalf("list --all: %s", out)
		}
		if out := call("session", "list", "--remote", "--archived", "--json"); !strings.Contains(out, `"address":"a:codex:s3"`) || strings.Contains(out, `a:codex:s2`) {
			t.Fatalf("list --archived: %s", out)
		}
		if out := call("session", "show", "--remote", "--json", "a:claude:s1"); !strings.Contains(out, `"cwd":"/work"`) {
			t.Fatalf("show: %s", out)
		}
		if out := call("session", "read", "--remote", "--json", "a:claude:s1"); !strings.Contains(out, `"text":"hello"`) {
			t.Fatalf("read: %s", out)
		}
		if out := call("session", "list", "--remote", "--json", "--cwd", "/work"); !strings.Contains(out, `"address":"a:claude:s1"`) || strings.Contains(out, `a:codex:s2`) {
			t.Fatalf("list --cwd: %s", out)
		}
		if out := call("session", "list", "--remote", "--all", "--json", "--engine", "codex"); !strings.Contains(out, `"address":"a:codex:s2"`) || strings.Contains(out, `a:claude:s1`) {
			t.Fatalf("list --engine: %s", out)
		}
		if out := call("session", "search", "--remote", "--json", "hello"); !strings.Contains(out, `"address":"a:claude:s1"`) || strings.Contains(out, `a:codex:s2`) {
			t.Fatalf("search text: %s", out)
		}
		if out := call("session", "search", "--remote", "--json", "--engine", "codex", "postgres"); !strings.Contains(out, `"address":"a:codex:s2"`) || strings.Contains(out, `a:claude:s1`) {
			t.Fatalf("search output and engine: %s", out)
		}
		if out := call("session", "search", "--remote", "--json", "nothing-here"); strings.Contains(out, `"address"`) {
			t.Fatalf("search miss: %s", out)
		}
	})
}

// A command sent with --machine goes through the database to a running daemon, which
// runs it with its own session manager.
func TestRunOnAnotherMachine(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, url string) {
		h := newHarness(t)
		useStore(t, db, url)
		// The daemon finds "claude" on PATH: remote commands cannot name a binary.
		t.Setenv("PATH", filepath.Dir(h.fake)+string(os.PathListSeparator)+os.Getenv("PATH"))
		var cfg config.Config
		cfg.Machine = "b"
		cfg.Remote.AcceptCommands = true
		cfg.Collect.Dirs = map[string]string{"claude": filepath.Join(h.state, "x-claude"), "codex": filepath.Join(h.state, "x-codex"), "agy": filepath.Join(h.state, "x-agy")}
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan error, 1)
		go func() {
			stopped <- daemon.Run(ctx, daemon.Options{Config: cfg, StateDir: h.state, WorkerArgs: []string{"__worker"}, Open: func(context.Context) (store.Sink, error) { return keepOpen{db}, nil }, Log: io.Discard})
		}()
		defer func() {
			cancel()
			if err := <-stopped; err != nil {
				t.Error(err)
			}
		}()
		for i := 0; i < 500; i++ {
			if online, _ := db.Online(context.Background(), "b"); online {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}

		out, code := h.main("new", "--machine", "b", "--json", "--engine", "claude", "--cwd", filepath.Dir(h.fake), "--", "first")
		if code != 0 {
			t.Fatalf("run: %s", out)
		}
		var started sess.Session
		if err := json.Unmarshal([]byte(out), &started); err != nil {
			t.Fatalf("output %q: %v", out, err)
		}
		h.waitFor(started.ID, sess.StatusCompleted)

		out, code = h.main("session", "send", "--machine", "b", "--json", started.ID, "second")
		if code != 0 || !strings.Contains(out, started.ID) {
			t.Fatalf("send: %s", out)
		}
		out, code = h.main("session", "send", "--machine", "b", started.ID, "third")
		fields := strings.Fields(out)
		if code != 0 || len(fields) != 2 || fields[0] != started.ID || !slices.Contains([]string{"started", "queued", "steered"}, fields[1]) {
			t.Fatalf("remote send without --json: %d %q", code, out)
		}
		// Stop is a no-op on a turn that already ended: the status stays completed.
		out, code = h.main("session", "stop", "--machine", "b", "--json", started.ID)
		if code != 0 || !strings.Contains(out, `"status":"`) ||
			!strings.Contains(out, sess.StatusCompleted) && !strings.Contains(out, sess.StatusCancelled) {
			t.Fatalf("stop: %s", out)
		}
		out, code = h.main("session", "stop", "--machine", "b", "--json", "not-a-valid-id")
		if code == 0 {
			t.Fatalf("bad id accepted: %s", out)
		}
		out, code = h.main("new", "--machine", "b", "--bin", "/bin/sh", "--engine", "claude", "--cwd", "/", "--", "x")
		if code == 0 {
			t.Fatalf("remote --bin accepted: %s", out)
		}
		out, code = h.main("new", "--machine", "b", "--engine", "claude", "--cwd", "relative", "--", "x")
		if code == 0 || !strings.Contains(out, "absolute path") {
			t.Fatalf("relative cwd accepted: %s", out)
		}
		out, code = h.main("session", "list", "--machine", "offline", "--remote", "--json")
		if code != 0 {
			t.Fatalf("list: %s", out)
		}
		out, code = h.main("new", "--machine", "offline", "--engine", "claude", "--cwd", "/", "--", "x")
		if code == 0 || !strings.Contains(out, "offline") {
			t.Fatalf("offline: %s", out)
		}
	})
}
