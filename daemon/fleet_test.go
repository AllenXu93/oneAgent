//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// fakeFleetRemote is the gateway with canned answers.
type fakeFleetRemote struct {
	rows     []store.Session
	archived []store.Session
	machine  store.MachineInfo
	receipt  string
	commands []store.Command
}

func (f *fakeFleetRemote) List(_ context.Context, q store.SessionQuery) ([]store.Session, int, error) {
	if q.Archived {
		return f.archived, len(f.archived), nil
	}
	return f.rows, len(f.rows), nil
}

func (f *fakeFleetRemote) Read(context.Context, fleet.ReadParams) (store.Transcript, error) {
	return store.Transcript{Events: []engine.Event{{Type: engine.TypeAssistant, Text: "remote"}}}, nil
}

func (f *fakeFleetRemote) Machine(context.Context, string) (store.MachineInfo, error) {
	return f.machine, nil
}

func (f *fakeFleetRemote) Dispatch(_ context.Context, _ string, command store.Command) (string, error) {
	f.commands = append(f.commands, command)
	return f.receipt, nil
}

func newTestFleet(t *testing.T, remote fleetBackend) (*Fleet, *local.Store) {
	t.Helper()
	dir, err := os.MkdirTemp("", "oa-fleet")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	manager, err := session.NewManager(session.Options{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	db, err := local.Open(dir, "mac")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &Fleet{
		cfg: config.Config{Machine: "mac"}, manager: manager, db: db, remote: remote,
		conversations: newConversations(manager, db),
		routes:        map[string]fleetRoute{}, rows: map[string]store.Session{},
	}, db
}

func waitRemote(t *testing.T, f *Fleet) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		f.remoteMu.RLock()
		syncing := f.remoteSyncing
		f.remoteMu.RUnlock()
		if !syncing {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("远程刷新未结束")
}

// blockingFleetRemote holds the gateway call until the test releases it.
type blockingFleetRemote struct {
	fakeFleetRemote
	release chan struct{}
}

func (b *blockingFleetRemote) List(ctx context.Context, q store.SessionQuery) ([]store.Session, int, error) {
	select {
	case <-b.release:
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	}
	return b.fakeFleetRemote.List(ctx, q)
}

func TestFleetListReturnsLocalRowsWhileTheGatewayIsSlow(t *testing.T) {
	remote := &blockingFleetRemote{release: make(chan struct{})}
	f, db := newTestFleet(t, remote)
	now := time.Now().UTC()
	if err := db.Commit(context.Background(), local.Key{Engine: "codex", NativeID: "n1"}, local.Step{
		Path: "one.jsonl", Offset: 1, Complete: true, Updated: now,
		Meta:   engine.SessionMeta{CWD: "/repo"},
		Events: []store.Event{{Offset: 1, Event: engine.Event{Time: now, Type: engine.TypeUser, Text: "hi"}}},
	}); err != nil {
		t.Fatal(err)
	}
	remote.rows = []store.Session{{
		Ref: store.Ref{Machine: "cloud", Engine: "claude", NativeID: "n9"},
		CWD: "/srv", Title: "cloud row", Status: store.StatusCompleted, Updated: now,
	}}

	start := time.Now()
	list, err := f.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited > time.Second {
		t.Fatalf("list waited %v for the gateway", waited)
	}
	if len(list.Rows) != 1 || list.Rows[0].Key != "codex:n1" {
		t.Fatalf("rows = %+v", list.Rows)
	}
	if list.Status != "本机 · mac · 网关同步中" {
		t.Fatalf("status = %q", list.Status)
	}

	close(remote.release)
	waitRemote(t, f)
	list, err = f.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Rows) != 2 {
		t.Fatalf("rows = %+v", list.Rows)
	}
	if list.Status != "本机 · mac · 网关" {
		t.Fatalf("status = %q", list.Status)
	}
}

func TestFleetListMergesLocalAndRemote(t *testing.T) {
	db := (*local.Store)(nil)
	var f *Fleet
	f, db = newTestFleet(t, &fakeFleetRemote{rows: []store.Session{{
		Ref: store.Ref{Machine: "cloud", Engine: "claude", NativeID: "n9"},
		CWD: "/srv", Title: "cloud row", Status: store.StatusCompleted, Updated: time.Now(),
	}}})
	now := time.Now().UTC()
	if err := db.Commit(context.Background(), local.Key{Engine: "codex", NativeID: "n1"}, local.Step{
		Path: "one.jsonl", Offset: 1, Complete: true, Updated: now,
		Meta:   engine.SessionMeta{CWD: "/repo"},
		Events: []store.Event{{Offset: 1, Event: engine.Event{Time: now, Type: engine.TypeUser, Text: "hi"}}},
	}); err != nil {
		t.Fatal(err)
	}

	// The first list starts the gateway refresh in the background; the remote
	// row appears on the following list.
	if _, err := f.List(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitRemote(t, f)
	list, err := f.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Rows) != 2 {
		t.Fatalf("rows = %+v", list.Rows)
	}
	keys := map[string]bool{}
	for _, row := range list.Rows {
		keys[row.Key] = true
	}
	if !keys["codex:n1"] || !keys["r:cloud:claude:n9"] {
		t.Fatalf("keys = %v", keys)
	}
	if list.Status != "本机 · mac · 网关" {
		t.Fatalf("status = %q", list.Status)
	}
	r, ok := f.route("r:cloud:claude:n9")
	if !ok || r.kind != fleetRemote || r.machine != "cloud" {
		t.Fatalf("route = %+v, ok = %v", r, ok)
	}

	transcript, err := f.Read(context.Background(), "r:cloud:claude:n9")
	if err != nil {
		t.Fatal(err)
	}
	if len(transcript.Events) != 1 || transcript.Events[0].Text != "remote" {
		t.Fatalf("transcript = %+v", transcript)
	}
}

func TestFleetEnginesForConvertsTheRemoteCatalog(t *testing.T) {
	f, _ := newTestFleet(t, &fakeFleetRemote{machine: store.MachineInfo{
		CLIs: []store.CLI{
			{CLI: "claude", Name: "Claude Code", Installed: true, Capabilities: engine.Capabilities{Efforts: []string{"low", "high"}}},
			{CLI: "codex", Name: "Codex", Installed: false},
		},
		Models: map[string]engine.Catalog{"claude": {
			Default: "m1", Models: []engine.Model{{ID: "m1"}, {ID: ""}, {ID: "m2"}},
		}},
	}})
	list, err := f.EnginesFor(context.Background(), "cloud")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("engines = %+v, want only the installed one", list)
	}
	got := list[0]
	if got.ID != "claude" || got.Name != "Claude Code" || got.DefaultModel != "m1" {
		t.Fatalf("engine = %+v", got)
	}
	if len(got.Models) != 2 || got.Models[0] != "m1" || got.Models[1] != "m2" {
		t.Fatalf("models = %v", got.Models)
	}
}

func TestFleetNewSessionOnARemoteMachineDispatchesARun(t *testing.T) {
	receipt, _ := json.Marshal(session.Session{ID: "m1", Machine: "cloud", Engine: "claude", NativeID: "n1"})
	remote := &fakeFleetRemote{
		receipt: string(receipt),
		rows: []store.Session{{
			Ref: store.Ref{Machine: "cloud", Engine: "claude", NativeID: "n1"},
			ManagedID: "m1", CWD: "/srv", Status: store.StatusInProgress, Updated: time.Now(),
		}},
	}
	f, _ := newTestFleet(t, remote)
	result, err := f.NewSession(context.Background(), FleetNewSession{
		Engine: "claude", Machine: "cloud", Dir: "/srv", Text: "hello", Model: "m1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(remote.commands) != 1 {
		t.Fatalf("commands = %+v", remote.commands)
	}
	command := remote.commands[0]
	if command.Kind != "run" || command.Engine != "claude" || command.CWD != "/srv" ||
		command.Prompt != "hello" || command.Model != "m1" {
		t.Fatalf("command = %+v", command)
	}
	if result.Key != "r:cloud:claude:n1" || result.ManagedID != "m1" || result.Kind != "remote" {
		t.Fatalf("result = %+v", result)
	}
	if r, ok := f.route(result.Key); !ok || r.kind != fleetRemote {
		t.Fatalf("route = %+v, ok = %v", r, ok)
	}
}

func TestFleetSendDispatchesARemoteMessage(t *testing.T) {
	remote := &fakeFleetRemote{receipt: `{"mode":"queued","turn_id":"t1"}`}
	f, _ := newTestFleet(t, remote)
	f.routes["r:cloud:claude:n1"] = fleetRoute{
		kind: fleetRemote, engine: "claude", native: "n1", managed: "m1", machine: "cloud", cwd: "/srv",
	}
	f.rows["r:cloud:claude:n1"] = store.Session{
		Ref: store.Ref{Machine: "cloud", Engine: "claude", NativeID: "n1"}, ManagedID: "m1",
	}
	result, err := f.Send(context.Background(), FleetSend{Key: "r:cloud:claude:n1", Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if len(remote.commands) != 1 {
		t.Fatalf("commands = %+v", remote.commands)
	}
	command := remote.commands[0]
	if command.Kind != "send" || command.ID != "m1" || command.Text != "hi" {
		t.Fatalf("command = %+v", command)
	}
	if result.Mode != "queued" || result.TurnID != "t1" || result.Kind != "remote" {
		t.Fatalf("result = %+v", result)
	}
}
