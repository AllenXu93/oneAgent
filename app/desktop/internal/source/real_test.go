package source

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// TestUnreadIsDecidedWhenTheTurnEnds: a running session's streaming updates
// must not light the unread dot; only the finished turn is unread.
func TestUnreadIsDecidedWhenTheTurnEnds(t *testing.T) {
	now := time.Now()
	read := now.Add(-time.Hour)
	s := &Sessions{prefs: uiPrefs{
		Initialized: true,
		ReadAt:      map[string]time.Time{"k": read},
	}}

	running := model.Session{Key: "k", Active: true, Updated: now}
	s.applyPrefs(&running)
	if running.Unread {
		t.Fatal("a running turn is unread before it ends")
	}

	done := model.Session{Key: "k", Active: false, Updated: now}
	s.applyPrefs(&done)
	if !done.Unread {
		t.Fatal("a finished turn after the last read is unread")
	}

	old := model.Session{Key: "k", Active: false, Updated: read}
	s.applyPrefs(&old)
	if old.Unread {
		t.Fatal("a session read after its last update is not unread")
	}
}

// TestUnreadIgnoresTheTailOfTheTurnAlreadyRead: a daemon writes the last
// events of a turn moments after the window marked it read; that is the same
// turn, while a genuinely later message is still unread.
func TestUnreadIgnoresTheTailOfTheTurnAlreadyRead(t *testing.T) {
	read := time.Now()
	s := &Sessions{prefs: uiPrefs{
		Initialized: true,
		ReadAt:      map[string]time.Time{"k": read},
	}}

	tail := model.Session{Key: "k", Updated: read.Add(25 * time.Millisecond)}
	s.applyPrefs(&tail)
	if tail.Unread {
		t.Fatal("the tail of the turn that was read is not unread")
	}

	next := model.Session{Key: "k", Updated: read.Add(3 * time.Second)}
	s.applyPrefs(&next)
	if !next.Unread {
		t.Fatal("a message after the read mark is unread")
	}
}

func TestMapRowRoutes(t *testing.T) {
	const machine = "mac"
	cases := []struct {
		name string
		row  store.Session
		key  string
		kind routeKind
	}{
		{
			name: "managed on this machine",
			row: store.Session{
				Ref: store.Ref{Machine: machine, Engine: "claude", NativeID: "n1"},
				CWD: "/repo", Title: "Managed", ManagedID: "abc",
			},
			key: "abc", kind: routeManaged,
		},
		{
			name: "collected on this machine",
			row: store.Session{
				Ref: store.Ref{Machine: machine, Engine: "codex", NativeID: "n2"},
				CWD: "/repo", Title: "Collected",
			},
			key: "codex:n2", kind: routeLocal,
		},
		{
			name: "another machine",
			row: store.Session{
				Ref: store.Ref{Machine: "linux", Engine: "agy", NativeID: "n3"},
				CWD: "/repo", Title: "Remote",
			},
			key: "r:linux:agy:n3", kind: routeRemote,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			view, route := mapRow(tc.row, machine)
			if view.Key != tc.key {
				t.Fatalf("key = %q, want %q", view.Key, tc.key)
			}
			if route.kind != tc.kind {
				t.Fatalf("kind = %v, want %v", route.kind, tc.kind)
			}
			if view.Remote != (tc.kind == routeRemote) {
				t.Fatalf("remote = %v", view.Remote)
			}
			if route.native != tc.row.NativeID {
				t.Fatalf("route native = %q, want %q", route.native, tc.row.NativeID)
			}
		})
	}
}

func TestMapRowFallsBackToTheDirectoryAsTitle(t *testing.T) {
	view, _ := mapRow(store.Session{
		Ref: store.Ref{Machine: "mac", Engine: "claude", NativeID: "n1"},
		CWD: "/repo/oneAgent",
	}, "mac")
	if view.Title != "oneAgent" {
		t.Fatalf("title = %q, want oneAgent", view.Title)
	}
}

func TestMapRowBTWLabel(t *testing.T) {
	row := store.Session{Ref: store.Ref{Engine: "codex", NativeID: "child"}, Title: "BTW · ordinary fork"}
	view, _ := mapRow(row, "mac")
	if view.BTW || view.ParentThreadID != "" {
		t.Fatal("ordinary fork grouped by title")
	}
	row.Labels = map[string]string{session.BTWParentLabel: "parent"}
	view, _ = mapRow(row, "mac")
	if !view.BTW || view.ParentThreadID != "parent" {
		t.Fatal("lost BTW parent")
	}
}

func TestMapRowPreservesAgentAncestry(t *testing.T) {
	view, _ := mapRow(store.Session{
		Ref:            store.Ref{Machine: "mac", Engine: "codex", NativeID: "child"},
		ParentThreadID: "parent", AgentPath: "ChatGPT/agent/controller_impl",
		Title: "inherited title", CWD: "/pilot",
	}, "mac")
	if view.NativeID != "child" || view.ParentThreadID != "parent" || view.AgentPath != "ChatGPT/agent/controller_impl" || view.Title != "inherited title" {
		t.Fatalf("agent metadata/title lost: %+v", view)
	}
}

func TestMapRowPreservesNativeProjectWithoutChangingExecutionRoute(t *testing.T) {
	view, route := mapRow(store.Session{
		Ref:       store.Ref{Machine: "mac", Engine: "codex", NativeID: "thread"},
		ProjectID: "p1", ProjectName: "Native project", ProjectPath: "/repo/main",
		Title: "worktree task", CWD: "/worktrees/task",
	}, "mac")
	if view.ProjectID != "p1" || view.ProjectName != "Native project" || view.ProjectPath != "/repo/main" {
		t.Fatalf("native project metadata lost: %+v", view)
	}
	if view.CWD != "/worktrees/task" || route.cwd != "/worktrees/task" {
		t.Fatalf("project grouping changed execution route: view=%+v route=%+v", view, route)
	}
}

// fakeDaemon is the local daemon API with canned answers. It records what the
// window asked for, so the tests can check the request as well as the reply.
type fakeDaemon struct {
	list          daemonapi.FleetList
	feeds         map[string][]daemonapi.FleetFeedMessage
	engines       []daemonapi.FleetEngine
	agentsMachine string
	machines      []daemonapi.FleetMachine
	usage         []store.UsageRow
	last          []daemonapi.FleetEventTime
	lastKeys      []daemonapi.FleetEventKey
	newResult     daemonapi.FleetSendResult
	send          daemonapi.FleetSend
	newReq        daemonapi.FleetNewSession
	archived      []bool
	readKey       string
	readReq       daemonapi.ConversationRead
	readReply     store.Transcript
	updates       []daemonapi.ConversationUpdate
	err           error

	completions     store.TurnCompletionPage
	completionAfter int64
	completionLimit int
}

func (f *fakeDaemon) List(context.Context) (daemonapi.FleetList, error) { return f.list, f.err }

func (f *fakeDaemon) SyncAgentModels(context.Context, string) (bool, error) { return false, f.err }

// FollowList replays the canned messages for a source and then stays open like
// the daemon does, so the caller can observe more than the first push.
func (f *fakeDaemon) FollowList(ctx context.Context, source string, send func(daemonapi.FleetFeedMessage) error) error {
	for _, msg := range f.feeds[source] {
		if err := send(msg); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

func (f *fakeDaemon) Read(_ context.Context, p daemonapi.ConversationRead) (store.Transcript, error) {
	f.readReq = p
	return f.readReply, f.err
}

func (f *fakeDaemon) Follow(_ context.Context, _ daemonapi.ConversationFollow, send func(daemonapi.ConversationUpdate) error) error {
	for _, page := range f.updates {
		if err := send(page); err != nil {
			return err
		}
	}
	return f.err
}

func (f *fakeDaemon) ReadSession(_ context.Context, key string) (store.Transcript, error) {
	f.readKey = key
	return store.Transcript{Events: []engine.Event{{Type: engine.TypeAssistant, Text: "remote"}}}, f.err
}

func (f *fakeDaemon) TurnCompletions(_ context.Context, after int64, limit int) (store.TurnCompletionPage, error) {
	f.completionAfter, f.completionLimit = after, limit
	return f.completions, f.err
}

func (f *fakeDaemon) LastEvents(_ context.Context, keys []daemonapi.FleetEventKey) ([]daemonapi.FleetEventTime, error) {
	f.lastKeys = keys
	return f.last, f.err
}

func (f *fakeDaemon) EnginesFor(context.Context, string) ([]daemonapi.FleetEngine, error) {
	return f.engines, f.err
}

func (f *fakeDaemon) Agents(_ context.Context, machine string) ([]daemonapi.FleetEngine, error) {
	f.agentsMachine = machine
	return f.engines, f.err
}

func (f *fakeDaemon) Machines(context.Context) ([]daemonapi.FleetMachine, error) {
	return f.machines, f.err
}

func (f *fakeDaemon) Usage(context.Context, store.UsageOptions) ([]store.UsageRow, error) {
	return f.usage, f.err
}

func (f *fakeDaemon) NewSession(_ context.Context, p daemonapi.FleetNewSession) (daemonapi.FleetSendResult, error) {
	f.newReq = p
	return f.newResult, f.err
}

func (f *fakeDaemon) Send(_ context.Context, p daemonapi.FleetSend) (daemonapi.FleetSendResult, error) {
	f.send = p
	return f.newResult, f.err
}

func (f *fakeDaemon) Steer(context.Context, string, string) (daemonapi.FleetSendResult, error) {
	return f.newResult, f.err
}

func (f *fakeDaemon) Queued(context.Context, string) ([]store.QueuedMessage, error) {
	return nil, f.err
}

func (f *fakeDaemon) RemoveQueued(context.Context, string, string) error { return f.err }
func (f *fakeDaemon) CancelTurn(context.Context, string, string) error   { return f.err }
func (f *fakeDaemon) ForkTarget(context.Context, daemonapi.ForkRequest) (daemonapi.FleetSendResult, error) {
	return f.newResult, f.err
}

func (f *fakeDaemon) Compact(context.Context, string, string) (daemonapi.FleetSendResult, error) {
	return f.newResult, f.err
}

func (f *fakeDaemon) Quota(context.Context, string, string) (daemonapi.FleetQuota, error) {
	return daemonapi.FleetQuota{Supported: true, Plan: "Max plan"}, f.err
}

func (f *fakeDaemon) Archive(_ context.Context, _ string, archived bool) error {
	f.archived = append(f.archived, archived)
	return f.err
}

func (f *fakeDaemon) Rename(context.Context, string, string) error { return f.err }

func (f *fakeDaemon) AttachInfo(context.Context, string) (daemonapi.FleetAttach, error) {
	return daemonapi.FleetAttach{}, f.err
}

func (f *fakeDaemon) Workspaces(context.Context) ([]daemonapi.FleetWorkspace, error) {
	return nil, f.err
}

func (f *fakeDaemon) CreateWorkspace(context.Context, string, string) error { return f.err }
func (f *fakeDaemon) SaveWorkspaceDirectories(context.Context, daemonapi.FleetWorkspaceDirectories) error {
	return f.err
}
func (f *fakeDaemon) RenameWorkspace(context.Context, string, string) error { return f.err }
func (f *fakeDaemon) RemoveWorkspace(context.Context, string) error         { return f.err }
func (f *fakeDaemon) WorkspaceGroups(context.Context) ([]store.WorkspaceGroup, error) {
	return nil, f.err
}
func (f *fakeDaemon) SetWorkspaceMapping(context.Context, store.WorkspaceMapping) error {
	return f.err
}
func (f *fakeDaemon) MergeWorkspaces(context.Context, []string, string) (store.WorkspaceGroup, error) {
	return store.WorkspaceGroup{}, f.err
}
func (f *fakeDaemon) RemoteSettings(context.Context) (daemonapi.RemoteSettings, error) {
	return daemonapi.RemoteSettings{}, f.err
}
func (f *fakeDaemon) SetRemoteSettings(context.Context, daemonapi.RemoteSettingsChange) (daemonapi.RemoteSettings, error) {
	return daemonapi.RemoteSettings{}, f.err
}
func (f *fakeDaemon) Close() {}

func TestListUsesTheDaemonRowsAndKeys(t *testing.T) {
	now := time.Now()
	d := &fakeDaemon{list: daemonapi.FleetList{
		Status: "本机 · mac · 网关",
		Rows: []daemonapi.FleetRow{
			{Key: "m1", Session: store.Session{
				Ref:       store.Ref{Machine: "mac", Engine: "claude", NativeID: "n1"},
				ManagedID: "m1", Title: "local", CWD: "/repo", Updated: now, Status: store.StatusCompleted,
			}},
			{Key: "r:linux:codex:n2", Session: store.Session{
				Ref:   store.Ref{Machine: "linux", Engine: "codex", NativeID: "n2"},
				Title: "remote", CWD: "/srv", Updated: now.Add(-time.Minute), Status: store.StatusCompleted,
			}},
		},
	}}
	s := &Sessions{
		cfg: config.Config{Machine: "mac"}, conversations: d,
		prefs: uiPrefs{Initialized: true, ReadAt: map[string]time.Time{}},
	}
	rows, err := s.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Key != "m1" || rows[1].Key != "r:linux:codex:n2" {
		t.Fatalf("rows = %+v", rows)
	}
	if !rows[1].Remote || rows[1].Machine != "linux" {
		t.Fatalf("remote row = %+v", rows[1])
	}
	if got := s.Status(); got != "本机 · mac · 网关" {
		t.Fatalf("status = %q", got)
	}
	if r, ok := s.route("m1"); !ok || r.kind != routeManaged || r.managed != "m1" {
		t.Fatalf("route = %+v, ok = %v", r, ok)
	}
}

// TestFollowSessionsComposesTheTwoFeeds: the daemon pushes this machine's rows
// and the gateway's separately, and the window shows one list.
func TestFollowSessionsComposesTheTwoFeeds(t *testing.T) {
	now := time.Now()
	d := &fakeDaemon{feeds: map[string][]daemonapi.FleetFeedMessage{
		daemonapi.FleetSourceLocal: {{Source: daemonapi.FleetSourceLocal, Full: true, Status: "本机 · mac",
			Rows: []daemonapi.FleetRow{{Key: "m1", Session: store.Session{
				Ref: store.Ref{Machine: "mac", Engine: "claude", NativeID: "n1"}, ManagedID: "m1",
				Title: "local", CWD: "/repo", Updated: now, Status: store.StatusCompleted,
			}}}}},
		daemonapi.FleetSourceRemote: {{Source: daemonapi.FleetSourceRemote, Full: true, Status: "网关",
			Rows: []daemonapi.FleetRow{{Key: "r:linux:codex:n2", Session: store.Session{
				Ref:   store.Ref{Machine: "linux", Engine: "codex", NativeID: "n2"},
				Title: "remote", CWD: "/srv", Updated: now, Status: store.StatusCompleted,
			}}}}},
	}}
	s := &Sessions{
		cfg: config.Config{Machine: "mac"}, conversations: d,
		prefs: uiPrefs{Initialized: true, ReadAt: map[string]time.Time{}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := make(chan SessionsUpdate, 8)
	go func() {
		_ = s.FollowSessions(ctx, func(u SessionsUpdate) error {
			updates <- u
			return nil
		})
	}()

	deadline := time.After(5 * time.Second)
	for {
		select {
		case u := <-updates:
			if len(u.Rows) != 2 {
				continue
			}
			byKey := map[string]model.Session{}
			for _, row := range u.Rows {
				byKey[row.Key] = row
			}
			if !byKey["r:linux:codex:n2"].Remote || byKey["m1"].Title != "local" {
				t.Fatalf("rows = %+v", u.Rows)
			}
			if u.Status != "本机 · mac · 网关" || s.Status() != "本机 · mac · 网关" {
				t.Fatalf("status = %q / %q", u.Status, s.Status())
			}
			if r, ok := s.route("r:linux:codex:n2"); !ok || r.kind != routeRemote || r.machine != "linux" {
				t.Fatalf("remote route = %+v, ok = %v", r, ok)
			}
			return
		case <-deadline:
			t.Fatal("the two feeds were not composed")
		}
	}
}

// TestFollowSessionsAppliesDeltas: after the first full snapshot a feed sends
// only the rows that changed and the keys that are gone.
func TestFollowSessionsAppliesDeltas(t *testing.T) {
	now := time.Now()
	local := daemonapi.FleetRow{Key: "m1", Session: store.Session{
		Ref: store.Ref{Machine: "mac", Engine: "claude", NativeID: "n1"}, ManagedID: "m1",
		Title: "before", CWD: "/repo", Updated: now, Status: store.StatusCompleted,
	}}
	changed := local
	changed.Title = "after"
	d := &fakeDaemon{feeds: map[string][]daemonapi.FleetFeedMessage{
		daemonapi.FleetSourceLocal: {
			{Source: daemonapi.FleetSourceLocal, Full: true, Status: "本机 · mac", Rows: []daemonapi.FleetRow{local}},
			{Source: daemonapi.FleetSourceLocal, Upsert: []daemonapi.FleetRow{changed}},
		},
		daemonapi.FleetSourceRemote: {
			{Source: daemonapi.FleetSourceRemote, Full: true, Status: "网关",
				Rows: []daemonapi.FleetRow{{Key: "r:linux:codex:n2", Session: store.Session{
					Ref:   store.Ref{Machine: "linux", Engine: "codex", NativeID: "n2"},
					Title: "remote", CWD: "/srv", Updated: now, Status: store.StatusCompleted,
				}}}},
			{Source: daemonapi.FleetSourceRemote, Full: true, Status: "网关"},
		},
	}}
	s := &Sessions{
		cfg: config.Config{Machine: "mac"}, conversations: d,
		prefs: uiPrefs{Initialized: true, ReadAt: map[string]time.Time{}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := make(chan SessionsUpdate, 8)
	go func() {
		_ = s.FollowSessions(ctx, func(u SessionsUpdate) error {
			updates <- u
			return nil
		})
	}()

	// The local delta and the remote clear may arrive in either order.
	// Only the delta carries Changed, while a full remote snapshot can be
	// the update that finally leaves just the changed local row.
	var sawDelta, sawFinal bool
	deadline := time.After(5 * time.Second)
	for !sawDelta || !sawFinal {
		select {
		case u := <-updates:
			if !u.Full {
				if !slices.Equal(u.Changed, []string{"m1"}) {
					t.Fatalf("wrong changed keys: %v", u.Changed)
				}
				sawDelta = true
			}
			if len(u.Rows) == 1 && u.Rows[0].Key == "m1" && u.Rows[0].Title == "after" && u.Status == "本机 · mac · 网关" {
				sawFinal = true
			}
		case <-deadline:
			t.Fatalf("local delta=%v, remote cleared=%v", sawDelta, sawFinal)
		}
	}
}

func TestEnginesForConvertsTheDaemonCatalog(t *testing.T) {
	d := &fakeDaemon{engines: []daemonapi.FleetEngine{{
		ID: "claude", Name: "Claude Code", Models: []string{"m1", "m2"},
		DefaultModel: "m1", Efforts: []string{"low", "high"},
	}}}
	s := &Sessions{state: testState(t), cfg: config.Config{Machine: "mac"}, conversations: d, prefs: uiPrefs{}}
	list, err := s.EnginesFor(context.Background(), "cloud")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != "claude" || list[0].DefaultModel != "m1" ||
		len(list[0].Models) != 2 || len(list[0].Efforts) != 2 {
		t.Fatalf("engines = %+v", list)
	}
	if len(s.CachedEngines()) != 0 {
		t.Fatal("another machine's catalog became this machine's cache")
	}
}

func TestNewSessionSendsTheMachineAndKeepsTheRoute(t *testing.T) {
	d := &fakeDaemon{newResult: daemonapi.FleetSendResult{
		Key: "r:cloud:claude:n1", Mode: "started", ManagedID: "m1", Kind: "remote",
	}}
	s := &Sessions{cfg: config.Config{Machine: "mac"}, conversations: d, prefs: uiPrefs{}}
	result, err := s.NewSession(context.Background(), NewSessionRequest{
		Engine: "claude", Machine: "cloud", Dir: "/srv/cloud", Text: "hello", Model: "m1", Interactive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !d.newReq.Interactive || d.newReq.Machine != "cloud" || d.newReq.Dir != "/srv/cloud" || d.newReq.Text != "hello" {
		t.Fatalf("request = %+v", d.newReq)
	}
	if result.Key != "r:cloud:claude:n1" || result.ManagedID != "m1" {
		t.Fatalf("result = %+v", result)
	}
	r, ok := s.route(result.Key)
	if !ok || r.kind != routeRemote || r.managed != "m1" || r.native != "n1" {
		t.Fatalf("route = %+v, ok = %v", r, ok)
	}
}

func TestSendLetsTheDaemonDecideAndUpdatesTheRoute(t *testing.T) {
	d := &fakeDaemon{newResult: daemonapi.FleetSendResult{
		Key: "c:claude:n1", Mode: "started", Kind: "managed", ManagedID: "m2",
	}}
	s := &Sessions{cfg: config.Config{Machine: "mac"}, conversations: d, prefs: uiPrefs{}}
	s.routes = map[string]route{"c:claude:n1": {kind: routeLocal, engine: "claude", native: "n1"}}
	result, err := s.Send(context.Background(), SendRequest{Key: "c:claude:n1", Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if d.send.Text != "hi" || result.Key != "c:claude:n1" {
		t.Fatalf("send = %+v, result = %+v", d.send, result)
	}
	r, _ := s.route("c:claude:n1")
	if r.kind != routeManaged || r.managed != "m2" {
		t.Fatalf("route = %+v", r)
	}
}

func TestCorrectUnreadAsksTheDaemonForLocalEvents(t *testing.T) {
	now := time.Now()
	read := now.Add(-24 * time.Hour)
	d := &fakeDaemon{last: []daemonapi.FleetEventTime{{Engine: "codex", NativeID: "n1", At: read}}}
	s := &Sessions{
		cfg: config.Config{Machine: "mac"}, conversations: d,
		prefs: uiPrefs{Initialized: true, ReadAt: map[string]time.Time{"c:codex:n1": read}},
	}
	rows := []model.Session{{Key: "c:codex:n1", Updated: now, Unread: true}}
	routes := map[string]route{"c:codex:n1": {kind: routeLocal, engine: "codex", native: "n1"}}

	s.correctUnread(context.Background(), rows, routes)

	if len(d.lastKeys) != 1 || d.lastKeys[0].NativeID != "n1" {
		t.Fatalf("asked for %+v", d.lastKeys)
	}
	if rows[0].Unread || !rows[0].Updated.Equal(read) {
		t.Fatalf("row = %+v, want the event time and no unread dot", rows[0])
	}
}

func TestArchiveFallsBackToPrefsOnlyForUnknownKeys(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d := &fakeDaemon{}
	s := &Sessions{
		state: testState(t),
		cfg:   config.Config{Machine: "mac"}, conversations: d,
		routes: map[string]route{"m1": {kind: routeManaged, managed: "m1"}},
		prefs:  uiPrefs{Initialized: true},
	}
	if err := s.SetArchived(context.Background(), "m1", true); err != nil {
		t.Fatal(err)
	}
	if len(d.archived) != 1 || !d.archived[0] {
		t.Fatalf("daemon archive = %+v", d.archived)
	}
	if err := s.SetArchived(context.Background(), "unknown", true); err != nil {
		t.Fatal(err)
	}
	if len(d.archived) != 1 {
		t.Fatal("an unknown key was sent to the daemon")
	}
	if !s.prefs.Archived["unknown"] {
		t.Fatal("the unknown key was not kept in prefs")
	}
}

func TestFollowOrdersPositionedEventsAcrossPages(t *testing.T) {
	at := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	result := engine.Event{Type: engine.TypeToolResult, Position: 2, Time: at, Text: "result"}
	call := engine.Event{Type: engine.TypeToolUse, Position: 1, Time: at.Add(time.Second), Text: "call"}
	live := engine.Event{Type: engine.TypeAssistant, Time: at.Add(-time.Second), Text: "live"}
	d := &fakeDaemon{updates: []daemonapi.ConversationUpdate{
		{Reset: true, Events: []engine.Event{result}},
		{Events: []engine.Event{live, call}},
	}}
	s := &Sessions{conversations: d}
	var got [][]string
	if err := s.Follow(context.Background(), "agy:n1", func(_ bool, events []engine.Event) {
		var texts []string
		for _, event := range events {
			texts = append(texts, event.Text)
		}
		got = append(got, texts)
	}); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"result"}, {"call", "result", "live"}}
	if !slices.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Fatalf("updates = %v, want %v", got, want)
	}
}

func TestEventsSendsRemoteKeysThroughTheDaemon(t *testing.T) {
	d := &fakeDaemon{}
	s := &Sessions{
		cfg: config.Config{Machine: "mac"}, conversations: d,
		routes: map[string]route{"r:cloud:claude:n1": {kind: routeRemote, machine: "cloud"}},
		prefs:  uiPrefs{},
	}
	events, err := s.Events(context.Background(), "r:cloud:claude:n1")
	if err != nil {
		t.Fatal(err)
	}
	if d.readKey != "r:cloud:claude:n1" || len(events) != 1 || events[0].Text != "remote" {
		t.Fatalf("read key = %q, events = %+v", d.readKey, events)
	}
}

func TestDaemonErrorsReachTheWindow(t *testing.T) {
	d := &fakeDaemon{err: errors.New("daemon is down")}
	s := &Sessions{cfg: config.Config{Machine: "mac"}, conversations: d, prefs: uiPrefs{}}
	if _, err := s.EnginesFor(context.Background(), ""); err == nil {
		t.Fatal("a daemon error was hidden")
	}
}

func TestReadMarksPersistWithoutMovingBackward(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	db := testState(t)
	s := &Sessions{state: db, prefs: uiPrefs{Initialized: true}}
	now := time.Now().Truncate(time.Second)
	ctx := context.Background()
	if err := s.MarkRead(ctx, map[string]time.Time{"a": now, "b": now}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRead(ctx, map[string]time.Time{"a": now.Add(-time.Minute), "b": now.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	marks := savedPrefs(t, db).ReadAt
	if !marks["a"].Equal(now) || !marks["b"].Equal(now.Add(time.Minute)) {
		t.Fatalf("unexpected persisted timestamps: %v", marks)
	}
}

func TestListAdoptsTheGatewaysReadMarks(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	at := time.Now().Add(-time.Hour)
	const key = "r:cloud:claude:n1"
	d := &fakeDaemon{list: daemonapi.FleetList{Rows: []daemonapi.FleetRow{{
		Key: key,
		Session: store.Session{
			Ref: store.Ref{Machine: "cloud", Engine: "claude", NativeID: "n1"}, Updated: at,
		},
	}}}}
	// The gateway already holds the read mark: the row is not unread here,
	// even though this window has never opened it.
	d.list.Rows[0].ReadAt = at
	s := &Sessions{
		state: testState(t),
		cfg:   config.Config{Machine: "mac"}, conversations: d, routes: map[string]route{},
		prefs: uiPrefs{Initialized: true},
	}
	rows, err := s.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Unread {
		t.Fatalf("rows = %+v, want one already read", rows)
	}
	if got := s.prefs.ReadAt[key]; !got.Equal(at) {
		t.Fatalf("prefs read mark = %v, want %v", got, at)
	}
}

// sharingDaemon records the marks the window sends to the gateway.
type sharingDaemon struct {
	*fakeDaemon
	shared chan map[string]time.Time
}

func (d *sharingDaemon) MarkRead(_ context.Context, marks map[string]time.Time) error {
	d.shared <- marks
	return nil
}

func TestListSharesLocalReadMarksTheGatewayDoesNotHave(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	at := time.Now().Add(-time.Hour)
	const key = "r:cloud:claude:n1"
	d := &sharingDaemon{
		fakeDaemon: &fakeDaemon{list: daemonapi.FleetList{Rows: []daemonapi.FleetRow{{
			Key: key,
			Session: store.Session{
				Ref: store.Ref{Machine: "cloud", Engine: "claude", NativeID: "n1"}, Updated: at,
			},
		}}}},
		shared: make(chan map[string]time.Time, 4),
	}
	s := &Sessions{
		cfg: config.Config{Machine: "mac"}, conversations: d, routes: map[string]route{},
		prefs: uiPrefs{Initialized: true, ReadAt: map[string]time.Time{key: at}},
	}
	if _, err := s.List(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case marks := <-d.shared:
		if !marks[key].Equal(at) {
			t.Fatalf("shared %v, want %s at %v", marks, key, at)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the local read mark was not shared")
	}
}

type delayedReceiptDaemon struct {
	*fakeDaemon
	writes, reads int
}

func (d *delayedReceiptDaemon) Send(ctx context.Context, p daemonapi.FleetSend) (daemonapi.FleetSendResult, error) {
	d.writes++
	return d.fakeDaemon.Send(ctx, p)
}

func (d *delayedReceiptDaemon) NewSession(ctx context.Context, p daemonapi.FleetNewSession) (daemonapi.FleetSendResult, error) {
	d.writes++
	return d.fakeDaemon.NewSession(ctx, p)
}

func (d *delayedReceiptDaemon) SendReceipt(_ context.Context, p daemonapi.FleetSendReceipt) (store.SendReceipt, error) {
	d.reads++
	if d.reads == 1 {
		return store.SendReceipt{State: store.SendPending}, nil
	}
	if p.RequestID != "same-request" || p.Key != d.send.Key {
		return store.SendReceipt{State: store.SendRejected, Failure: "wrong receipt"}, nil
	}
	return store.SendReceipt{State: store.SendAccepted, Result: []byte(`{"key":"k","turn_id":"t","kind":"managed","mode":"started"}`)}, nil
}

func TestDelayedReceiptDoesNotResend(t *testing.T) {
	for _, create := range []bool{false, true} {
		d := &delayedReceiptDaemon{fakeDaemon: &fakeDaemon{err: store.ErrSendUnknown}}
		s := &Sessions{conversations: d}
		var result SendResult
		var err error
		if create {
			result, err = s.NewSession(t.Context(), NewSessionRequest{RequestID: "same-request"})
		} else {
			result, err = s.Send(t.Context(), SendRequest{Key: "k", RequestID: "same-request"})
		}
		if err != nil || result.TurnID != "t" || d.writes != 1 || d.reads != 2 {
			t.Errorf("create=%v got=%+v writes=%d reads=%d err=%v", create, result, d.writes, d.reads, err)
		}
	}
}

func TestReceiptRecoveryRejectsOtherSessionsAndExplicitFailures(t *testing.T) {
	d := &delayedReceiptDaemon{fakeDaemon: &fakeDaemon{err: store.ErrSendUnknown}}
	s := &Sessions{conversations: d}
	req := SendRequest{Key: "different", RequestID: "same-request"}
	if result, err := s.Send(t.Context(), req); !errors.Is(err, store.ErrSendUnknown) || result.Key != "" || d.writes != 1 || d.reads != 2 {
		t.Fatalf("unrelated receipt accepted: %+v %v writes=%d reads=%d", result, err, d.writes, d.reads)
	}
	d.err = errors.New("permission denied")
	if _, err := s.Send(t.Context(), req); err != d.err || d.writes != 2 || d.reads != 2 {
		t.Fatal("explicit rejection must not be retried")
	}
	d.err = store.ErrSendUnknown
	if _, err := s.NewSession(t.Context(), NewSessionRequest{Machine: "remote", RequestID: "same-request"}); err != d.err || d.writes != 3 || d.reads != 2 {
		t.Fatal("remote creation must not consume a local receipt")
	}
}

func TestVerifySendOnlyReadsReceipts(t *testing.T) {
	d := &delayedReceiptDaemon{fakeDaemon: &fakeDaemon{}}
	d.send.Key = "k"
	s := &Sessions{conversations: d}
	result, err := s.VerifySend(t.Context(), "k", "same-request")
	if err != nil || result.TurnID != "t" || d.writes != 0 || d.reads != 2 {
		t.Fatal(result, err, d.writes, d.reads)
	}
	if _, err = s.VerifySend(t.Context(), "k", "wrong-request"); err == nil || errors.Is(err, store.ErrSendUnknown) || d.writes != 0 {
		t.Fatal(err, d.writes)
	}
}

func TestFollowSessionsDefersRemoteUntilLocalSnapshot(t *testing.T) {
	for _, empty := range []bool{true, false} {
		s := &Sessions{conversations: &fakeDaemon{}, cfg: config.Config{Machine: "mac"}, prefs: uiPrefs{Initialized: true, ReadAt: map[string]time.Time{}}}
		remote := daemonapi.FleetRow{Key: "r:linux:codex:r1", Session: store.Session{Ref: store.Ref{Machine: "linux", Engine: "codex", NativeID: "r1"}}}
		var updates []SessionsUpdate
		push := func(name string, msg daemonapi.FleetFeedMessage) {
			t.Helper()
			if err := s.applyFeed(t.Context(), name, msg, func(u SessionsUpdate) error { updates = append(updates, u); return nil }); err != nil {
				t.Fatal(err)
			}
		}
		push(daemonapi.FleetSourceRemote, daemonapi.FleetFeedMessage{Full: true, Rows: []daemonapi.FleetRow{remote}, InventoryChanged: true})
		remote.Title = "changed"
		push(daemonapi.FleetSourceRemote, daemonapi.FleetFeedMessage{Upsert: []daemonapi.FleetRow{remote}})
		if len(updates) != 0 {
			t.Fatalf("published gateway before local: %v", updates)
		}
		push(daemonapi.FleetSourceLocal, daemonapi.FleetFeedMessage{Error: "offline"})
		if len(updates) != 1 || updates[0].Err == "" || updates[0].LocalSnapshot || len(updates[0].Rows) != 0 {
			t.Fatal("failed local read counted as ready")
		}
		msg := daemonapi.FleetFeedMessage{Full: true}
		if !empty {
			msg.Rows = []daemonapi.FleetRow{{Key: "m1", Session: store.Session{Ref: store.Ref{Machine: "mac", Engine: "codex", NativeID: "l1"}}}}
		}
		push(daemonapi.FleetSourceLocal, msg)
		if len(updates) != 2 || !updates[1].LocalSnapshot || !updates[1].InventoryChanged || len(updates[1].Rows) != 1+len(msg.Rows) || updates[1].Rows[0].Title != "changed" {
			t.Fatalf("unexpected first snapshot: %+v", updates)
		}
	}
}
