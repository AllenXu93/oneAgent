//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/gateway"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/httpsink"
	"github.com/AllenXu93/oneAgent/store/local"
)

// fakeFleetRemote is the gateway with canned answers.
type fakeFleetRemote struct {
	rows     []store.Session
	archived []store.Session
	machine  store.MachineInfo
	machines []store.MachineStatus
	usage    []store.UsageRow
	groups   []store.WorkspaceGroup
	merged   []string
	receipt  string
	commands []store.Command
	reads    []fleet.ReadParams
	page     func(fleet.ReadParams) (store.Transcript, error)
}

func (f *fakeFleetRemote) Workspaces(context.Context) ([]store.WorkspaceGroup, error) {
	return f.groups, nil
}

func (f *fakeFleetRemote) MergeWorkspaces(_ context.Context, ids []string, _ string) (store.WorkspaceGroup, error) {
	f.merged = ids
	for _, group := range f.groups {
		if group.ID == ids[0] {
			return group, nil
		}
	}
	return store.WorkspaceGroup{}, nil
}

func (f *fakeFleetRemote) List(_ context.Context, q store.SessionQuery) ([]store.Session, int, error) {
	if q.Archived {
		return f.archived, len(f.archived), nil
	}
	return f.rows, len(f.rows), nil
}

func (f *fakeFleetRemote) Read(_ context.Context, p fleet.ReadParams) (store.Transcript, error) {
	f.reads = append(f.reads, p)
	if f.page != nil {
		return f.page(p)
	}
	return store.Transcript{Events: []engine.Event{{Type: engine.TypeAssistant, Text: "remote"}}}, nil
}

func (f *fakeFleetRemote) Machine(context.Context, string) (store.MachineInfo, error) {
	return f.machine, nil
}

func (f *fakeFleetRemote) Machines(context.Context) ([]store.MachineStatus, error) {
	return f.machines, nil
}

func (f *fakeFleetRemote) Usage(context.Context, store.UsageOptions) ([]store.UsageRow, error) {
	return f.usage, nil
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
		cfg: config.Config{Machine: "mac"}, manager: manager, db: db,
		remote: remote, remoteOn: true, remoteURL: "https://gateway.test",
		conversations: newConversations(manager, db),
		routes:        map[string]fleetRoute{}, rows: map[string]store.Session{},
		localFeed: newWakeFeed(), remoteFeed: newWakeFeed(),
		gwWake:    make(chan struct{}, 1),
		gwWatches: map[string]*remoteWatch{},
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

// A remote transcript is downloaded once; a later read asks for what was
// appended since its cursor instead of the whole conversation again. The turns
// are numbered over the joined transcript, not over one page.
func TestFleetReadsARemoteTranscriptByCursor(t *testing.T) {
	first := time.Unix(100, 0)
	all := []engine.Event{
		{Time: first, Type: engine.TypeUser, Text: "u1"},
		{Time: first.Add(time.Second), Type: engine.TypeAssistant, Text: "a1"},
		{Time: first.Add(2 * time.Second), Type: engine.TypeUser, Text: "u2"},
	}
	remote := &fakeFleetRemote{rows: []store.Session{{
		Ref: store.Ref{Machine: "cloud", Engine: "claude", NativeID: "n9"},
		CWD: "/srv", Status: store.StatusCompleted, Updated: first,
	}}}
	remote.page = func(p fleet.ReadParams) (store.Transcript, error) {
		page := []engine.Event{}
		next := p.After
		for i, e := range all {
			if id := int64(i + 1); id > p.After {
				page = append(page, e)
				next = id
			}
		}
		return store.Transcript{Events: page, Next: next}, nil
	}
	f, _ := newTestFleet(t, remote)
	if _, err := f.List(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitRemote(t, f)
	if _, err := f.List(context.Background()); err != nil {
		t.Fatal(err)
	}

	transcript, err := f.Read(context.Background(), "r:cloud:claude:n9")
	if err != nil {
		t.Fatal(err)
	}
	if len(transcript.Events) != 3 || transcript.Events[0].Turn != 1 || transcript.Events[2].Turn != 2 {
		t.Fatalf("transcript = %+v", transcript.Events)
	}
	if _, err = f.Read(context.Background(), "r:cloud:claude:n9"); err != nil {
		t.Fatal(err)
	}
	if len(remote.reads) != 2 {
		t.Fatalf("reads = %+v", remote.reads)
	}
	if remote.reads[0].After != 0 || !remote.reads[0].SkipCanonical || !remote.reads[0].Raw {
		t.Fatalf("first read = %+v", remote.reads[0])
	}
	if remote.reads[1].After != 3 || !remote.reads[1].SkipCanonical {
		t.Fatalf("second read = %+v", remote.reads[1])
	}
}

// A server that replaced the transcript (a reparse gives its events new row
// ids) returns the history again under the old cursor. The kept copy starts
// over instead of holding the conversation twice.
func TestFleetReadStartsOverAfterAReparse(t *testing.T) {
	first := time.Unix(100, 0)
	all := []engine.Event{
		{Time: first, Type: engine.TypeUser, Text: "u1"},
		{Time: first.Add(time.Second), Type: engine.TypeAssistant, Text: "a1"},
	}
	remote := &fakeFleetRemote{rows: []store.Session{{
		Ref: store.Ref{Machine: "cloud", Engine: "claude", NativeID: "n9"},
		CWD: "/srv", Status: store.StatusCompleted, Updated: first,
	}}}
	remote.page = func(p fleet.ReadParams) (store.Transcript, error) {
		return store.Transcript{Events: all, Next: 2}, nil
	}
	f, _ := newTestFleet(t, remote)
	if _, err := f.List(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitRemote(t, f)
	if _, err := f.List(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Read(context.Background(), "r:cloud:claude:n9"); err != nil {
		t.Fatal(err)
	}

	// The re-inserted events sit above the cursor but replay the history.
	transcript, err := f.Read(context.Background(), "r:cloud:claude:n9")
	if err != nil {
		t.Fatal(err)
	}
	if len(transcript.Events) != 2 {
		t.Fatalf("transcript = %+v", transcript.Events)
	}
	if len(remote.reads) != 3 || remote.reads[1].After != 2 || remote.reads[2].After != 0 {
		t.Fatalf("reads = %+v", remote.reads)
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

// Inspect what actually reached the CLI, independently of the durable path
// references retained in the worker transcript.
func claudeReceivedImages(prompt string, expected ...[]byte) bool {
	data, err := os.ReadFile(os.Getenv("FAKE_ARGS") + ".stdin")
	var input struct {
		Message struct {
			Content []struct {
				Type, Text string
				Source     struct{ Data []byte }
			}
		}
	}
	if err != nil || json.Unmarshal(data, &input) != nil {
		return false
	}
	blocks := input.Message.Content
	if len(blocks) != 1+len(expected) || !strings.HasSuffix(blocks[0].Text, prompt) {
		return false
	}
	for i, want := range expected {
		if blocks[i+1].Type != "image" || !bytes.Equal(blocks[i+1].Source.Data, want) {
			return false
		}
	}
	return true
}

func TestFleetNewLocalSessionWithOnlyImage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	bin := filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, []byte(fakecli.Claude), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_CLAUDE", bin)
	t.Setenv("FAKE_ARGS", filepath.Join(dir, "args"))
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	imagePath := filepath.Join(dir, "image.png")
	if err := os.WriteFile(imagePath, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	cached, err := engine.SaveImage(data.Bytes(), "image/png")
	if err != nil {
		t.Fatal(err)
	}

	f, _ := newTestFleet(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := f.NewSession(ctx, FleetNewSession{
		Engine: "claude", Dir: dir, Images: []string{imagePath},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = f.manager.Stop(ctx, out.ManagedID) }()

	waitFor(t, ctx, "测试引擎收到了图片内容", func() bool {
		tr, err := f.manager.Read(ctx, session.ReadParams{ID: out.ManagedID})
		if err != nil {
			return false
		}
		for _, e := range tr.Events {
			if e.Type == engine.TypeUser && strings.Contains(e.Text, cached) && claudeReceivedImages(engine.ImageOnlyPrompt, data.Bytes()) {
				return true
			}
		}
		return false
	})
}

func TestFleetNewSessionOnARemoteMachineDispatchesARun(t *testing.T) {
	receipt, _ := json.Marshal(session.Session{ID: "m1", Machine: "cloud", Engine: "claude", NativeID: "n1"})
	remote := &fakeFleetRemote{
		receipt: string(receipt),
		rows: []store.Session{{
			Ref:       store.Ref{Machine: "cloud", Engine: "claude", NativeID: "n1"},
			ManagedID: "m1", CWD: "/srv", Status: store.StatusInProgress, Updated: time.Now(),
		}},
	}
	f, _ := newTestFleet(t, remote)
	result, err := f.NewSession(context.Background(), FleetNewSession{
		Engine: "claude", Machine: "cloud", Dir: "/srv", Text: "hello", Model: "m1", Interactive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(remote.commands) != 1 {
		t.Fatalf("commands = %+v", remote.commands)
	}
	command := remote.commands[0]
	if command.Kind != "run" || command.Engine != "claude" || command.CWD != "/srv" ||
		!command.Interactive || command.Prompt != "hello" || command.Model != "m1" {
		t.Fatalf("command = %+v", command)
	}
	if result.Key != "r:cloud:claude:n1" || result.ManagedID != "m1" || result.Kind != "remote" {
		t.Fatalf("result = %+v", result)
	}
	if r, ok := f.route(result.Key); !ok || r.kind != fleetRemote {
		t.Fatalf("route = %+v, ok = %v", r, ok)
	}
}

// A remote new conversation can register its directory as a workspace on the
// remote machine; the run command carries the name so the remote daemon
// creates it before starting.
func TestFleetNewSessionCreatesAWorkspaceOnARemoteMachine(t *testing.T) {
	receipt, _ := json.Marshal(session.Session{ID: "m2", Machine: "cloud", Engine: "claude", NativeID: "n2"})
	remote := &fakeFleetRemote{
		receipt: string(receipt),
		rows: []store.Session{{
			Ref:       store.Ref{Machine: "cloud", Engine: "claude", NativeID: "n2"},
			ManagedID: "m2", CWD: "/srv/new", Status: store.StatusInProgress, Updated: time.Now(),
		}},
	}
	f, _ := newTestFleet(t, remote)
	if _, err := f.NewSession(context.Background(), FleetNewSession{
		Engine: "claude", Machine: "cloud", Dir: "relative", CreateWorkspace: "demo", Text: "hello",
	}); err == nil {
		t.Fatal("a relative directory created a workspace on the remote machine")
	}
	if _, err := f.NewSession(context.Background(), FleetNewSession{
		Engine: "claude", Machine: "cloud", Dir: "/srv/new", CreateWorkspace: "demo", Text: "hello",
	}); err != nil {
		t.Fatal(err)
	}
	if len(remote.commands) != 1 {
		t.Fatalf("commands = %+v", remote.commands)
	}
	if command := remote.commands[0]; command.Kind != "run" || command.CWD != "/srv/new" ||
		command.CreateWorkspace != "demo" || command.Workspace != "" {
		t.Fatalf("command = %+v", command)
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

func TestFleetSendsImageOnlyMessage(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(fakecli.Claude), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("FAKE_ARGS", filepath.Join(dir, "args"))
	var pngData bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 600, 600))); err != nil {
		t.Fatal(err)
	}
	imageData := pngData.Bytes()
	if len(imageData) <= 1<<20 {
		t.Fatal("fixture must exceed the old wire limit")
	}
	imagePath := filepath.Join(dir, "photo.png")
	if err := os.WriteFile(imagePath, imageData, 0600); err != nil {
		t.Fatal(err)
	}

	for _, remote := range []bool{false, true} {
		name := "local"
		if remote {
			name = "remote through gateway"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			client, manager, machine := imageTestFleet(t, ctx, remote)
			result, err := client.NewSession(ctx, FleetNewSession{
				Engine: "claude", Dir: dir, Machine: machine, Images: []string{imagePath},
			})
			if err != nil {
				t.Fatalf("new image-only session: %v", err)
			}
			if result.Key == "" {
				t.Fatal("new session did not appear in the list")
			}

			checkImage := func(prompt string) {
				waitFor(t, ctx, "图片进入会话", func() bool {
					tr, err := manager.Read(ctx, session.ReadParams{ID: result.ManagedID})
					if err != nil {
						return false
					}
					var path string
					for _, event := range tr.Events {
						switch {
						case event.Type == engine.TypeUser && strings.HasPrefix(event.Text, prompt):
							var ok bool
							_, path, ok = strings.Cut(event.Text, "\n- ")
							if !ok || (remote && path == imagePath) {
								t.Fatalf("attachment did not reach the engine under the expected path: %q", event.Text)
							}
						case event.Type == engine.TypeAssistant && path != "" && claudeReceivedImages(prompt, imageData):
							got, err := os.ReadFile(path)
							if err != nil || !bytes.Equal(got, imageData) {
								t.Fatalf("image content differs on the destination: %v", err)
							}
							return true
						}
					}
					return false
				})
			}
			checkImage(engine.ImageOnlyPrompt)

			waitFor(t, ctx, "会话可续聊", func() bool {
				_, _ = client.List(ctx)
				_, _, ok := client.lookup(result.Key)
				return ok
			})
			if _, err := client.Send(ctx, FleetSend{
				Key: result.Key, Text: "look again", Images: []string{imagePath},
			}); err != nil {
				t.Fatalf("continue with image: %v", err)
			}
			checkImage("look again")
		})
	}
}

func imageTestFleet(t *testing.T, ctx context.Context, remote bool) (*Fleet, *session.Manager, string) {
	t.Helper()
	if !remote {
		f, _ := newTestFleet(t, nil)
		return f, f.manager, "mac"
	}
	db := memstore.New()
	if err := db.Heartbeat(ctx, "gpu"); err != nil {
		t.Fatal(err)
	}
	gw, err := gateway.New(gateway.Options{
		Store: db, Mode: gateway.ModeTailnet,
		Tokens: map[string]gateway.Token{
			"control": {Secret: "test-control", Control: true},
			"ingest":  {Secret: "test-ingest", Ingest: true, Machine: "gpu"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(gw)
	t.Cleanup(server.Close)
	sink, err := httpsink.Open(httpsink.Options{URL: server.URL, Token: "test-ingest", Machine: "gpu"})
	if err != nil {
		t.Fatal(err)
	}
	target := newMachine(t, sink, "gpu")
	target.d.sink = sink
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		published := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = target.d.commandsOnce(ctx)
				if published {
					continue
				}
				rows, _ := target.d.sessions.List(ctx, session.ListOptions{})
				for _, row := range rows {
					if row.NativeID != "" {
						native := store.Session{
							Ref: store.Ref{Machine: "gpu", Engine: row.Engine, NativeID: row.NativeID},
							CWD: row.CWD, ManagedID: row.ID, Updated: row.Updated,
							Status: store.StatusInProgress,
						}
						key := local.Key{Engine: row.Engine, NativeID: row.NativeID}
						step := local.Step{Path: row.NativeID + ".jsonl", Complete: true, Updated: row.Updated, Meta: engine.SessionMeta{CWD: row.CWD}}
						if target.d.db.Commit(ctx, key, step) == nil {
							published = db.WriteBatch(ctx, native, nil) == nil
						}
					}
				}
			}
		}
	}()
	t.Cleanup(func() { <-done })
	client, err := gatewayclient.Open(gatewayclient.Options{URL: server.URL, Token: "test-control"})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := newTestFleet(t, client)
	return f, target.d.sessions, "gpu"
}

func TestRemoteSettingsChangedAddressRequiresToken(t *testing.T) {
	f, _ := newTestFleet(t, &fakeFleetRemote{})
	f.cfgPath = filepath.Join(t.TempDir(), "config.toml")
	f.remoteToken = "saved"
	for _, enabled := range []bool{false, true} {
		st, err := f.SetRemote(RemoteSettingsChange{URL: "https://other.test", Enabled: enabled})
		if err == nil || st.URL != "https://gateway.test" || f.remoteAddress() != st.URL {
			t.Fatal("moved saved token to a different server")
		}
	}
}

// Turning remote mode off keeps the server and token in the config file, stops
// the gateway rows from reaching the window, and turning it back on needs no
// token again.
func TestFleetRemoteSettingsSwitchOffAndOn(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	f, _ := newTestFleet(t, &fakeFleetRemote{rows: []store.Session{{
		Ref: store.Ref{Machine: "cloud", Engine: "claude", NativeID: "n9"},
		CWD: "/srv", Status: store.StatusCompleted, Updated: time.Now(),
	}}})
	f.cfgPath = cfgPath
	f.remoteToken = "tok"

	if _, err := f.List(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitRemote(t, f)
	if rows, _, _ := f.remoteFeedRows(); len(rows) != 1 {
		t.Fatalf("rows before = %+v", rows)
	}

	st, err := f.SetRemote(RemoteSettingsChange{Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	if st.Enabled || st.URL != "https://gateway.test" || !st.TokenSet {
		t.Fatalf("settings = %+v", st)
	}
	if rows, status, errText := f.remoteFeedRows(); len(rows) != 0 || status != "" || errText != "" {
		t.Fatalf("rows after = %+v, status = %q, error = %q", rows, status, errText)
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RemoteEnabled() || cfg.Remote.URL != "https://gateway.test" || cfg.Remote.Token != "tok" {
		t.Fatalf("saved remote = %+v", cfg.Remote)
	}

	// Enabling again reuses the stored server and token.
	st, err = f.SetRemote(RemoteSettingsChange{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || !st.TokenSet || st.URL != "https://gateway.test" {
		t.Fatalf("settings after enabling = %+v", st)
	}
	if f.remoteClient() == nil {
		t.Fatal("remote client is missing after enabling")
	}
}

// A row's machine workspace key finds the server workspace it belongs to, so the
// window can group this machine's rows with the other machines' rows, and a merge
// asked for by the app reaches the gateway.
func TestFleetRowsCarryTheServerWorkspace(t *testing.T) {
	const key = "git:example.com/oneagent"
	group := store.WorkspaceGroup{
		ID: "ws_abc", Name: "oneAgent", Repo: "example.com/oneagent",
		Members: []store.WorkspaceRef{{Machine: "cloud", Key: key}},
	}
	remote := &fakeFleetRemote{
		rows: []store.Session{{
			Ref: store.Ref{Machine: "cloud", Engine: "claude", NativeID: "n9"},
			CWD: "/srv/oneAgent", Workspace: "oneAgent", WorkspaceID: key,
			Status: store.StatusCompleted, Updated: time.Now(),
		}},
		groups: []store.WorkspaceGroup{group},
	}
	f, _ := newTestFleet(t, remote)
	if _, err := f.List(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitRemote(t, f)
	list, err := f.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Rows) != 1 || list.Rows[0].WorkspaceGroup != "oneAgent" || list.Rows[0].WorkspaceGroupID != "ws_abc" {
		t.Fatalf("rows = %+v", list.Rows)
	}

	if _, err = f.MergeWorkspaces(context.Background(), []string{"ws_abc", "ws_def"}, "oneAgent"); err != nil {
		t.Fatal(err)
	}
	if len(remote.merged) != 2 || remote.merged[1] != "ws_def" {
		t.Fatalf("merged = %v", remote.merged)
	}
	groups, err := f.WorkspaceGroups(context.Background())
	if err != nil || len(groups) != 1 || groups[0].ID != "ws_abc" {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
}

// A row uploaded before its machine reported a workspace registry still
// belongs to the server workspace whose directory on that machine holds its
// cwd. The deepest directory wins.
func TestRowsWithoutWorkspaceArePlacedByTheirMachinesDirectory(t *testing.T) {
	f := &Fleet{cfg: config.Config{Machine: "macbook"}}
	f.remoteGroups = []store.WorkspaceGroup{{
		ID: "ws_1", Name: "senate",
		Members: []store.WorkspaceRef{
			{Machine: "cloud", Key: "git:github.com/x/senate", Name: "senate", Path: "/home/ubuntu/workspace/senate"},
			{Machine: "cloud", Key: "name:inner", Name: "inner", Path: "/home/ubuntu/workspace/senate/inner"},
		},
	}}
	rows := []store.Session{
		{Ref: store.Ref{Machine: "cloud", Engine: "claude", NativeID: "a"}, CWD: "/home/ubuntu/workspace/senate/tests"},
		{Ref: store.Ref{Machine: "cloud", Engine: "claude", NativeID: "b"}, CWD: "/home/ubuntu/workspace/senate/inner/pkg"},
		{Ref: store.Ref{Machine: "cloud", Engine: "claude", NativeID: "c"}, CWD: "/home/ubuntu"},
	}
	out, _, _ := f.fleetRowsFrom(rows, groupsByKey(f.remoteGroups))
	if len(out) != 3 {
		t.Fatalf("rows = %+v", out)
	}
	if out[0].WorkspaceGroupID != "ws_1" || out[0].Session.WorkspaceID != "git:github.com/x/senate" || out[0].Session.Workspace != "senate" {
		t.Fatalf("outer row = %+v", out[0])
	}
	if out[1].Session.WorkspaceID != "name:inner" || out[1].WorkspaceGroupID != "ws_1" {
		t.Fatalf("deepest directory did not win: %+v", out[1].Session)
	}
	if out[2].WorkspaceGroupID != "" || out[2].Session.WorkspaceID != "" {
		t.Fatalf("an unrelated directory was placed: %+v", out[2].Session)
	}
}

func TestWorkspacePathsIndexesAllMultiDirPaths(t *testing.T) {
	f := &Fleet{cfg: config.Config{Machine: "macbook"}}
	f.remoteGroups = []store.WorkspaceGroup{{
		ID: "ws_multi", Name: "multi",
		Members: []store.WorkspaceRef{{
			Machine: "cloud",
			Key:     "name:multi",
			Name:    "multi",
			Path:    "/srv/primary",
			Paths:   []string{"/srv/primary", "/srv/secondary"},
		}},
	}}
	rows := []store.Session{
		{Ref: store.Ref{Machine: "cloud", Engine: "claude", NativeID: "s1"}, CWD: "/srv/secondary/pkg/api"},
	}
	out, _, _ := f.fleetRowsFrom(rows, groupsByKey(f.remoteGroups))
	if len(out) != 1 || out[0].WorkspaceGroupID != "ws_multi" || out[0].Session.Workspace != "multi" {
		t.Fatalf("secondary directory row was not grouped: %+v", out)
	}
}

func TestWorkspaceResolutionPriority(t *testing.T) {
	f, db := newTestFleet(t, nil)
	ctx := context.Background()
	dA, dB := t.TempDir(), t.TempDir()
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		t.Fatal(err)
	}
	wsA, err := registry.Create("wsA", dA)
	if err != nil {
		t.Fatal(err)
	}
	wsB, err := registry.CreateFromProject("wsB", "codex:p-b", []string{dB})
	if err != nil {
		t.Fatal(err)
	}
	// s1: in dA (auto wsA), overridden to wsB -> should land in wsB
	// s2: in dA (auto wsA), overridden to "none" -> should be unassigned
	// s3: outside dirs, has ProjectID "p-b" -> should map to wsB via SourceProject
	if err := db.SetWorkspaceOverride(ctx, "codex:s1", wsB.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.SetWorkspaceOverride(ctx, "codex:s2", local.WorkspaceOverrideNone); err != nil {
		t.Fatal(err)
	}
	rows := []store.Session{
		{Ref: store.Ref{Machine: f.cfg.Machine, Engine: "codex", NativeID: "s1"}, CWD: dA, Workspace: wsA.Name, WorkspaceID: wsA.ID},
		{Ref: store.Ref{Machine: f.cfg.Machine, Engine: "codex", NativeID: "s2"}, CWD: dA, Workspace: wsA.Name, WorkspaceID: wsA.ID},
		{Ref: store.Ref{Machine: f.cfg.Machine, Engine: "codex", NativeID: "s3"}, CWD: "/tmp/other", ProjectID: "p-b"},
	}
	f.applyWorkspaceResolution(ctx, rows)
	if rows[0].WorkspaceID != wsB.ID || rows[0].Workspace != "wsB" {
		t.Fatalf("s1 override to wsB failed: %+v", rows[0])
	}
	if rows[1].WorkspaceID != "" || rows[1].Workspace != "" || rows[1].WorkspaceOverride != local.WorkspaceOverrideNone {
		t.Fatalf("s2 override to none failed: %+v", rows[1])
	}
	if rows[2].WorkspaceID != wsB.ID || rows[2].Workspace != "wsB" {
		t.Fatalf("s3 native project mapping failed: %+v", rows[2])
	}
}

func TestWorkspaceDirectoryEditsRegroupExistingSessions(t *testing.T) {
	f, db := newTestFleet(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d := daemon{sessions: f.manager, log: io.Discard}
	ready := make(chan struct{})
	close(ready)
	stop, err := d.serveConversations(ctx, f.conversations, f, ready, cancel)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	client, err := ConnectConversations(ctx, Options{StateDir: f.manager.Root(), Config: f.cfg}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	first, second, third := t.TempDir(), t.TempDir(), t.TempDir()
	for id, dir := range map[string]string{"first": first, "second": second, "third": third} {
		if err := db.Commit(ctx, local.Key{Engine: "codex", NativeID: id}, local.Step{
			Path: id + ".jsonl", Complete: true, Meta: engine.SessionMeta{CWD: dir},
			Workspace: "stale", WorkspaceID: "name:stale",
		}); err != nil {
			t.Fatal(err)
		}
	}
	checkGroups := func(want map[string]string) {
		t.Helper()
		rows, err := f.localRows(ctx)
		if err != nil || len(rows) != len(want) {
			t.Fatalf("local rows = %+v, %v", rows, err)
		}
		for _, row := range rows {
			if row.Workspace != want[row.NativeID] {
				t.Fatalf("%s workspace = %q, want %q", row.NativeID, row.Workspace, want[row.NativeID])
			}
		}
	}
	req := FleetWorkspaceDirectories{Name: "project", Paths: []string{first, second}, Create: true}
	if err := client.SaveWorkspaceDirectories(ctx, req); err != nil {
		t.Fatal(err)
	}
	checkGroups(map[string]string{"first": "project", "second": "project", "third": ""})
	req.Create, req.Paths = false, []string{second, third}
	if err := client.SaveWorkspaceDirectories(ctx, req); err != nil {
		t.Fatal(err)
	}
	checkGroups(map[string]string{"first": "", "second": "project", "third": "project"})
	registered, err := client.Workspaces(ctx)
	if err != nil || len(registered) != 1 || len(registered[0].Paths) != 2 {
		t.Fatalf("registered workspaces = %+v, %v", registered, err)
	}
	for i, path := range req.Paths {
		req.Paths[i], err = filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := registered[0]; !slices.Equal(got.Paths, req.Paths) || got.Path != req.Paths[0] {
		t.Fatalf("workspace = %+v, want directories %v", got, req.Paths)
	}
}

// Both usage reports group by workspace, so the merge must too: rows for
// different workspaces in the same hour must not overwrite each other.
func TestUsageMergeKeepsProjectRowsApart(t *testing.T) {
	hour := time.Date(2026, 11, 25, 3, 0, 0, 0, time.UTC)
	remote := &fakeFleetRemote{usage: []store.UsageRow{
		{Time: hour, Machine: "mac", Engine: "claude", Model: "m", Project: "a", Calls: 1, Input: 100, Output: 10},
	}}
	f, db := newTestFleet(t, remote)
	ctx := t.Context()
	commit := func(native, workspace string, input, output int64) {
		t.Helper()
		event := engine.Event{
			Type: engine.TypeUsage, Time: hour.Add(10 * time.Minute),
			Usage:   &engine.TokenUsage{Model: "m", Input: input, Output: output},
			UsageID: "msg_" + native,
		}
		err := db.Commit(ctx, local.Key{Engine: "claude", NativeID: native}, local.Step{
			Complete: true, Events: []store.Event{{Offset: 1, Event: event}},
			Meta:      engine.SessionMeta{CWD: "/repo"},
			Workspace: workspace,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	commit("n1", "a", 100, 10) // the row the gateway already reports
	commit("n2", "b", 50, 5)   // a workspace the gateway has not seen yet

	rows, err := f.Usage(ctx, store.UsageOptions{From: hour, To: hour.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("merged %d rows, want one per project: %+v", len(rows), rows)
	}
	var calls, input, output int64
	projects := map[string]bool{}
	for _, row := range rows {
		calls, input, output = calls+row.Calls, input+row.Input, output+row.Output
		projects[row.Project] = true
	}
	if calls != 2 || input != 150 || output != 15 || !projects["a"] || !projects["b"] {
		t.Fatalf("totals calls=%d in=%d out=%d projects=%v", calls, input, output, projects)
	}
}
