package view

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/engine/driver/message"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

// fakeSource stands in for the session stores. It keeps the same shape as the
// real source: a list, per-session events, and a send that appends a turn.
type fakeSource struct {
	engineCatalog  []source.EngineInfo
	defaults       map[string]source.AgentDefaults
	mu             sync.Mutex
	rows           []model.Session
	events         map[string][]engine.Event
	steers         int
	cancels        []string
	archived       []string
	newReqs        []source.NewSessionRequest
	newErr         error
	forks          []forkCall
	compacts       []string
	compactNotes   []string
	quotaCalls     []quotaCall
	quotaReady     <-chan struct{}
	followed       []string
	attachKey      string
	attachCmd      source.AttachCommand
	theme          string
	groups         []source.WorkspaceGroup
	workspaces     []source.Workspace
	mapping        store.WorkspaceMapping
	mergedIDs      []string
	mergedName     string
	renamedFrom    string
	renamedTo      string
	notifications  *bool
	usageRows      []model.UsageRow
	listCalls      int
	workspaceSaves chan daemonapi.FleetWorkspaceDirectories
}

func (f *fakeSource) NotificationsEnabled() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.notifications == nil {
		return true
	}
	return *f.notifications
}

func (f *fakeSource) SetNotificationsEnabled(enabled bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notifications = &enabled
	return nil
}

// forkCall is one branch the window asked the source for.
type forkCall struct {
	key, prompt string
	at          engine.ForkTarget
}

// quotaCall is one quota the window asked the source for.
type quotaCall struct{ engine, machine string }

func newFakeSource(t *testing.T) *fakeSource {
	t.Helper()
	now := time.Now()
	f := &fakeSource{
		rows: []model.Session{
			{
				Key: "m:a", Engine: "claude", Title: "Fix long-context pricing",
				CWD: "/repo/oneAgent", Workspace: "oneAgent", Machine: "macbook",
				Status: "in_progress", Active: true, Model: "claude-opus-5.5",
				Effort: "high", Updated: now,
			},
			{
				Key: "c:codex:n1", Engine: "codex", Title: "Wire the desktop",
				CWD: "/repo/oneAgent", Machine: "macbook",
				Status: "in_progress", Active: true, Model: "gpt-5.6-sol",
				Updated: now.Add(-2 * time.Minute),
			},
			{
				Key: "c:codex:n2", Engine: "codex", Title: "Pagination test",
				CWD: "/repo/api", Machine: "macbook",
				Status: "completed", Updated: now.Add(-30 * time.Minute),
			},
			{
				Key: "r:linuxbox:agy:n3", Engine: "agy", Title: "Docs",
				CWD: "/repo/docs", Machine: "linuxbox", Remote: true,
				Status: "completed", Updated: now.Add(-2 * time.Hour),
			},
			{
				Key: "c:claude:old", Engine: "claude", Title: "Old work",
				CWD: "/repo/old", Machine: "macbook",
				Status: "completed", Updated: now.Add(-48 * time.Hour),
			},
		},
		events: map[string][]engine.Event{},
	}
	started := now.Add(-5 * time.Minute)
	f.events["m:a"] = []engine.Event{
		{Time: started, Turn: 1, TurnID: "t1", Type: engine.TypeUser, Text: "修复长上下文计价"},
		{Time: started.Add(time.Second), Turn: 1, TurnID: "t1", Type: engine.TypeThinking, Text: "Check the pricing table first."},
		{
			Time: started.Add(2 * time.Second), Turn: 1, TurnID: "t1",
			Type: engine.TypeToolUse, Tool: "shell", CallID: "c1",
			Summary: "go test ./...",
			Input:   json.RawMessage(`{"command":"go test ./..."}`),
		},
		{
			Time: started.Add(3 * time.Second), Turn: 1, TurnID: "t1",
			Type: engine.TypeToolResult, Tool: "shell", CallID: "c1",
			Output: "ok  oneAgent/pricing  0.41s",
		},
		{
			Time: started.Add(4 * time.Second), Turn: 1, TurnID: "t1",
			Type: engine.TypeAssistant, Text: "## 结果\n\n- 长上下文按档计价\n- 测试通过",
		},
		{
			Time: started.Add(5 * time.Second), Turn: 1, TurnID: "t1",
			Type: engine.TypeUsage, UsageID: "u1",
			Usage: &engine.TokenUsage{
				Model: "claude-opus-5.5", Input: 12000, Output: 800,
				CacheRead: 4000, CacheWrite: 1000,
			},
		},
	}
	return f
}

// TestNewDeferredReadsNothing guards the window's first frame: the desktop
// builds its app before the window exists, so the constructor must not wait on
// a daemon that is slow, restarting, or holding a large list.
func TestNewDeferredReadsNothing(t *testing.T) {
	f := newFakeSource(t)
	app := NewDeferred(f)
	if app == nil {
		t.Fatal("NewDeferred returned nil")
	}
	if len(app.sessions) != 0 || app.selected != "" {
		t.Fatalf("deferred app read the source: sessions=%d selected=%q", len(app.sessions), app.selected)
	}
	if calls := f.ListCalls(); calls != 0 {
		t.Fatalf("deferred app called List %d times before the window existed", calls)
	}
}

func (f *fakeSource) List(context.Context) ([]model.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls++
	return append([]model.Session(nil), f.rows...), nil
}

func (f *fakeSource) ListCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listCalls
}

func (f *fakeSource) Events(_ context.Context, key string) ([]engine.Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]engine.Event(nil), f.events[key]...), nil
}

func (f *fakeSource) Send(_ context.Context, req source.SendRequest) (source.SendResult, error) {
	// A real send waits for a process, so a broken implementation that uses
	// the draft before the receipt is easier to see with a short delay.
	time.Sleep(30 * time.Millisecond)
	now := time.Now()
	f.mu.Lock()
	defer f.mu.Unlock()
	if req.Text == "" && len(req.Images) > 0 {
		req.Text = engine.ImageOnlyPrompt
	}
	turn := 1
	if events := f.events[req.Key]; len(events) > 0 {
		turn = events[len(events)-1].Turn + 1
	}
	f.events[req.Key] = append(f.events[req.Key],
		engine.Event{Time: now, Turn: turn, TurnID: "t2", Type: engine.TypeUser, Text: engine.MessageWithImages(req.Text, req.Images)},
		engine.Event{
			Time: now.Add(time.Millisecond), Turn: turn, TurnID: "t2",
			Type: engine.TypeAssistant, Text: "reply to " + req.Text,
			Usage:   &engine.TokenUsage{Model: "claude-opus-5.5", Input: 1000, Output: 200},
			UsageID: "u2",
		},
	)
	for i := range f.rows {
		if f.rows[i].Key == req.Key {
			f.rows[i].Active = false
			f.rows[i].Status = "completed"
		}
	}
	mode := "started"
	if req.Queue {
		mode = "queued"
	}
	return source.SendResult{Key: req.Key, Mode: mode, TurnID: "t2"}, nil
}

func (f *fakeSource) Steer(_ context.Context, key, turnID string) (source.SendResult, error) {
	f.mu.Lock()
	f.steers++
	f.mu.Unlock()
	return source.SendResult{Key: key, Mode: "steered", TurnID: turnID}, nil
}

func (f *fakeSource) Fork(_ context.Context, key string, at engine.ForkTarget, prompt string) (source.SendResult, error) {
	f.mu.Lock()
	f.forks = append(f.forks, forkCall{key: key, at: at, prompt: prompt})
	// The branch is a session of its own, finished as soon as it starts, so
	// the window's watch does not keep the test waiting on a live turn.
	f.rows = append(f.rows, model.Session{
		Key: "m:fork", Engine: "claude", Title: "branch", CWD: "/repo/oneAgent",
		Status: "completed", Updated: time.Now(),
	})
	f.mu.Unlock()
	return source.SendResult{Key: "m:fork", Mode: "started", ManagedID: "m:fork"}, nil
}

func (f *fakeSource) Attach(_ context.Context, key string) error {
	f.mu.Lock()
	f.attachKey = key
	f.mu.Unlock()
	return nil
}

func (f *fakeSource) AttachCommand(context.Context, string) (source.AttachCommand, error) {
	return f.attachCmd, nil
}

func (f *fakeSource) RemoveQueued(context.Context, string, string) error { return nil }
func (f *fakeSource) CancelTurn(_ context.Context, _, turnID string) error {
	f.mu.Lock()
	f.cancels = append(f.cancels, turnID)
	f.mu.Unlock()
	return nil
}

func (f *fakeSource) Rename(context.Context, string, string) error { return nil }
func (f *fakeSource) SetArchived(_ context.Context, key string, archived bool) error {
	f.mu.Lock()
	if archived {
		f.archived = append(f.archived, key)
	}
	f.mu.Unlock()
	return nil
}
func (f *fakeSource) SetPinned(context.Context, string, bool) error { return nil }
func (f *fakeSource) SetFollowed(_ context.Context, key string, followed bool) error {
	f.mu.Lock()
	if followed {
		f.followed = append(f.followed, key)
	}
	f.mu.Unlock()
	return nil
}

// Compact records the conversation whose context the window asked the agent
// to summarize.
func (f *fakeSource) Compact(_ context.Context, key, prompt string) (source.SendResult, error) {
	f.mu.Lock()
	f.compacts = append(f.compacts, key)
	f.compactNotes = append(f.compactNotes, prompt)
	f.mu.Unlock()
	return source.SendResult{Key: key, Mode: "queued", TurnID: "compact-1"}, nil
}

// Quota answers with a fixed subscription so the tip has something to draw.
func (f *fakeSource) Quota(ctx context.Context, engineID, machine string) (source.AgentQuota, error) {
	if f.quotaReady != nil {
		select {
		case <-f.quotaReady:
		case <-ctx.Done():
			return source.AgentQuota{}, ctx.Err()
		}
	}
	f.mu.Lock()
	f.quotaCalls = append(f.quotaCalls, quotaCall{engine: engineID, machine: machine})
	f.mu.Unlock()
	return source.AgentQuota{
		Engine: engineID, Supported: true, Plan: "Max plan",
		Windows: []engine.UsageWindow{{Name: "5 小时", UsedPercent: 32, Resets: "11:39"}},
	}, nil
}

func (f *fakeSource) Theme(context.Context) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.theme
}

func (f *fakeSource) SetTheme(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.theme = name
	return nil
}
func (f *fakeSource) MarkRead(context.Context, map[string]time.Time) error {
	return nil
}
func (f *fakeSource) EnginesFor(_ context.Context, machine string) ([]source.EngineInfo, error) {
	list, err := f.Engines(context.Background())
	if err != nil {
		return nil, err
	}
	if machine != "" {
		list[0].Name = "Claude Code (" + machine + ")"
	}
	return list, nil
}

func (f *fakeSource) Engines(context.Context) ([]source.EngineInfo, error) {
	if f.engineCatalog != nil {
		return f.engineCatalog, nil
	}
	return []source.EngineInfo{{
		ID: "claude", Name: "Claude Code", Installed: true,
		Models:       []string{"claude-opus-5.5", "claude-sonnet-5"},
		DefaultModel: "claude-opus-5.5",
		Efforts:      []string{"low", "medium", "high", "max"},
	}}, nil
}

func (f *fakeSource) Agents(ctx context.Context, machine string) ([]source.EngineInfo, error) {
	list, err := f.EnginesFor(ctx, machine)
	if err != nil {
		return nil, err
	}
	return append(list, source.EngineInfo{ID: "codex", Name: "Codex"}), nil
}

func (f *fakeSource) Machines(context.Context) ([]model.Machine, error) {
	now := time.Now()
	return []model.Machine{
		{Name: "macbook", Local: true, Online: true, Sessions: 4, Updated: now},
		{Name: "linuxbox", Online: true, Sessions: 1, Updated: now.Add(-time.Minute)},
	}, nil
}

func (f *fakeSource) Usage(context.Context, source.UsageOptions) ([]model.UsageRow, error) {
	return f.usageRows, nil
}

func (f *fakeSource) CachedEngines() []source.EngineInfo {
	list, _ := f.Engines(context.Background())
	return list
}

func (f *fakeSource) NewSession(_ context.Context, req source.NewSessionRequest) (source.SendResult, error) {
	// A real run waits for a process to start, so the window's refusal to
	// clear the form before the answer is easier to see with a short delay.
	time.Sleep(10 * time.Millisecond)
	now := time.Now()
	key, machine := "m:new", "macbook"
	if req.Machine != "" {
		machine = req.Machine
		key = "r:" + req.Machine + ":" + req.Engine + ":new"
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.newReqs = append(f.newReqs, req)
	if f.newErr != nil {
		return source.SendResult{}, f.newErr
	}
	f.rows = append([]model.Session{{
		Key: key, Engine: req.Engine, Title: req.Text, CWD: req.Dir,
		Workspace: req.Workspace, Machine: machine, Remote: req.Machine != "",
		Model: req.Model, Effort: req.Effort,
		Status: "completed", Updated: now,
	}}, f.rows...)
	f.events[key] = []engine.Event{
		{Time: now, Turn: 1, TurnID: "n1", Type: engine.TypeUser, Text: req.Text},
		{
			Time: now.Add(time.Millisecond), Turn: 1, TurnID: "n1",
			Type: engine.TypeAssistant, Text: "started " + req.Text,
		},
	}
	return source.SendResult{Key: key, Mode: "started", TurnID: "n1"}, nil
}

func (f *fakeSource) Workspaces(context.Context) ([]source.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]source.Workspace(nil), f.workspaces...), nil
}
func (f *fakeSource) CreateWorkspace(context.Context, string, string) error { return nil }
func (f *fakeSource) SaveWorkspaceDirectories(_ context.Context, req daemonapi.FleetWorkspaceDirectories) error {
	if f.workspaceSaves != nil {
		f.workspaceSaves <- req
	}
	return nil
}
func (f *fakeSource) RenameWorkspace(_ context.Context, old, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.renamedFrom, f.renamedTo = old, name
	return nil
}
func (f *fakeSource) RemoveWorkspace(context.Context, string) error { return nil }
func (f *fakeSource) WorkspaceGroups(context.Context) ([]source.WorkspaceGroup, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]source.WorkspaceGroup(nil), f.groups...), nil
}
func (f *fakeSource) SetWorkspaceMapping(_ context.Context, req store.WorkspaceMapping) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mapping = req
	return nil
}
func (f *fakeSource) MergeWorkspaces(_ context.Context, ids []string, name string) (source.WorkspaceGroup, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mergedIDs = append([]string(nil), ids...)
	f.mergedName = name
	return source.WorkspaceGroup{ID: ids[0], Name: name}, nil
}

func (f *fakeSource) Refresh(context.Context) {}
func (f *fakeSource) Status() string          { return "fake · macbook" }
func (f *fakeSource) Close()                  {}

func TestViewRenders(t *testing.T) {
	app := New(newFakeSource(t))
	img := ui.Render(app.View, 1000, 700, 1)
	if img == nil {
		t.Fatal("Render returned nil")
	}
	if b := img.Bounds(); b.Dx() != 1000 || b.Dy() != 700 {
		t.Fatalf("bounds = %v, want 1000x700", b)
	}
	// A blank frame would be one color throughout; this view has a sidebar,
	// text and tool cards.
	first := img.RGBAAt(0, 0)
	differs := false
	for y := 0; y < 700 && !differs; y += 7 {
		for x := 0; x < 1000; x += 7 {
			if img.RGBAAt(x, y) != first {
				differs = true
				break
			}
		}
	}
	if !differs {
		t.Fatal("rendered frame is blank")
	}
}

// TestViewRendersWorkspaceEditing is the frame path of the workspace form and
// the attachment chips: both draw above the list, where a nil node or a
// missing pointer would show up as a blank frame or a panic.
func TestViewRendersWorkspaceEditing(t *testing.T) {
	app := New(newFakeSource(t))
	app.workspaces = []source.Workspace{{Name: "oneAgent", Path: "/repo/oneAgent"}}
	app.beginWorkspaceCreate("/repo/oneAgent")
	app.attachments = []string{"/tmp/notes.txt", "/tmp/shot.png"}
	app.sessions[0].Unread = true
	img := ui.Render(app.View, 1000, 700, 1)
	if img == nil {
		t.Fatal("Render returned nil")
	}
}

// The timeline starts at all ages, respects the selected machine, and orders
// every status by the same last-activity timestamp.
func TestHomeScopesAndGroups(t *testing.T) {
	app := New(newFakeSource(t))
	if app.mode != modeHome {
		t.Fatalf("default mode = %d, want the home list", app.mode)
	}
	all := app.homeSessions()
	if len(all) != 5 {
		t.Fatalf("home sessions = %d, want all 5", len(all))
	}

	app.homeMachine = homeLocal
	if got := len(app.homeSessions()); got != 4 {
		t.Fatalf("本机 sessions = %d, want 4", got)
	}
	app.homeMachine = "linuxbox"
	if got := len(app.homeSessions()); got != 1 {
		t.Fatalf("linuxbox sessions = %d, want 1", got)
	}

	app.homeMachine = ""
	rows := app.homeSessions()
	if !slices.IsSortedFunc(rows, func(a, b model.Session) int { return b.Updated.Compare(a.Updated) }) {
		t.Fatalf("timeline rows are not ordered by activity: %+v", rows)
	}
	roots := make([]*model.Session, len(rows))
	for i := range rows {
		roots[i] = &rows[i]
	}
	groups, older := homeGroups(roots, time.Now(), nil)
	total := len(older)
	for _, g := range groups {
		total += len(g.sessions)
	}
	if total != 5 {
		t.Fatalf("grouped sessions = %d, want 5", total)
	}
	if len(older) != 0 {
		t.Fatalf("older rows = %d, want 0 (nothing is a month old)", len(older))
	}
}

func TestActivityWindowAndMachineScope(t *testing.T) {
	app := New(newFakeSource(t))
	if app.windowChoice != "" {
		t.Fatalf("default window = %q, want all history", app.windowChoice)
	}
	app.windowChoice = "1 天"
	// The day filter keeps the 48h-old row out in both views.
	if got := len(app.filteredSessions()); got != 4 {
		t.Fatalf("activity sessions = %d, want 4", got)
	}
	app.mode = int(tree.ByWorkspace)
	if got := len(app.filteredSessions()); got != 4 {
		t.Fatalf("workspace sessions = %d, want 4", got)
	}
	app.windowChoice = "1 周"
	if got := len(app.filteredSessions()); got != 5 {
		t.Fatalf("week activity sessions = %d, want 5", got)
	}
	// The machine picker scopes the tree tabs the same as the home list.
	app.homeMachine = "linuxbox"
	if got := app.filteredSessions(); len(got) != 1 || got[0].Key != "r:linuxbox:agy:n3" {
		t.Fatalf("linuxbox tree sessions = %+v, want the one remote row", got)
	}
	app.homeMachine = homeLocal
	if got := len(app.filteredSessions()); got != 4 {
		t.Fatalf("本机 tree sessions = %d, want 4", got)
	}
}

func TestFilterActiveAndEngine(t *testing.T) {
	app := New(newFakeSource(t))
	if all := len(app.filteredSessions()); all != 5 {
		t.Fatalf("all sessions = %d, want 5", all)
	}

	app.mode = int(tree.ByDirectory)
	app.statusChoices = []string{"运行中"}
	active := app.filteredSessions()
	if len(active) != 2 {
		t.Fatalf("active sessions = %d, want 2", len(active))
	}
	for _, s := range active {
		if !s.Active {
			t.Fatalf("%s is not active", s.Key)
		}
	}

	app.statusChoices = nil
	app.engineChoices = []string{"codex"}
	codex := app.filteredSessions()
	if len(codex) != 2 {
		t.Fatalf("codex sessions = %d, want 2", len(codex))
	}
	for _, s := range codex {
		if s.Engine != "codex" {
			t.Fatalf("%s is %s, want codex", s.Key, s.Engine)
		}
	}

	app.query = "pagination"
	if got := app.filteredSessions(); len(got) != 1 {
		t.Fatalf("query sessions = %d, want 1", len(got))
	}
}

func TestSidebarStatusAndEngineFilters(t *testing.T) {
	now := time.Now()
	app := &App{
		mode: int(tree.ByActivity),
		sessions: []model.Session{
			{Key: "running", Engine: "codex", Status: "in_progress", Updated: now},
			{Key: "waiting", Engine: "CLAUDE", Status: "incomplete", IncompleteReason: "input_required", Updated: now},
			{Key: "complete", Engine: "codex", Status: "done", Updated: now},
			{Key: "failed", Engine: "claude", Status: "error", Updated: now},
			{Key: "timed-out", Engine: "agy", Status: "incomplete", IncompleteReason: "timeout", Updated: now},
			{Key: "archived", Engine: "codex", Status: "completed", Archived: true, Updated: now.AddDate(0, -3, 0)},
		},
	}
	check := func(want ...string) {
		t.Helper()
		slices.Sort(want)
		app.mode = modeHome
		homeRows := app.homeSessions()
		app.mode = int(tree.ByActivity)
		treeRows, _ := app.sidebarTree()
		for mode, rows := range map[string][]model.Session{"home": homeRows, "tree": treeRows} {
			got := make([]string, 0, len(rows))
			for _, row := range rows {
				got = append(got, row.Key)
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("%s status %q engines %v: got %v, want %v", mode, app.statusChoices, app.engineChoices, got, want)
			}
		}
	}

	check("complete", "failed", "running", "timed-out", "waiting")
	app.engineChoices = []string{"codex", "claude"}
	check("complete", "failed", "running", "waiting")
	app.engineChoices = []string{"claude"}
	check("failed", "waiting")
	app.engineChoices = nil
	for status, key := range map[string]string{
		"运行中": "running", "待回答": "waiting", "已完成": "complete",
		"失败": "failed", sidebarArchived: "archived",
	} {
		app.statusChoices = []string{status}
		check(key)
	}
	app.statusChoices = []string{"运行中", "失败", sidebarArchived}
	check("archived", "failed", "running")
	app.windowChoice = "1 天"
	check("archived", "failed", "running")
}

func TestFinishedTurnFoldsItsSteps(t *testing.T) {
	turn := &model.Turn{Status: "done", Blocks: []*model.Block{
		{Kind: model.BlockUser, Text: "ask"},
		{Kind: model.BlockThinking, Text: "think"},
		{Kind: model.BlockTool, Tool: &model.Tool{Name: "shell", Status: "ok"}},
		{Kind: model.BlockAssistant, Text: "draft"},
		{Kind: model.BlockAssistant, Text: "final"},
	}}
	hidden := intermediateBlocks(turn, true)
	if got := len(hidden); got != 3 {
		t.Fatalf("intermediate blocks = %d, want 3 (thinking, the tool and the draft reply)", got)
	}
	if hidden[len(hidden)-1].Text != "draft" {
		t.Fatalf("the intermediate reply should fold, got %q", hidden[len(hidden)-1].Text)
	}
	for _, b := range hidden {
		if b.Text == "final" {
			t.Fatal("the final reply must stay visible, not fold")
		}
	}
	if got := len(intermediateBlocks(turn, false)); got != 2 {
		t.Fatalf("running intermediate blocks = %d, want 2 (thinking and the tool)", got)
	}
	if got := len(conversationBlocks(turn)); got != 3 {
		t.Fatalf("messages = %d, want the prompt and both assistant texts", got)
	}
	if reply := finalReply(turn); reply == nil || reply.Text != "final" {
		t.Fatalf("final reply = %+v, want the last assistant text", reply)
	}
	turn.Key = "id:t1"
	app := &App{liveTurns: map[string]*liveTurnState{}}
	finished := &model.Detail{Session: model.Session{Key: "s", Status: "completed"}, Turns: []*model.Turn{turn}}
	app.observeLiveTurn(finished)
	if app.turnRunning(turn, finished) {
		t.Fatal("a turn of a finished session should not stay open")
	}

	// Between one tool call's result and the next call the transcript looks
	// finished, but the session is still working on this turn.
	live := &model.Detail{Session: model.Session{Key: "s", Status: "in_progress"}, Turns: []*model.Turn{turn}}
	app.observeLiveTurn(live)
	if !app.turnRunning(turn, live) {
		t.Fatal("the newest turn of a working session must stay open")
	}
	turn.Status = "failed"
	if app.turnRunning(turn, live) {
		t.Fatal("a failed turn should not stay open")
	}
	turn.Status = "done"

	// An earlier turn already handed over to the newest one.
	older := &model.Detail{Session: model.Session{Key: "s", Status: "in_progress"}, Turns: []*model.Turn{turn, {}}}
	app.observeLiveTurn(older)
	if app.turnRunning(turn, older) {
		t.Fatal("an earlier turn must not look live")
	}
}

// TestTurnRunningEntersAtOnceAndLeavesAfterTheGrace: a new live turn takes
// effect in the frame it appears, while the end of a turn waits out the grace,
// so a list row that lags a status change cannot flip the fold twice.
func TestTurnRunningEntersAtOnceAndLeavesAfterTheGrace(t *testing.T) {
	turn := &model.Turn{Key: "id:t1", Status: "running"}
	d := &model.Detail{Session: model.Session{Key: "s", Status: "in_progress"}, Turns: []*model.Turn{turn}}
	app := &App{liveTurns: map[string]*liveTurnState{}}
	app.observeLiveTurn(d)
	if !app.turnRunning(turn, d) {
		t.Fatal("a turn that just started should be live at once")
	}
	d.Session.Status = "completed"
	app.observeLiveTurn(d)
	if !app.turnRunning(turn, d) {
		t.Fatal("the turn should hold through the grace")
	}
	state := app.liveTurns["s"]
	state.until = time.Now().Add(-time.Millisecond)
	if app.turnRunning(turn, d) {
		t.Fatal("the turn should let go after the grace")
	}
	// A different turn takes over at once, even while the previous one is in
	// its grace.
	state.live, state.until = false, time.Now().Add(time.Hour)
	next := &model.Turn{Key: "id:t2", Status: "running"}
	d.Turns = append(d.Turns, next)
	d.Session.Status = "in_progress"
	app.observeLiveTurn(d)
	if !app.turnRunning(next, d) || app.turnRunning(turn, d) {
		t.Fatal("a new turn should take over without waiting for the old grace")
	}
}

// TestSendToWorkingSessionUsesTheQueueNotTheTranscript: while a turn runs, the
// message goes straight to the queue card, named by the turn the source
// reports; it is never inserted into the transcript and then withdrawn.
func TestSendToWorkingSessionUsesTheQueueNotTheTranscript(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	key := app.selected
	// The running turn's watch belongs to whoever started it.
	app.sending[key] = true
	if !app.send("queued while running") {
		t.Fatal("the send was refused")
	}
	if _, ok := app.echo[key]; ok {
		t.Fatal("a working session's message was inserted into the transcript")
	}
	ps := app.pendings(key)
	if len(ps) != 1 || ps[0].Text != "queued while running" || !strings.HasPrefix(ps[0].TurnID, "local:") {
		t.Fatalf("queue row = %+v, want the optimistic local id", ps)
	}
	app.watching.Wait()
	ps = app.pendings(key)
	if len(ps) != 1 || ps[0].TurnID != "t2" {
		t.Fatalf("queue row = %+v, want the source's turn id", ps)
	}
	if _, ok := app.echo[key]; ok {
		t.Fatal("the queued message also appeared in the transcript")
	}
}

// TestSteeredTurnKeepsItsMessageOrder: a steer adds a prompt in the middle of
// a turn. The reply that came before it stays above it, and the reply that
// answers it stays below, instead of every prompt stacking over the last
// answer.
func TestSteeredTurnKeepsItsMessageOrder(t *testing.T) {
	turn := &model.Turn{Status: "done", Blocks: []*model.Block{
		{Kind: model.BlockUser, Text: "A"},
		{Kind: model.BlockUser, Text: "B"},
		{Kind: model.BlockThinking, Text: "think"},
		{Kind: model.BlockAssistant, Text: "reply to A and B"},
		{Kind: model.BlockUser, Text: "C"},
		{Kind: model.BlockAssistant, Text: "progress after C"},
		{Kind: model.BlockTool, Tool: &model.Tool{Name: "shell", Status: "ok"}},
		{Kind: model.BlockAssistant, Text: "reply to B and C"},
	}}
	var got []string
	for _, b := range conversationBlocks(turn) {
		got = append(got, b.Text)
	}
	want := []string{"A", "B", "reply to A and B", "C", "progress after C", "reply to B and C"}
	if !slices.Equal(got, want) {
		t.Fatalf("messages = %q, want %q", got, want)
	}
	hidden := intermediateBlocks(turn, true)
	if len(hidden) != 4 {
		t.Fatalf("folded blocks = %d, want 4 (thinking, the two intermediate replies and the tool)", len(hidden))
	}
	for _, b := range hidden {
		if b.Text == "reply to B and C" {
			t.Fatal("the final reply must stay visible, not fold")
		}
	}
}

// TestCompactionKeepsItsOwnConversationLine: a compaction is one quiet line in
// the conversation, not a step that folds away, and a turn that only compacted
// needs no status header over it.
func TestCompactionKeepsItsOwnConversationLine(t *testing.T) {
	compact := &model.Block{
		Kind: model.BlockCompact, Text: "compacted: 168501 → 12617 tokens",
		TokensBefore: 168501, TokensAfter: 12617,
	}
	turn := &model.Turn{Status: "done", Blocks: []*model.Block{compact}}

	if msgs := conversationBlocks(turn); len(msgs) != 1 || msgs[0] != compact {
		t.Fatalf("compaction missing from the conversation: %+v", msgs)
	}
	if hidden := intermediateBlocks(turn, true); len(hidden) != 0 {
		t.Fatalf("compaction folded into the steps: %+v", hidden)
	}
	if !compactOnly(turn) {
		t.Fatal("a turn holding only a compaction has no status header")
	}
	if got, want := compactLabel(compact), "上下文已压缩 · 169k → 13k tokens"; got != want {
		t.Fatalf("label = %q, want %q", got, want)
	}
	// A CLI that reports no counts still leaves the line.
	quiet := &model.Block{Kind: model.BlockCompact, Text: "context compacted"}
	if got := compactLabel(quiet); got != "上下文已压缩" {
		t.Fatalf("label without counts = %q", got)
	}
	// A turn with other work keeps its fold.
	turn.Blocks = append(turn.Blocks, &model.Block{Kind: model.BlockAssistant, Text: "done"})
	if compactOnly(turn) {
		t.Fatal("a turn with a reply is not compaction-only")
	}
}

// TestWatchNotificationShowsTheOutcome: a session notification reads as which
// conversation finished and how, not as the daemon's fixed text in a user
// bubble. Clicking it opens that conversation.
func TestWatchNotificationShowsTheOutcome(t *testing.T) {
	fs := newFakeSource(t)
	fs.events["m:a"] = append(fs.events["m:a"], engine.Event{
		Time: time.Now(), Turn: 2, TurnID: "t2", Type: engine.TypeUser,
		Text: "[oneAgent session notification]\nsession: c:codex:n2\nturn: t9\nstatus: completed",
	})
	app := New(fs)
	tt := ui.NewTester(app.View, 1200, 800)
	tt.Frame()

	watch := app.detail.Turns[1].Blocks[0]
	if watch.Kind != model.BlockWatch {
		t.Fatalf("notification = %+v, want a watch block", watch)
	}
	if !tt.HasText("监听到") || !tt.HasText("《Pagination test》") || !tt.HasText("已完成") {
		t.Fatalf("watch notification is not drawn: %v", tt.Texts())
	}
	if tt.HasText("[oneAgent session notification]") {
		t.Fatal("the raw notification text is still shown")
	}

	title, ok := tt.Find("《Pagination test》")
	if !ok {
		t.Fatal("watch card title not found")
	}
	tt.ClickAt(title.X+4, title.Y+title.H/2)
	tt.Frame()
	if app.selected != "c:codex:n2" {
		t.Fatalf("selected = %q, want the watched session", app.selected)
	}
}

func TestPreserveOpenKeepsTheTurnFold(t *testing.T) {
	old := &model.Detail{
		Session: model.Session{Key: "k"},
		Turns:   []*model.Turn{{Index: 1, Open: true}},
	}
	next := &model.Detail{
		Session: model.Session{Key: "k"},
		Turns:   []*model.Turn{{Index: 1}, {Index: 2}},
	}
	preserveOpen(old, next)
	if !next.Turns[0].Open {
		t.Fatal("the open turn closed on refresh")
	}
	if next.Turns[1].Open {
		t.Fatal("a new turn should start folded")
	}
}

// TestSplitAttachments: pictures go to the engine's image input, everything
// else is named in the prompt.
func TestSplitAttachments(t *testing.T) {
	images, files := splitAttachments([]string{"/tmp/a.png", "/tmp/b.txt", "/tmp/c.JPG"})
	if !slices.Equal(images, []string{"/tmp/a.png", "/tmp/c.JPG"}) {
		t.Fatalf("images = %v", images)
	}
	if !slices.Equal(files, []string{"/tmp/b.txt"}) {
		t.Fatalf("files = %v", files)
	}
}

// TestDraftSurvivesSwitchingSessions: an unsent message stays with the session
// it was typed in and comes back when that session is reopened.
func TestDraftSurvivesSwitchingSessions(t *testing.T) {
	app := New(newFakeSource(t))
	first := app.selected
	app.draft = "half-typed"
	app.openSession("c:codex:n1")
	if app.draft != "" {
		t.Fatalf("draft on the second session = %q, want empty", app.draft)
	}
	app.draft = "another draft"
	app.openSession(first)
	if app.draft != "half-typed" {
		t.Fatalf("draft after returning = %q, want half-typed", app.draft)
	}
	app.openSession("c:codex:n1")
	if app.draft != "another draft" {
		t.Fatalf("draft on the second session = %q, want another draft", app.draft)
	}
}

// TestCanSendWhileThePreviousTurnRuns: the composer stays usable during a
// turn; the engine queues or steers the new message.
func TestCanSendWhileThePreviousTurnRuns(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	key := app.selected
	// With no window, the first send's watch never started; this is the
	// state it leaves while the turn runs.
	app.sending[key] = true

	app.send("while running")
	app.watching.Wait()

	fs.mu.Lock()
	defer fs.mu.Unlock()
	sent := 0
	for _, e := range fs.events[key] {
		if e.Type == engine.TypeUser && e.Text == "while running" {
			sent++
		}
	}
	if sent != 1 {
		t.Fatalf("messages sent while running = %d, want 1", sent)
	}
}

// TestSteerMovesTheQueuedMessage: a message sent during a turn is queued, and
// one click moves it into that turn.
func TestSteerMovesTheQueuedMessage(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	key := app.selected
	app.sending[key] = true // the first turn is running

	app.send("queued prompt")
	app.watching.Wait()
	if len(app.pending) != 1 || app.pending[0].TurnID == "" {
		t.Fatalf("pending = %+v, want the queued message", app.pending)
	}

	app.steerPending(app.pending[0])
	app.watching.Wait()
	if len(app.pending) != 0 {
		t.Fatalf("pending = %+v after steering", app.pending)
	}
	fs.mu.Lock()
	steers := fs.steers
	fs.mu.Unlock()
	if steers != 1 {
		t.Fatalf("steers = %d, want 1", steers)
	}
}

// TestSteeredMessageStaysOnScreen: the queue row goes as soon as the message
// joins the turn, but the transcript records it a poll later. The message
// keeps showing until it lands, then the real one takes over.
func TestSteeredMessageStaysOnScreen(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	key := app.selected
	app.sending[key] = true

	app.send("queued prompt")
	app.watching.Wait()
	app.steerPending(app.pending[0])
	app.watching.Wait()

	echo, ok := app.echo[key]
	if !ok || !echo.Steered || echo.Text != "queued prompt" || echo.TurnID == "" {
		t.Fatalf("echo = %+v, want the steered message waiting for the transcript", echo)
	}
	if state := echoTurn(echo).Blocks[0].SendState; state != "已加入当前 turn" {
		t.Fatalf("send state = %q, want the steer receipt", state)
	}

	row, ok := app.session(key)
	if !ok {
		t.Fatal("session went away")
	}
	app.applyEvents(row, []engine.Event{{Type: engine.TypeUser, Text: "queued prompt", TurnID: "t2"}})
	if _, ok := app.echo[key]; ok {
		t.Fatalf("echo = %+v stayed after the transcript had the message", app.echo[key])
	}
}

// TestSendWithSteerJoinsTheRunningTurn: Ctrl+Enter sends the message and
// immediately moves it out of the queue and into the turn that runs.
func TestSendWithSteerJoinsTheRunningTurn(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	key := app.selected
	app.sending[key] = true

	if !app.sendWith("steer me", true) {
		t.Fatal("send refused the message")
	}
	app.watching.Wait()

	fs.mu.Lock()
	steers := fs.steers
	fs.mu.Unlock()
	if steers != 1 {
		t.Fatalf("steers = %d, want 1", steers)
	}
	if len(app.pending) != 0 {
		t.Fatalf("pending = %+v after steering", app.pending)
	}
}

// TestHistoryBrowsingSurvivesMultilinePrompts: once Up starts browsing, a
// prompt with newlines does not trap the arrows, and editing ends the mode.
func TestHistoryBrowsingSurvivesMultilinePrompts(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	app.rememberPrompt(key, "first")
	app.rememberPrompt(key, "line one\nline two")

	text, ok := app.recallPrompt(key, "draft", -1)
	if !ok || text != "line one\nline two" {
		t.Fatalf("Up = %q, %v", text, ok)
	}
	// k.SetText writes the bound draft; the next frame must still browse.
	app.draft = text
	app.settleHistory(key, 0, len([]rune(text)))
	if h := app.history[key]; h.at < 0 {
		t.Fatal("a multiline prompt ended browsing")
	}
	text, ok = app.recallPrompt(key, app.draft, -1)
	if !ok || text != "first" {
		t.Fatalf("Up from a multiline prompt = %q, %v", text, ok)
	}

	app.draft = "typed over it"
	app.settleHistory(key, 0, len([]rune("typed over it")))
	if h := app.history[key]; h.at >= 0 {
		t.Fatal("typing did not end browsing")
	}
}

// TestArchiveDirectoryArchivesItsSessions: the folder menu puts away its own
// sessions and those of child directories, skipping already archived rows.
func TestArchiveDirectoryArchivesItsSessions(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	dir := &tree.Node{Children: []*tree.Node{
		{Session: &model.Session{Key: "m:a"}},
		{Session: &model.Session{Key: "m:gone", Archived: true}},
		{Children: []*tree.Node{{Session: &model.Session{Key: "c:codex:n1"}}}},
	}}
	keys := archivableKeys(dir)
	if !slices.Equal(keys, []string{"m:a", "c:codex:n1"}) {
		t.Fatalf("keys = %v", keys)
	}

	app.sidebarResult("保存外观", context.DeadlineExceeded)
	app.archiveSessions(keys)
	app.watching.Wait()
	if app.uiErr == "" {
		t.Fatal("archive cleared an unrelated sidebar error")
	}

	fs.mu.Lock()
	got := append([]string(nil), fs.archived...)
	fs.mu.Unlock()
	if !slices.Equal(got, keys) {
		t.Fatalf("archived = %v, want %v", got, keys)
	}
}

// TestEffortOptionsFollowTheEngine: the menu offers the levels the session's
// CLI accepts, not the whole unified scale.
func TestEffortOptionsFollowTheEngine(t *testing.T) {
	app := New(newFakeSource(t))
	claude := app.effortOptions()
	if !slices.Contains(claude, "max") || slices.Contains(claude, "off") {
		t.Fatalf("claude efforts = %v, want max but not off", claude)
	}

	app.detail.Session.Engine = "codex"
	app.effortChoice = "默认"
	codex := app.effortOptions()
	for _, want := range []string{"默认", "low", "medium", "high", "xhigh"} {
		if !slices.Contains(codex, want) {
			t.Fatalf("codex efforts = %v, missing %s", codex, want)
		}
	}
	if slices.Contains(codex, "off") || slices.Contains(codex, "max") {
		t.Fatalf("codex efforts = %v, want no off or max", codex)
	}
}

// TestQueuedMessageCanBeEditedAndDeleted: taking the queued message back
// restores it and its attachments, and deleting leaves the draft alone.
func TestQueuedMessageCanBeEditedAndDeleted(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected

	app.pending = []pendingSend{{
		Key: key, TurnID: "t1", Text: "queued text",
		Quotes:      []draftQuote{{Source: "first reference", Text: "first reference"}, {Source: "second reference", Text: "second reference"}},
		Attachments: []string{"/tmp/a.png"},
	}}
	app.editPending(app.pending[0])
	app.watching.Wait()
	if len(app.pending) != 0 {
		t.Fatalf("pending = %+v after editing", app.pending)
	}
	if app.draft != "queued text" {
		t.Fatalf("draft = %q, want the queued text", app.draft)
	}
	if !slices.Equal(app.attachments, []string{"/tmp/a.png"}) {
		t.Fatalf("attachments = %v", app.attachments)
	}
	if !slices.Equal(app.quotes, []draftQuote{{Source: "first reference", Text: "first reference"}, {Source: "second reference", Text: "second reference"}}) {
		t.Fatalf("quotes = %q after editing", app.quotes)
	}

	app.draft = ""
	app.attachments = nil
	app.pending = []pendingSend{{Key: key, TurnID: "t2", Text: "second"}}
	app.deletePending(app.pending[0])
	app.watching.Wait()
	if len(app.pending) != 0 {
		t.Fatalf("pending = %+v after deleting", app.pending)
	}
	if app.draft != "" {
		t.Fatalf("delete put %q in the draft", app.draft)
	}
}

// TestSeveralQueuedMessages: a turn can have more than one message behind it,
// each with its own actions, and deleting one leaves the others alone.
func TestSeveralQueuedMessages(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	app.pending = []pendingSend{
		{Key: key, TurnID: "t1", Text: "first", Attachments: []string{"/tmp/a.png"}},
		{Key: key, TurnID: "t2", Text: "second"},
		{Key: "c:codex:n1", TurnID: "t9", Text: "other session"},
	}

	if got := len(app.pendings(key)); got != 2 {
		t.Fatalf("queued rows for the open session = %d, want 2", got)
	}
	app.deletePending(app.pending[1])
	app.watching.Wait()
	if len(app.pending) != 2 || app.pending[0].TurnID != "t1" || app.pending[1].TurnID != "t9" {
		t.Fatalf("pending after deleting one = %+v", app.pending)
	}
}

func TestQueueSnapshotKeepsLocalDraftMetadata(t *testing.T) {
	app := &App{pending: []pendingSend{
		{Key: "local", TurnID: "B", Text: "draft", Quotes: []draftQuote{{Source: "reference", Text: "reference"}}},
		{Key: "local", TurnID: "done"},
		{Key: "other", TurnID: "elsewhere"},
	}}
	app.applyQueued("local", []store.QueuedMessage{
		{TurnID: "A", Text: "from another device", Steerable: true},
		{TurnID: "B", Text: "> reference\n\ndraft", Steerable: true},
		{TurnID: "C", Text: "with attachments", SeparateTurn: true},
	})
	got := app.pendings("local")
	if len(got) != 3 || got[0].TurnID != "A" || got[0].Text != "from another device" ||
		got[1].TurnID != "B" || got[1].Text != "draft" || !slices.Equal(got[1].Quotes, []draftQuote{{Source: "reference", Text: "reference"}}) ||
		got[2].TurnID != "C" || got[2].Steerable || !got[2].Uneditable {
		t.Fatalf("queue = %+v", got)
	}
	if len(app.pendings("other")) != 1 {
		t.Fatal("snapshot changed another session's queue")
	}
}

// TestStartedQueuedMessageLeavesTheQueue: when the engine starts a queued
// message, its turn appears in the transcript and the row stops waiting.
func TestStartedQueuedMessageLeavesTheQueue(t *testing.T) {
	app := New(newFakeSource(t))
	app.pending = []pendingSend{
		{Key: app.selected, TurnID: "t1", Text: "first"},
		{Key: app.selected, TurnID: "t2", Text: "second"},
	}
	app.applyEvents(app.detail.Session, []engine.Event{
		{Type: engine.TypeUser, TurnID: "t2", Text: "second"},
	})
	if len(app.pending) != 1 || app.pending[0].TurnID != "t1" {
		t.Fatalf("pending = %+v, want only the message that has not started", app.pending)
	}
}

// TestStopCancelsOnlyTheRunningTurn: the stop button ends the turn that runs
// now and leaves the queue alone, so the messages behind it still go out.
func TestStopCancelsOnlyTheRunningTurn(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	key := app.selected
	app.details[key] = &model.Detail{Session: fs.rows[0], Turns: []*model.Turn{
		{ID: "t1", Status: "running"},
	}}
	app.detail = app.details[key]
	app.draft = "next message"
	app.pending = []pendingSend{{Key: key, TurnID: "t2", Text: "keep me"}}

	composer := ui.NewTester(app.composer, 650, 260)
	composer.Frame()
	if err := composer.Click("停止本轮"); err != nil {
		t.Fatalf("stop button with draft: %v", err)
	}
	app.watching.Wait()

	fs.mu.Lock()
	cancels := append([]string(nil), fs.cancels...)
	fs.mu.Unlock()
	if !slices.Equal(cancels, []string{"t1"}) {
		t.Fatalf("cancels = %v, want only the running turn", cancels)
	}
	if len(app.pending) != 1 || app.pending[0].Text != "keep me" {
		t.Fatalf("pending = %+v after stopping; the queue must stay", app.pending)
	}
	if app.draft != "next message" {
		t.Fatalf("stop changed the draft to %q", app.draft)
	}
	if !strings.Contains(app.receipt, "排队消息会继续发送") {
		t.Fatalf("receipt = %q", app.receipt)
	}
}

// TestStopWithoutATurnIDDoesNotCancel: the window must not guess which turn to
// end when the transcript has not shown one yet.
func TestStopWithoutATurnIDDoesNotCancel(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	key := app.selected
	app.details[key] = &model.Detail{Session: model.Session{Status: "in_progress", Active: true}, Turns: []*model.Turn{
		{Status: "running"},
	}}

	app.stopTurn()
	app.watching.Wait()

	fs.mu.Lock()
	cancels := fs.cancels
	fs.mu.Unlock()
	if len(cancels) != 0 {
		t.Fatalf("cancels = %v, want none without a turn ID", cancels)
	}
	if app.sendErr == "" {
		t.Fatal("stop without a turn ID said nothing")
	}
}

func TestImageMessageCanSteer(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	key := app.selected
	app.sending[key] = true
	app.attachments = []string{"/tmp/a.png"}

	if !app.send("look") {
		t.Fatal("send refused the message")
	}
	app.watching.Wait()
	if len(app.pending) != 1 {
		t.Fatalf("pending = %+v", app.pending)
	}
	if !app.pending[0].Steerable || !app.steerPending(app.pending[0]) {
		t.Fatal("could not steer an image")
	}
	app.watching.Wait()
	echo := app.echo[key]
	if len(app.pending) != 0 || !echo.Steered || len(echo.Images) != 1 || echo.Images[0] != "/tmp/a.png" {
		t.Fatalf("pending = %+v, echo = %+v", app.pending, echo)
	}
}

func TestExternalWriterOnlyBlocksCurrentTurn(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	row := store.QueuedMessage{TurnID: "img", Text: "look", HasImages: true, ExternalWriter: true}
	app.applyQueued(key, []store.QueuedMessage{row})
	if p := app.pending[0]; p.Steerable || !p.ExternalWriter || !p.Uneditable {
		t.Fatalf("external queue = %+v", p)
	}
	row.ExternalWriter, row.Steerable = false, true
	app.applyQueued(key, []store.QueuedMessage{row})
	if p := app.pending[0]; !p.Steerable || p.ExternalWriter || !p.Uneditable {
		t.Fatalf("managed queue = %+v", p)
	}
}

func TestTextMessageCanSteer(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	key := app.selected
	app.sending[key] = true

	if !app.send("another thought") {
		t.Fatal("send refused the message")
	}
	app.watching.Wait()
	if len(app.pending) != 1 || !app.pending[0].Steerable {
		t.Fatalf("pending = %+v, want one steerable message", app.pending)
	}
}

// TestUpAndDownRecallPrompts: Up walks back through the session's history and
// Down walks forward, ending on the draft that was in the composer. The
// transcript's own message is history even though this window never sent it.
func TestUpAndDownRecallPrompts(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	app.rememberPrompt(key, "first")
	app.rememberPrompt(key, "second")

	if got, ok := app.recallPrompt(key, "draft", -1); !ok || got != "second" {
		t.Fatalf("first Up = %q, %v", got, ok)
	}
	if got, _ := app.recallPrompt(key, "", -1); got != "first" {
		t.Fatalf("second Up = %q", got)
	}
	if got, _ := app.recallPrompt(key, "", -1); got != "修复长上下文计价" {
		t.Fatalf("third Up = %q, want the transcript's own prompt", got)
	}
	if got, _ := app.recallPrompt(key, "", -1); got != "修复长上下文计价" {
		t.Fatalf("Up past the oldest = %q, want to stay", got)
	}
	if got, _ := app.recallPrompt(key, "", 1); got != "first" {
		t.Fatalf("Down = %q", got)
	}
	if got, _ := app.recallPrompt(key, "", 1); got != "second" {
		t.Fatalf("Down to the newest = %q", got)
	}
	if got, _ := app.recallPrompt(key, "", 1); got != "draft" {
		t.Fatalf("Down past the newest = %q, want the draft", got)
	}
}

// TestImageNoteIsSplitFromThePrompt: the CLI records where it put the
// pictures; the transcript shows the pictures, not the paths.
func TestImageNoteIsSplitFromThePrompt(t *testing.T) {
	body, images := message.SplitImages("看这个\n\nLocal image files, to read with the Read tool:\n- /tmp/a.png\n- /tmp/b.jpg")
	if body != "看这个" {
		t.Fatalf("body = %q", body)
	}
	if !slices.Equal(images, []string{"/tmp/a.png", "/tmp/b.jpg"}) {
		t.Fatalf("images = %v", images)
	}
	body, images = message.SplitImages("plain message")
	if body != "plain message" || images != nil {
		t.Fatalf("plain text = %q, %v", body, images)
	}
}

// TestUnreadGroupsOneConversation: a Codex fork copies the history into a new
// session with the same title; the panel shows the conversation once, counted.
func TestUnreadGroupsOneConversation(t *testing.T) {
	app := New(newFakeSource(t))
	now := time.Now()
	app.sessions = []model.Session{
		{Key: "c:codex:a", Engine: "codex", CWD: "/repo", Title: "same", Unread: true, Updated: now.Add(-2 * time.Minute)},
		{Key: "c:codex:b", Engine: "codex", CWD: "/repo", Title: "same", Unread: true, Updated: now},
		{Key: "c:codex:c", Engine: "codex", CWD: "/repo", Title: "", Unread: true, Updated: now.Add(-time.Minute)},
		{Key: "c:codex:d", Engine: "codex", CWD: "/repo", Title: "", Unread: true, Updated: now.Add(-time.Minute)},
	}
	groups := app.unreadSessions()
	if len(groups) != 3 {
		t.Fatalf("groups = %d, want 3 (one conversation, two untitled sessions)", len(groups))
	}
	if groups[0].Session.Key != "c:codex:b" || groups[0].Count != 2 {
		t.Fatalf("newest group = %+v, want the newest session with its count", groups[0])
	}
}

// TestStepsLabelNamesTheWork: the fold's header says what kind of work it
// holds, in the order it first ran, the way the desktop clients do.
func TestStepsLabelNamesTheWork(t *testing.T) {
	hidden := []*model.Block{
		{Kind: model.BlockThinking, Text: "plan"},
		{Kind: model.BlockTool, Tool: &model.Tool{Kind: model.ToolShell}},
		{Kind: model.BlockTool, Tool: &model.Tool{Kind: model.ToolWeb}},
		{Kind: model.BlockTool, Tool: &model.Tool{Kind: model.ToolShell}},
		{Kind: model.BlockTool, Tool: &model.Tool{Kind: model.ToolWeb}},
	}
	if got := stepsLabel(hidden); got != "运行了命令、已搜索网页" {
		t.Fatalf("steps label = %q", got)
	}
	// Without tools the count is the only honest summary.
	if got := stepsLabel(hidden[:1]); got != "中间步骤 · 1 项" {
		t.Fatalf("steps label without tools = %q", got)
	}
}

func TestDurationLabel(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{500 * time.Millisecond, "不到 1 秒"},
		{42 * time.Second, "42 秒"},
		{time.Minute, "1 分钟"},
		{114 * time.Second, "1 分钟 54 秒"},
		{2 * time.Hour, "2 小时"},
		{2*time.Hour + 5*time.Minute, "2 小时 5 分钟"},
	}
	for _, c := range cases {
		if got := durationLabel(c.d); got != c.want {
			t.Fatalf("durationLabel(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

// TestExpandedStepsRender: the open activity list and its bottom-left collapse
// button draw without a panic, inside the conversation list.
func TestExpandedStepsRender(t *testing.T) {
	app := New(newFakeSource(t))
	app.detail.Turns[0].Open = true
	if img := ui.Render(app.View, 1000, 700, 1); img == nil {
		t.Fatal("Render returned nil")
	}
	// A tool row's details open inside the same bounded list.
	for _, b := range app.detail.Turns[0].Blocks {
		if b.Kind == model.BlockTool {
			b.Open = true
		}
	}
	if img := ui.Render(app.View, 1000, 700, 1); img == nil {
		t.Fatal("Render with details returned nil")
	}
}

// TestSendShowsTheMessageBeforeTheTranscriptHasIt: the composer's message is
// on screen as soon as it is sent, and the stored event takes over when it
// lands. Resuming a collected session or reaching a remote machine can take a
// moment, and a send that looks lost is worse than a sending mark.
func TestSendShowsTheMessageBeforeTheTranscriptHasIt(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	// An idle session starts the message as its own turn; a working one puts
	// it in the queue instead, which its own test covers.
	app.sessions[0].Active = false
	if !app.send("show me now") {
		t.Fatal("the send was refused")
	}
	if got, ok := app.echo[key]; !ok || got.Text != "show me now" {
		t.Fatalf("echo = %+v, want the sent text", got)
	}
	app.watching.Wait()
	if _, ok := app.echo[key]; ok {
		t.Fatal("the echo stayed after the transcript had the message")
	}
}

func TestImageOnlySendShowsAttachmentUntilTranscriptArrives(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	app.sessions[0].Active = false
	app.attachments = []string{"/tmp/shot.png"}
	if !app.send("") {
		t.Fatal("image-only send was refused")
	}
	bubble := echoTurn(app.echo[key]).Blocks[0]
	if _, images := message.SplitImages(bubble.Text); !slices.Equal(images, []string{"/tmp/shot.png"}) {
		t.Fatalf("sending bubble did not show the attachment: %q", bubble.Text)
	}
	app.watching.Wait()
	if _, ok := app.echo[key]; ok {
		t.Fatal("sending bubble stayed after the image arrived in the transcript")
	}
}

func TestSendAddsTheTurnAndItsCost(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	if app.detail == nil || len(app.detail.Turns) != 1 {
		t.Fatalf("opened detail = %+v, want one turn", app.detail)
	}
	cost := app.detail.Cost.CostUSD

	app.send("add a cursor test")
	// Wait also orders every state change the watch goroutine makes before the
	// assertions below, without a race or a fixed sleep.
	app.watching.Wait()
	if app.sending[key] {
		t.Fatal("the send did not finish")
	}
	if app.inflight[key] {
		t.Fatal("the composer stayed read-only after the send returned")
	}

	if got := len(app.detail.Turns); got != 2 {
		t.Fatalf("turns = %d, want 2", got)
	}
	turn := app.detail.Turns[len(app.detail.Turns)-1]
	if turn.Status != "done" {
		t.Fatalf("turn status = %q, want done", turn.Status)
	}
	var reply string
	for _, b := range turn.Blocks {
		if b.Kind == model.BlockAssistant {
			reply += b.Text
		}
	}
	if !strings.Contains(reply, "cursor test") {
		t.Fatalf("reply does not mention the prompt: %q", reply)
	}
	if app.detail.Cost.CostUSD <= cost {
		t.Fatalf("cost = %v, want more than %v", app.detail.Cost.CostUSD, cost)
	}
}

// TestNewChatCreatesTheSessionFromTheFirstMessage: the window's choices become
// the new managed session, and the right pane follows it.
func TestNewChatCreatesTheSessionFromTheFirstMessage(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.workspaces = []source.Workspace{{Name: "oneAgent", Path: "/repo/oneAgent"}}
	app.openNewChat("/repo/oneAgent")
	app.watching.Wait() // the engine catalogs arrive

	nc := app.newChat
	if nc == nil {
		t.Fatal("openNewChat did not open the window")
	}
	if nc.Engine != "claude" {
		t.Fatalf("default engine = %q, want claude", nc.Engine)
	}
	// The directory is registered, so the workspace choice follows it.
	if nc.Workspace != "oneAgent" || nc.workspacePath != "/repo/oneAgent" {
		t.Fatalf("workspace = %q, path = %q", nc.Workspace, nc.workspacePath)
	}
	nc.Draft = "设计一个新功能"
	nc.Model = "claude-sonnet-5"
	nc.Effort = "high"
	if !app.createSession() {
		t.Fatalf("createSession refused: %s", nc.Err)
	}
	app.watching.Wait()

	if app.newChat != nil {
		t.Fatal("the new-chat window stayed open")
	}
	if app.selected != "m:new" {
		t.Fatalf("selected = %q, want m:new", app.selected)
	}
	if app.detail == nil || app.detail.Session.Key != "m:new" {
		t.Fatalf("detail = %+v, want the new session", app.detail)
	}
	fs.mu.Lock()
	if len(fs.newReqs) != 1 {
		fs.mu.Unlock()
		t.Fatalf("new session requests = %d, want 1", len(fs.newReqs))
	}
	req := fs.newReqs[0]
	fs.mu.Unlock()
	// The workspace supplies the directory, so the request names only the
	// workspace; the manager refuses the two together.
	if req.Engine != "claude" || req.Dir != "" || req.Workspace != "oneAgent" ||
		req.Text != "设计一个新功能" || req.RequestID == "" || req.Model != "claude-sonnet-5" || req.Effort != "high" {
		t.Fatalf("request = %+v", req)
	}
}

// TestNewChatShowsTheShellBeforeTheSessionExists: the row and the first
// message are on screen as soon as the send leaves the composer, so a slow
// start does not leave the window on an empty pane.
func TestNewChatShowsTheShellBeforeTheSessionExists(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.openNewChat("/repo/oneAgent")
	app.watching.Wait()

	nc := app.newChat
	nc.Draft = "start now"
	if !app.createSession() {
		t.Fatalf("createSession refused: %s", nc.Err)
	}
	// The source has not answered yet; the shell is already the conversation.
	if app.newChat != nil {
		t.Fatal("the new-chat window stayed open")
	}
	sh := app.shellAt(app.selected)
	if sh == nil {
		t.Fatalf("selected = %q, want the new shell", app.selected)
	}
	if _, ok := app.session(sh.Key); !ok {
		t.Fatal("the shell row is not in the list")
	}
	if app.detail == nil || app.detail.Session.Key != sh.Key || len(app.detail.Turns) != 1 ||
		app.detail.Turns[0].Blocks[0].Text != "start now" {
		t.Fatalf("detail = %+v, want the first message waiting", app.detail)
	}
	if !app.inflight[sh.Key] {
		t.Fatal("the shell accepted a second send before the session existed")
	}

	app.watching.Wait()
	if app.shellAt(sh.Key) != nil {
		t.Fatal("the shell stayed after the source answered")
	}
	if app.selected != "m:new" {
		t.Fatalf("selected = %q, want the real session", app.selected)
	}
	if app.detail == nil || app.detail.Session.Key != "m:new" {
		t.Fatalf("detail = %+v, want the real session", app.detail)
	}
}

// TestNewChatFailureKeepsTheMessageForRetry: a session that fails to start
// leaves no row behind and puts the message back in the window, so the same
// text can be sent again.
func TestNewChatFailureKeepsTheMessageForRetry(t *testing.T) {
	fs := newFakeSource(t)
	fs.newErr = errors.New("agent refused to start")
	app := New(fs)
	app.openNewChat("/repo/oneAgent")
	app.watching.Wait()

	nc := app.newChat
	nc.Draft = "keep me"
	if !app.createSession() {
		t.Fatalf("createSession refused: %s", nc.Err)
	}
	if app.shellAt(app.selected) == nil {
		t.Fatal("the shell was not shown")
	}
	app.watching.Wait()

	if len(app.shells) != 0 {
		t.Fatalf("shells = %d after the failure", len(app.shells))
	}
	if app.newChat == nil {
		t.Fatal("the new-chat window did not come back")
	}
	if app.newChat.Draft != "keep me" || !strings.Contains(app.newChat.Err, "agent refused to start") {
		t.Fatalf("retry state: draft %q, err %q", app.newChat.Draft, app.newChat.Err)
	}
}

func TestNewChatAcceptsAnImageWithoutTypedText(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.openNewChat("/repo/oneAgent")
	app.watching.Wait()

	nc := app.newChat
	nc.Attachments = []string{"/tmp/diagram.png"}
	if !app.createSession() {
		t.Fatalf("createSession refused: %s", nc.Err)
	}
	app.watching.Wait()

	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.newReqs) != 1 {
		t.Fatalf("new session requests = %d, want 1", len(fs.newReqs))
	}
	req := fs.newReqs[0]
	if !slices.Equal(req.Images, nc.Attachments) || req.Text != "请查看附件中的图片。" {
		t.Fatalf("request = %+v", req)
	}
}

// TestForkPointsReplacePromptsAndKeepReplies: a branch at an agent reply keeps
// that native message, while a branch at a prompt keeps what came before it, so
// the prompt can be written again instead of being replayed.
func TestForkPointsReplacePromptsAndKeepReplies(t *testing.T) {
	u1 := &model.Block{Kind: model.BlockUser, Text: "one"}
	tool := &model.Block{Kind: model.BlockTool, NativeID: "r1", Tool: &model.Tool{}}
	a1 := &model.Block{Kind: model.BlockAssistant, NativeID: "a1"}
	u2 := &model.Block{Kind: model.BlockUser, Text: "two"}
	a2 := &model.Block{Kind: model.BlockAssistant, NativeID: "a2"}
	tool2 := &model.Block{Kind: model.BlockTool, NativeID: "r3", Tool: &model.Tool{}}
	u3 := &model.Block{Kind: model.BlockUser, Text: "three"}
	a3 := &model.Block{Kind: model.BlockAssistant, NativeID: "a3"}
	d := &model.Detail{Session: model.Session{Engine: "claude"}, Turns: []*model.Turn{
		{Blocks: []*model.Block{u1, tool, a1}},
		{Blocks: []*model.Block{u2, a2}},
		{Blocks: []*model.Block{tool2, u3, a3}},
	}}

	got := forkPoints(d)
	want := map[*model.Block]string{
		u1: "", a1: "a1",
		u2: "a1", a2: "a2",
		u3: "r3", a3: "a3",
	}
	for block, at := range want {
		if got[block].Target.ID != at {
			t.Fatalf("fork point for %q = %q, want %q", block.Kind, got[block].Target.ID, at)
		}
	}
}

// TestForkOpensTheComposerWithThePromptToEdit: the branch action creates
// nothing. It opens the new-conversation window with the prompt in the message
// box, and only sending the edited text branches the session.
func TestForkOpensTheComposerWithThePromptToEdit(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.selected = "m:a"
	app.detail = &model.Detail{
		Session: model.Session{
			Key: "m:a", Engine: "claude", Title: "Fix pricing", CWD: "/repo/oneAgent",
			Model: "claude-opus-5.5", Effort: "high",
		},
		Turns: []*model.Turn{{
			Index:  1,
			Blocks: []*model.Block{{Kind: model.BlockAssistant, Text: "done", NativeID: "msg-1"}},
		}},
	}
	app.openForkChat(app.detail.Session, turnview.ForkAction{Target: engine.ForkTarget{Kind: engine.ForkNative, ID: "msg-1"}}, "改一下这句话")
	app.watching.Wait() // the engine catalog arrives

	nc := app.newChat
	if nc == nil {
		t.Fatal("openForkChat did not open the window")
	}
	if nc.forkKey != "m:a" || nc.forkAt.Target.ID != "msg-1" || nc.Draft != "改一下这句话" {
		t.Fatalf("fork window = key %q at %q draft %q", nc.forkKey, nc.forkAt.Target.ID, nc.Draft)
	}
	if nc.Engine != "claude" || nc.Dir != "/repo/oneAgent" || nc.Machine != "" {
		t.Fatalf("fork window lost the source's place: %+v", nc)
	}

	nc.Draft = "换个说法"
	if !app.createSession() {
		t.Fatalf("createSession refused: %s", nc.Err)
	}
	app.watching.Wait()

	if app.selected != "m:fork" {
		t.Fatalf("selected = %q, want the branch", app.selected)
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.forks) != 1 {
		t.Fatalf("forks = %d, want 1", len(fs.forks))
	}
	if got := fs.forks[0]; got.key != "m:a" || got.at.ID != "msg-1" || got.prompt != "换个说法" {
		t.Fatalf("fork = %+v, want the edited prompt at the message", got)
	}
	if len(fs.newReqs) != 0 {
		t.Fatalf("created %d new sessions, want the branch", len(fs.newReqs))
	}
}

// TestForkAtAnAgentReplyStartsWithAnEmptyComposer: keeping an agent reply has
// no message to edit, so the user writes what comes next.
func TestForkAtAnAgentReplyStartsWithAnEmptyComposer(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.selected = "m:a"
	app.detail = &model.Detail{
		Session: model.Session{
			Key: "m:a", Engine: "claude", Title: "Fix pricing", CWD: "/repo/oneAgent",
		},
		Turns: []*model.Turn{{
			Index:  1,
			Blocks: []*model.Block{{Kind: model.BlockAssistant, Text: "done", NativeID: "msg-1"}},
		}},
	}
	app.openForkChat(app.detail.Session, turnview.ForkAction{Target: engine.ForkTarget{Kind: engine.ForkNative, ID: "msg-1"}}, "")
	app.watching.Wait()

	nc := app.newChat
	if nc == nil {
		t.Fatal("openForkChat did not open the window")
	}
	if nc.Draft != "" || nc.forkAt.Target.ID != "msg-1" {
		t.Fatalf("fork window = draft %q at %q", nc.Draft, nc.forkAt.Target.ID)
	}
	if app.createSession() {
		t.Fatal("createSession accepted an empty branch message")
	}
	if !strings.Contains(nc.Err, "分支") {
		t.Fatalf("err = %q, want it to name the branch", nc.Err)
	}
}

// TestNewChatStartsOnARemoteMachine: a remote directory's "+" opens the same
// window with that machine's catalog, and the request carries the machine so
// the source dispatches a run instead of starting it locally.
func TestNewChatStartsOnARemoteMachine(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.openNewChatMachine("/srv/cloud", "cloud")
	app.watching.Wait()

	nc := app.newChat
	if nc == nil || nc.Machine != "cloud" {
		t.Fatalf("new chat = %+v, want machine cloud", nc)
	}
	if nc.Workspace != noWorkspace || nc.workspacePath != "" {
		t.Fatalf("remote chat adopted a local workspace: %q", nc.Workspace)
	}
	if !nc.enginesLoaded || nc.Engine != "claude" {
		t.Fatalf("remote engines = %+v, engine = %q", nc.engines, nc.Engine)
	}
	nc.Draft = "run this on the cloud machine"
	if !app.createSession() {
		t.Fatalf("createSession refused: %s", nc.Err)
	}
	app.watching.Wait()

	fs.mu.Lock()
	req := fs.newReqs[0]
	fs.mu.Unlock()
	if req.Machine != "cloud" || req.Dir != "/srv/cloud" || req.RequestID == "" {
		t.Fatalf("request = %+v", req)
	}
	if app.selected != "r:cloud:claude:new" {
		t.Fatalf("selected = %q, want the remote session", app.selected)
	}
}

// TestNewChatCreatesAWorkspaceOnARemoteMachine: the remote window can name a
// workspace for its directory; the first message creates it on that machine.
func TestNewChatCreatesAWorkspaceOnARemoteMachine(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.openNewChatMachine("/srv/cloud", "cloud")
	app.watching.Wait()

	nc := app.newChat
	nc.CreateWorkspace = "cloud-agent"
	nc.Draft = "start here"
	if !app.createSession() {
		t.Fatalf("createSession refused: %s", nc.Err)
	}
	app.watching.Wait()

	fs.mu.Lock()
	req := fs.newReqs[0]
	fs.mu.Unlock()
	if req.Machine != "cloud" || req.Dir != "/srv/cloud" || req.CreateWorkspace != "cloud-agent" || req.Workspace != "" {
		t.Fatalf("request = %+v", req)
	}
}

// TestNewChatFieldsFollowEachOther: choosing a workspace sets the directory,
// and editing the directory lets the workspace go, because the manager would
// otherwise run in the workspace and ignore the typed path.
func TestNewChatFieldsFollowEachOther(t *testing.T) {
	app := New(newFakeSource(t))
	app.engines = []source.EngineInfo{{ID: "claude", Name: "Claude Code"}}
	app.enginesLoaded = true
	app.workspaces = []source.Workspace{{Name: "oneAgent", Path: "/repo/oneAgent"}}
	app.openNewChat("")

	nc := app.newChat
	nc.Workspace = "oneAgent"
	app.syncNewChat(nc)
	app.syncNewChat(nc) // Another frame must keep the chosen workspace.
	if nc.Dir != "/repo/oneAgent" || nc.workspacePath != nc.Dir || nc.Workspace != "oneAgent" {
		t.Fatalf("Dir = %q, workspacePath = %q", nc.Dir, nc.workspacePath)
	}
	nc.Dir = "/repo/api"
	app.syncNewChat(nc)
	if nc.Workspace != noWorkspace || nc.workspacePath != "" {
		t.Fatalf("workspace = %q after editing the directory", nc.Workspace)
	}
}

// TestNewChatNeedsADirectory: a message alone cannot start a session; the
// window says what is missing and keeps what was typed.
func TestNewChatNeedsADirectory(t *testing.T) {
	app := New(newFakeSource(t))
	app.engines = []source.EngineInfo{{ID: "claude", Name: "Claude Code"}}
	app.enginesLoaded = true
	app.openNewChat("")
	app.newChat.Draft = "hello"
	if app.createSession() {
		t.Fatal("createSession accepted an empty directory")
	}
	if app.newChat.Err == "" {
		t.Fatal("no error for the empty directory")
	}
	if app.newChat.Draft != "hello" {
		t.Fatalf("draft = %q, want it kept", app.newChat.Draft)
	}
}

// TestViewRendersNewChat is the frame path of the new-conversation window:
// the two comboboxes, the agent chips and the message.
func TestViewRendersNewChat(t *testing.T) {
	app := New(newFakeSource(t))
	app.engines = []source.EngineInfo{{
		ID: "claude", Name: "Claude Code",
		Models:       []string{"claude-opus-5.5"},
		DefaultModel: "claude-opus-5.5",
		Efforts:      []string{"low", "high"},
	}}
	app.enginesLoaded = true
	app.workspaces = []source.Workspace{{Name: "oneAgent", Path: "/repo/oneAgent"}}
	app.openNewChat("/repo/oneAgent")
	app.newChat.Draft = "新对话的第一条消息"
	if img := ui.Render(app.View, 1100, 760, 1); img == nil {
		t.Fatal("Render returned nil")
	}
}

// TestTypedDraftDoesNotWalkTheHistory: once the composer has been typed in,
// Up and Down belong to the caret, on any line.
func TestTypedDraftDoesNotWalkTheHistory(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	app.rememberPrompt(key, "older")
	app.draft = "one\ntwo"
	app.settleHistory(key, 0, 3)
	if app.canBrowseHistory(key) {
		t.Fatal("a typed draft should not walk the history")
	}
	// Clearing the field is an edit too; it does not make the input fresh.
	app.draft = ""
	app.settleHistory(key, 0, 0)
	if app.canBrowseHistory(key) {
		t.Fatal("clearing a touched composer should not start history")
	}
}

// TestMovingTheCaretIsEditing: a click or an arrow inside an empty composer is
// still taking over the input, so Up moves the caret rather than the history.
func TestMovingTheCaretIsEditing(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	app.resetComposer(key)
	app.settleHistory(key, 0, 0)
	if !app.canBrowseHistory(key) {
		t.Fatal("an untouched composer should walk the history")
	}
	app.settleHistory(key, 2, 2)
	if app.canBrowseHistory(key) {
		t.Fatal("a moved caret should edit, not browse")
	}
}

// TestSendMakesTheComposerFreshAgain: a send clears the input, and that empty
// composer is the one place Up walks the history from.
func TestSendMakesTheComposerFreshAgain(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	app.draft = "typed elsewhere"
	app.settleHistory(key, 0, 14)
	if app.canBrowseHistory(key) {
		t.Fatal("a typed draft should not walk the history")
	}
	app.rememberPrompt(key, "sent prompt")
	app.draft = ""
	app.settleHistory(key, 0, 0)
	if !app.canBrowseHistory(key) {
		t.Fatal("after a send the empty composer should walk the history")
	}
}

// TestOpeningASessionWithADraftIsEditing: a draft kept for a session is edited
// text, so its arrows move the caret; an empty composer is fresh.
func TestOpeningASessionWithADraftIsEditing(t *testing.T) {
	app := New(newFakeSource(t))
	key := "c:codex:n1"
	app.drafts[key] = "kept draft"
	app.openSession(key)
	if app.canBrowseHistory(key) {
		t.Fatal("a saved draft should be in edit mode")
	}
	// Clicking away and back with nothing typed: the session reopens with an
	// empty composer.
	app.drafts[key] = ""
	app.draft = ""
	app.openSession(key)
	if !app.canBrowseHistory(key) {
		t.Fatal("a session with an empty composer should walk the history")
	}
}

// TestSkinIsRemembered: the color is part of the window's prefs, loaded when
// the app opens and written when the user picks another one. An unknown saved
// name falls back to the default rather than leaving the window colorless.
func TestSkinIsRemembered(t *testing.T) {
	f := newFakeSource(t)
	f.theme = "enconvo-dark"
	app := New(f)
	if app.theme != "enconvo-dark" {
		t.Fatalf("theme = %q, want the saved dark appearance", app.theme)
	}
	if got, want := themeFor(app.theme, ui.LightTheme()).Accent, palettes["enconvo-dark"].dark.accent; got != want {
		t.Fatalf("accent = %v, want %v", got, want)
	}

	app.setTheme("enconvo")
	deadline := time.Now().Add(time.Second)
	for f.Theme(context.Background()) != "enconvo" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := f.Theme(context.Background()); got != "enconvo" {
		t.Fatalf("saved theme = %q, want enconvo", got)
	}

	f2 := newFakeSource(t)
	f2.theme = "a-skin-from-an-older-build"
	if app := New(f2); app.theme != defaultPalette {
		t.Fatalf("unknown theme = %q, want %q", app.theme, defaultPalette)
	}
}

func TestExternalTerminalAttachesTheOpenSession(t *testing.T) {
	f := newFakeSource(t)
	app := New(f)
	if app.selected == "" || app.detail == nil {
		t.Fatal("New did not open a session")
	}
	app.openExternalTerminal()
	app.watching.Wait()
	if f.attachKey != app.selected {
		t.Fatalf("attach key = %q, want %q", f.attachKey, app.selected)
	}
	if app.sendErr != "" {
		t.Fatalf("unexpected error: %s", app.sendErr)
	}
}

// The sidebar opens the folders of the newest few sessions and lists only
// that many in a long folder. Older folders stay as rows, and the sessions
// past the cap appear when their row is expanded explicitly.
func TestSidebarLeavesOlderSessionsCollapsed(t *testing.T) {
	app := New(newFakeSource(t))
	now := time.Now()
	titles := []string{
		"newest-one", "newest-two", "newest-three", "newest-four", "newest-five",
		"older-six", "older-seven", "older-eight",
	}
	sessions := make([]model.Session, len(titles))
	for i, title := range titles {
		sessions[i] = model.Session{
			Key: title, Title: title, CWD: "/repo/one", Engine: "claude",
			Status: "completed", Updated: now.Add(-time.Duration(i) * time.Minute),
		}
	}
	sessions = append(sessions, model.Session{
		Key: "buried", Title: "buried-session", CWD: "/repo/two", Engine: "claude",
		Status: "completed", Updated: now.Add(-48 * time.Hour),
	})
	app.mode = int(tree.ByDirectory)
	app.sessions = sessions
	app.expanded = map[string]bool{}
	app.showAll = map[string]bool{}

	tt := ui.NewTester(app.View, 1200, 900)
	tt.Frame()
	for _, title := range titles[:tree.VisibleSessions] {
		if !tt.HasText(title) {
			t.Fatalf("missing %s in %v", title, tt.Texts())
		}
	}
	for _, title := range titles[tree.VisibleSessions:] {
		if tt.HasText(title) {
			t.Fatalf("%s should stay hidden until expanded: %v", title, tt.Texts())
		}
	}
	if tt.HasText("buried-session") {
		t.Fatal("a session in an older folder should stay collapsed")
	}
	// /repo/one and /repo/two share a parent, so the older folder is the row
	// "two", not a compressed path. It has to stay on screen while its session
	// stays hidden.
	if !slices.Contains(tt.Texts(), "two") {
		t.Fatalf("the older folder should stay visible: %v", tt.Texts())
	}
	if !tt.HasText("展开其余 3 个") {
		t.Fatalf("missing expand control: %v", tt.Texts())
	}
	if err := tt.Click("展开其余 3 个"); err != nil {
		t.Fatalf("expand rest: %v", err)
	}
	tt.Frame()
	if !tt.HasText("older-six") || tt.HasText("展开其余 3 个") {
		t.Fatalf("rest did not expand: %v", tt.Texts())
	}
	if tt.HasText("buried-session") {
		t.Fatal("expanding one folder opened another")
	}
}

// Without an explicit time window the activity view includes all ages.
func TestFollowViewKeepsFollowedSessions(t *testing.T) {
	now := time.Now()
	old := model.Session{Key: "old", Title: "old", Updated: now.Add(-72 * time.Hour), Followed: true}
	stale := model.Session{Key: "stale", Title: "stale", Updated: now.Add(-72 * time.Hour)}
	recent := model.Session{Key: "recent", Title: "recent", Updated: now}
	app := &App{
		mode:     int(tree.ByActivity),
		sessions: []model.Session{old, stale, recent},
		expanded: map[string]bool{},
	}
	visible := app.homeSessions()
	keys := map[string]bool{}
	for _, session := range visible {
		keys[session.Key] = true
	}
	if !keys["old"] || !keys["recent"] || !keys["stale"] {
		t.Fatalf("visible = %v, want every session in the home list", keys)
	}
}

// The report puts each row on its calendar day and keeps rows outside the
// window out, so a late query result cannot stretch the chart.
func TestBuildUsageReportBucketsDays(t *testing.T) {
	start := time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)
	rows := []model.UsageRow{
		{Time: time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC), Machine: "mac", Model: "claude-sonnet-4.6", Calls: 2, Input: 1_000_000},
		{Time: time.Date(2026, 11, 16, 23, 30, 0, 0, time.UTC), Machine: "mac", Model: "claude-sonnet-4.6", Calls: 1, Input: 1_000_000},
		{Time: time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC), Machine: "cloud", Model: "gpt-5", Calls: 3, Output: 1_000_000},
		{Time: time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC), Machine: "mac", Model: "gpt-5", Calls: 9},
	}
	report := buildUsageReport(rows, start, 7)
	if report.Days != 7 || len(report.Daily) != 7 || len(report.Series) != 2 {
		t.Fatalf("report shape = days %d, daily %d, series %d", report.Days, len(report.Daily), len(report.Series))
	}
	if report.Total.Calls != 6 || len(report.Models) != 2 || len(report.Machines) != 2 {
		t.Fatalf("total = %+v, models = %+v, machines = %+v", report.Total, report.Models, report.Machines)
	}
	if got := []int64{report.Daily[4].Calls, report.Daily[5].Calls, report.Daily[6].Calls}; !slices.Equal(got, []int64{3, 1, 2}) {
		t.Fatalf("daily calls = %v, want [3 1 2]", got)
	}
	if !report.Costly || report.Total.CostUSD <= 0 {
		t.Fatalf("cost = %+v", report.Total)
	}
}

// A window with no priced model is charted by calls, so the page still
// divides the work instead of showing an empty plot.
func TestBuildUsageReportFallsBackToCalls(t *testing.T) {
	now := time.Date(2026, 11, 17, 15, 0, 0, 0, time.UTC)
	rows := []model.UsageRow{{Time: now.Add(-time.Hour), Machine: "mac", Model: "private-model", Calls: 4}}
	report := buildUsageReport(rows, time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC), 7)
	if report.Costly || len(report.Models) != 1 || !report.Models[0].Unpriced {
		t.Fatalf("report = %+v", report)
	}
	if len(report.Series) != 1 || report.Series[0].Values[6] != 4 {
		t.Fatalf("series = %+v", report.Series)
	}
}

// More models than the bars can name fold into one 其他 series instead of
// being left out or drawn as a hole.
func TestBuildUsageReportFoldsRestIntoOther(t *testing.T) {
	now := time.Date(2026, 11, 17, 15, 0, 0, 0, time.UTC)
	var rows []model.UsageRow
	for i, name := range []string{"m0", "m1", "m2", "m3", "m4", "m5"} {
		rows = append(rows, model.UsageRow{Time: now.Add(-time.Hour), Machine: "mac",
			Model: name, Calls: int64(i + 1)})
	}
	report := buildUsageReport(rows, time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC), 7)
	if len(report.Series) != usageBarModels+1 || report.Series[usageBarModels].Name != "其他" {
		t.Fatalf("series = %+v", report.Series)
	}
	if got := report.Series[usageBarModels].Values[6]; got != 3 {
		t.Fatalf("其他 = %v, want 3 calls from models m1 and m0", got)
	}
}

// The settings page renders every tab even when no machine has reported yet.
func TestSettingsRendersEveryTab(t *testing.T) {
	app := New(newFakeSource(t))
	app.openSettings()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if app.settings != nil && !app.settings.loading && !app.settings.usageLoad {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	for tab := range settingsSections {
		app.settings.tab = tab
		if img := ui.Render(app.View, 1000, 700, 1); img == nil {
			t.Fatalf("settings tab %d rendered nil", tab)
		}
	}
}

// The workspace tab is one list: a local workspace and its server group are a
// single row, a group only other machines have shows its environments, and a local
// workspace can be folded into another server workspace with the same repo.
func TestSettingsWorkspaceListMergesIntoAnExistingOne(t *testing.T) {
	f := newFakeSource(t)
	repo := "github.com/acme/oneAgent"
	f.groups = []source.WorkspaceGroup{
		{ID: "ws_a", Name: "oneAgent", Repo: repo, Members: []store.WorkspaceRef{
			{Machine: "mac", Key: "git:" + repo, Name: "oneAgent", Path: "/repo/oneAgent"},
		}},
		{ID: "ws_b", Name: "oneAgent-old", Repo: repo, Members: []store.WorkspaceRef{
			{Machine: "cloud", Key: "name:oneAgent-old", Name: "oneAgent-old", Path: "/srv/oneAgent"},
		}},
		{ID: "ws_c", Name: "notes", Repo: "github.com/acme/notes"},
	}
	f.workspaces = []source.Workspace{{ID: "git:" + repo, Name: "oneAgent", Path: "/repo/oneAgent", GroupID: "ws_a"}}
	app := New(f)
	app.openSettings()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(app.settings.groups) == 3 && len(app.settings.workspaces) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	rows := app.workspaceRows()
	if len(rows) != 3 {
		t.Fatalf("rows = %+v, want one local row and two remote ones", rows)
	}
	if rows[0].Local == nil || rows[0].Group == nil || rows[0].Remote {
		t.Fatalf("first row = %+v, want the local workspace with its group", rows[0])
	}
	if !rows[1].Remote || !rows[2].Remote || rows[1].Group.ID != "ws_b" || rows[2].Group.ID != "ws_c" {
		t.Fatalf("remote rows = %+v", rows[1:])
	}
	targets := workspaceMergeTargets(f.groups, rows[0].Group)
	if len(targets) != 1 || targets[0].ID != "ws_b" {
		t.Fatalf("merge targets = %+v, want only the same-repo workspace", targets)
	}

	app.openWorkspaceEdit(*rows[0].Local)
	app.settings.wsEditMulti = true
	app.settings.tab = 0
	if img := ui.Render(app.View, 1000, 700, 1); img == nil {
		t.Fatal("the edit dialog rendered nil")
	}
	app.mergeWorkspaceInto("ws_a", "ws_b")
	assertMerged(t, f, []string{"ws_a", "ws_b"}, "")
}

// Ticking 多机器 and saving names the local workspace's server group without
// merging anything, which is the only server change a single-machine
// workspace needs.
func TestSettingsNamesAMultiMachineWorkspace(t *testing.T) {
	f := newFakeSource(t)
	repo := "github.com/acme/oneAgent"
	f.groups = []source.WorkspaceGroup{{ID: "ws_a", Name: "oneAgent", Repo: repo}}
	f.workspaces = []source.Workspace{{ID: "git:" + repo, Name: "oneAgent", Path: "/repo/oneAgent", GroupID: "ws_a"}}
	app := New(f)
	app.openSettings()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(app.settings.groups) == 1 && len(app.settings.workspaces) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	app.openWorkspaceEdit(app.settings.workspaces[0])
	app.settings.wsEditName = "Shared agent"
	app.settings.wsEditMulti = true
	app.settings.tab = 0
	if img := ui.Render(app.View, 1000, 700, 1); img == nil {
		t.Fatal("the edit dialog rendered nil")
	}
	app.saveWorkspaceEdit()
	assertMerged(t, f, []string{"ws_a"}, "Shared agent")
}

// A multi-machine workspace lists every machine's directories. The local list
// stays in the top half; another machine's list is saved through its own daemon.
func TestSettingsEditsAnotherMachinesWorkspaceDirectories(t *testing.T) {
	f := newFakeSource(t)
	f.workspaceSaves = make(chan daemonapi.FleetWorkspaceDirectories, 1)
	repo := "github.com/acme/oneAgent"
	f.groups = []source.WorkspaceGroup{{ID: "ws_a", Name: "oneAgent", Repo: repo, Members: []store.WorkspaceRef{
		{Machine: "macbook", Key: "git:" + repo, Name: "oneAgent", Paths: []string{"/repo/oneAgent"}},
		{Machine: "linuxbox", Key: "git:" + repo, Name: "oneAgent", Paths: []string{"/srv/oneAgent"}},
	}}}
	f.workspaces = []source.Workspace{{ID: "git:" + repo, Name: "oneAgent", Path: "/repo/oneAgent", GroupID: "ws_a"}}
	app := New(f)
	app.openSettings()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(app.settings.groups) == 1 && len(app.settings.workspaces) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	app.openWorkspaceEdit(app.settings.workspaces[0])
	app.settings.wsEditMulti = true
	app.settings.tab = 1
	if img := ui.Render(app.View, 1200, 900, 1); img == nil {
		t.Fatal("the multi-machine editor rendered nil")
	}
	member := f.groups[0].Members[1]
	editor := app.remoteWorkspaceDirs(member)
	if !slices.Equal(editor.paths, []string{"/srv/oneAgent"}) {
		t.Fatalf("remote editor opened with %v", editor.paths)
	}
	editor.paths = []string{"/srv/oneAgent", "/srv/docs"}
	app.saveRemoteWorkspaceDirs(member, editor)
	select {
	case req := <-f.workspaceSaves:
		if req.Machine != "linuxbox" || req.Name != "oneAgent" || req.Create ||
			!slices.Equal(req.Paths, []string{"/srv/oneAgent", "/srv/docs"}) {
			t.Fatalf("saved workspace = %+v", req)
		}
	case <-time.After(time.Second):
		t.Fatal("saving another machine's directories did not reach the source")
	}
	app.watching.Wait()
}

// The shared rules belong to the server workspace, so they open in their own
// dialog instead of unfolding under the list row.
func TestWorkspaceRulesOpenAsADialog(t *testing.T) {
	f := newFakeSource(t)
	f.groups = []source.WorkspaceGroup{{ID: "ws_a", Name: "oneAgent", Repo: "github.com/acme/oneAgent"}}
	f.workspaces = []source.Workspace{{ID: "git:github.com/acme/oneAgent", Name: "oneAgent", Path: "/repo/oneAgent", GroupID: "ws_a"}}
	app := New(f)
	app.openSettings()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(app.settings.groups) == 1 && len(app.settings.workspaces) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	app.settings.tab = 1
	app.openWorkspaceRules("ws_a")
	if !app.settings.rulesOpen || app.settings.rules == nil || app.settings.rules.name != "oneAgent" {
		t.Fatalf("rules dialog = %+v", app.settings.rules)
	}
	if img := ui.Render(app.View, 1200, 900, 1); img == nil {
		t.Fatal("the rules dialog rendered nil")
	}
	app.settings.rulesOpen = false
	ui.Render(app.View, 1200, 900, 1)
	if app.settings.rules != nil {
		t.Fatal("closing the dialog kept the editor")
	}
	app.watching.Wait()
}

func assertMerged(t *testing.T, f *fakeSource, ids []string, name string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		merged := append([]string(nil), f.mergedIDs...)
		mergedName := f.mergedName
		f.mu.Unlock()
		if len(merged) == len(ids) {
			if !slices.Equal(merged, ids) || mergedName != name {
				t.Fatalf("merged = %v name = %q, want %v / %q", merged, mergedName, ids, name)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the window never asked the source")
}

func (f *fakeSource) AgentDefaults(machine, agent string) source.AgentDefaults {
	return f.defaults[machine+"/"+agent]
}
func (f *fakeSource) SetAgentDefaults(machine, agent string, defaults source.AgentDefaults) error {
	if f.defaults == nil {
		f.defaults = map[string]source.AgentDefaults{}
	}
	f.defaults[machine+"/"+agent] = defaults
	return nil
}

// The nav's four view tabs, the workspace add button and the filter share one
// line at the sidebar's minimum width. Below it the labels wrap, so the split
// keeps the pane at the floor however far the divider is dragged.
// clickAccess clicks an icon-only control by its accessibility label, the
// way the pointer would: the control shows no text a Click could name.
func clickAccess(t *testing.T, w *ui.Tester, name string) {
	t.Helper()
	w.Frame()
	info, ok := w.Access(name)
	if !ok {
		t.Fatalf("no control named %q", name)
	}
	w.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	w.Frame()
}

func TestSidebarKeepsViewButtonBetweenMachineAndFilter(t *testing.T) {
	app := New(newFakeSource(t))
	app.sidebarWidth = 180
	tt := ui.NewTester(app.View, 1200, 800)
	tt.Frame()
	if app.sidebarWidth != sidebarWidthMin {
		t.Fatalf("sidebar = %.0f, want the %.0f floor", app.sidebarWidth, sidebarWidthMin)
	}
	// The old 视图 dropdown was replaced by always-visible 会话 / 工作空间
	// rows at the top left, directly above the 机器 / 筛选 filter bar.
	if _, ok := tt.Access("视图"); ok {
		t.Fatal("the retired 视图 dropdown is still rendered in the sidebar")
	}
	active, ok := tt.Access("会话")
	if !ok {
		t.Fatalf("missing 会话 navigation row: %v", tt.Texts())
	}
	var x, y float32
	for i, label := range []string{"机器", "筛选"} {
		r, ok := tt.Access(label)
		if !ok {
			t.Fatalf("missing sidebar control %q", label)
		}
		center := r.Bounds.Y + r.Bounds.H/2
		if i > 0 && (r.Bounds.X <= x || center-y > 4 || y-center > 4) {
			t.Fatalf("%q is out of order or wrapped: %+v", label, r.Bounds)
		}
		x, y = r.Bounds.X, center
	}
	if active.Bounds.Y >= y {
		t.Fatalf("会话 %+v should sit above the filter bar at y=%.1f", active.Bounds, y)
	}
	if tt.HasText("活跃时间") || tt.HasText("最近更新时间") || tt.HasText("工作空间 · 全部") {
		t.Fatalf("view and filter options should stay behind 筛选: %v", tt.Texts())
	}
	if err := tt.Click("工作空间"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if app.mode != int(tree.ByWorkspace) || app.pickOpen != "" {
		t.Fatalf("mode = %d pickOpen = %q, want direct workspace mode without a dropdown", app.mode, app.pickOpen)
	}
	if err := tt.Click("会话"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if app.mode != modeHome {
		t.Fatalf("mode = %d, want active sessions", app.mode)
	}
	clickAccess(t, tt, "筛选")
	for _, label := range []string{"工作空间", "状态", "最近更新时间", "Agent"} {
		if !tt.HasText(label) {
			t.Fatalf("missing filter category %q", label)
		}
	}
	choice, ok := tt.Find("最近更新时间")
	if !ok {
		t.Fatal("time category is missing")
	}
	tt.Move(choice.X+choice.W/2, choice.Y+choice.H/2)
	if option, ok := tt.Find("1 天"); !ok || option.X <= choice.X+choice.W {
		t.Fatalf("hover should open time options on the right: %+v", option)
	}
	if err := tt.Click("1 天"); err != nil {
		t.Fatal(err)
	}
	if app.windowChoice != "1 天" {
		t.Fatalf("time filter = %q, want 1 天", app.windowChoice)
	}
	if app.pickOpen != "filter" || !tt.HasText("状态") || !tt.HasText("重置") {
		t.Fatal("choosing an option closed the filter panel")
	}
	reset, ok := tt.Find("重置")
	if !ok || reset.X != choice.X || reset.Y <= choice.Y {
		t.Fatalf("reset %+v must be below the left-hand categories at %+v", reset, choice)
	}
	if got := len(app.filteredSessions()); got != 4 {
		t.Fatalf("filtered workspace sessions = %d, want 4", got)
	}
}

func TestActivityFilterIncludesGroupNamesAndRegisteredDirectories(t *testing.T) {
	app := New(newFakeSource(t))
	now := time.Now()
	app.setSessions([]model.Session{
		{Key: "old", Machine: "macbook", Title: "附加目录的旧会话", CWD: "/secondary/sub", Updated: now, Engine: "codex", Status: "in_progress"},
		{Key: "remote", Machine: "cloud", Remote: true, Title: "远端别名会话", WorkspaceID: "remote-id", Updated: now, Engine: "claude", Status: "completed"},
		{Key: "unrelated", Machine: "cloud", Remote: true, Title: "其他会话", Workspace: "其他工作空间", Updated: now, Engine: "pi", Status: "failed"},
	})
	app.setWorkspaces([]source.Workspace{
		{ID: "local-id", Name: "本地别名", Path: "/primary", Paths: []string{"/primary", "/secondary"}, GroupID: "group-id"},
	})
	app.setWorkspaceGroups([]source.WorkspaceGroup{
		{ID: "group-id", Name: "跨机工作空间", Members: []store.WorkspaceRef{
			{Machine: "cloud", Key: "remote-id", Name: "远端别名"},
		}},
		{ID: "empty-id", Name: "暂无会话的远端工作空间", Members: []store.WorkspaceRef{{Machine: "cloud", Key: "empty"}}},
	})

	tt := ui.NewTester(app.View, 1200, 800)
	tt.Frame()
	clickAccess(t, tt, "筛选")
	if !tt.HasText("暂无会话的远端工作空间") || !tt.HasText("本地别名") {
		t.Fatalf("workspace picker is missing registry entries: %v", tt.Texts())
	}
	if err := tt.Click("跨机工作空间"); err != nil {
		t.Fatal(err)
	}
	if got := app.homeSessions(); len(got) != 2 {
		t.Fatalf("merged workspace filter = %+v, want old local and remote rows", got)
	}
	if err := tt.Click("其他工作空间"); err != nil {
		t.Fatal(err)
	}
	if got := app.homeSessions(); len(got) != 3 || app.pickOpen != "filter" {
		t.Fatalf("workspace selections should combine in the open menu: %+v", got)
	}
	if err := tt.Click("跨机工作空间"); err != nil {
		t.Fatal(err)
	}
	if got := app.homeSessions(); len(got) != 1 || got[0].Key != "unrelated" {
		t.Fatalf("deselecting one workspace should keep the other: %+v", got)
	}
	for _, item := range []string{"跨机工作空间", "Agent", "codex", "claude", "状态", "运行中", "已结束", "最近更新时间", "1 天"} {
		if option, ok := tt.AccessByRole(ui.RoleCheckBox, item); ok {
			tt.ClickAt(option.Bounds.X+option.Bounds.W/2, option.Bounds.Y+option.Bounds.H/2)
		} else if err := tt.Click(item); err != nil {
			t.Fatalf("%s: %v; open=%q category=%q, text=%v", item, err, app.pickOpen, app.filterSection, tt.Texts())
		}
	}
	if got := app.homeSessions(); len(got) != 2 ||
		!slices.Equal(app.engineChoices, []string{"codex", "claude"}) ||
		!slices.Equal(app.statusChoices, []string{"运行中", "已结束"}) {
		t.Fatalf("filters should combine within and across categories: %+v", got)
	}
	app.homeMachine = "cloud"
	if opts := app.homeWorkspaceNames(); slices.Contains(opts, "本地别名") ||
		!slices.Contains(opts, "跨机工作空间") || !slices.Contains(opts, "暂无会话的远端工作空间") {
		t.Fatalf("remote machine workspace options = %v", opts)
	}
	if err := tt.Click("重置"); err != nil {
		t.Fatal(err)
	}
	if got := app.homeSessions(); len(got) != 2 || len(app.workspaceChoices)+len(app.engineChoices)+len(app.statusChoices) != 0 ||
		app.windowChoice != "" || app.homeMachine != "cloud" || app.pickOpen != "filter" {
		t.Fatalf("reset should clear the criteria and keep the machine and menu: %+v", got)
	}
}

func TestWorkspaceViewHidesEmptyAndFilteredOutWorkspaces(t *testing.T) {
	app := New(newFakeSource(t))
	app.mode = int(tree.ByWorkspace)
	app.setWorkspaces([]source.Workspace{
		{ID: "empty", Name: "空工作空间", Path: "/empty"},
		{ID: "active", Name: "有会话的工作空间", Path: "/active"},
	})
	app.setSessions([]model.Session{{
		Key: "row", Title: "样例会话", CWD: "/active", Status: "completed", Updated: time.Now(),
	}})
	_, roots := app.sidebarTree()
	if len(roots) != 1 || roots[0].Name != "有会话的工作空间" {
		t.Fatalf("workspace roots = %+v, want only the nonempty workspace", roots)
	}
	app.statusChoices = []string{"运行中"}
	if _, roots := app.sidebarTree(); len(roots) != 0 {
		t.Fatalf("workspace roots with all sessions filtered out = %+v", roots)
	}
}

func TestSidebarToggleRestoresNavigation(t *testing.T) {
	app := New(newFakeSource(t))
	app.sidebarWidth = 340
	app.draft = "keep the draft"
	selected := app.selected
	window := ui.NewTester(app.View, 1200, 800)
	window.SetTitleBar(ui.TitleBar{Height: 30, Left: 76})
	expanded, ok := window.Find("收起侧边栏")
	if !ok || expanded.X < 76 || !window.HasText("新建对话") {
		t.Fatalf("expanded sidebar missing or blocked by window controls: %v", window.Texts())
	}
	body, hasBody := window.Find("长上下文按档计价")
	composer, hasComposer := window.Find("CLI · Claude")
	if !hasBody || !hasComposer {
		t.Fatal("missing conversation or composer in the expanded layout")
	}
	if err := window.Click("收起侧边栏"); err != nil {
		t.Fatal(err)
	}
	wideBody, _ := window.Find("长上下文按档计价")
	wideComposer, _ := window.Find("CLI · Claude")
	bodyRight, wideRight := body.X+body.W, wideBody.X+wideBody.W
	composerInset := (wideRight - wideComposer.X) - (bodyRight - composer.X)
	if wideBody.W <= body.W || wideRight != 1050 || max(composerInset, -composerInset) > 1 {
		t.Fatalf("closing the sidebar must expand the conversation and composer up to a centered 900-point column: body %+v to %+v, composer %+v to %+v",
			body, wideBody, composer, wideComposer)
	}
	if window.HasText("新建对话") || !app.sidebarCollapsed {
		t.Fatal("sidebar did not collapse")
	}
	collapsed, ok := window.Find("展开侧边栏")
	if !ok || collapsed != expanded {
		t.Fatalf("toggle moved from %+v to %+v", expanded, collapsed)
	}
	if err := window.Click("展开侧边栏"); err != nil {
		t.Fatal(err)
	}
	if !window.HasText("新建对话") || app.sidebarCollapsed || app.sidebarWidth != 340 {
		t.Fatal("sidebar and its width were not restored")
	}
	if app.selected != selected || app.draft != "keep the draft" {
		t.Fatal("toggling the sidebar changed the active conversation")
	}

	window.SetSize(900, 800)
	app.showFiles(workspaceFiles)
	window.Frame()
	if err := window.Click("展开侧边栏"); err != nil {
		t.Fatal(err)
	}
	if !window.HasText("新建对话") || app.filePane != nil {
		t.Fatal("the narrow window did not restore the sidebar")
	}
}

// A list refresh is the point where a closed session leaves the window; its
// running-turn memory must leave with it.
func TestSetSessionsForgetsClosedTurns(t *testing.T) {
	app := &App{
		liveTurns: map[string]*liveTurnState{"gone": {live: true}, "kept": {live: true}},
		readAt:    map[string]time.Time{},
	}
	app.setSessions([]model.Session{{Key: "kept"}})
	if _, ok := app.liveTurns["gone"]; ok {
		t.Fatal("a session the list dropped kept its live turn")
	}
	if _, ok := app.liveTurns["kept"]; !ok {
		t.Fatal("a session still in the list lost its live turn")
	}
}

func TestNewChatUsesTheChosenWorkspaceDirectory(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.workspaces = []source.Workspace{{
		Name: "oneAgent", Path: "/repo/oneAgent", Paths: []string{"/repo/oneAgent", "/other/checkout"},
	}}
	app.openNewChat("/other/checkout")
	app.watching.Wait()
	nc := app.newChat
	if nc.Workspace != "oneAgent" || nc.Dir != "/other/checkout" || !contains(app.directoryOptions(), nc.Dir) {
		t.Fatalf("new chat = %+v", nc)
	}
	nc.Draft = "Start in the other checkout"
	if !app.createSession() {
		t.Fatalf("createSession refused: %s", nc.Err)
	}
	app.watching.Wait()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.newReqs) != 1 || fs.newReqs[0].Dir != "/other/checkout" || fs.newReqs[0].Workspace != "" {
		t.Fatalf("new session requests = %+v", fs.newReqs)
	}
}

func TestSettingsEditsWorkspaceDirectories(t *testing.T) {
	f := newFakeSource(t)
	f.workspaceSaves = make(chan daemonapi.FleetWorkspaceDirectories)
	app := New(f)
	app.settings = &settingsState{
		tab:        1,
		workspaces: []source.Workspace{{Name: "oneAgent", Path: "/repo/oneAgent"}},
		agents:     map[string][]source.EngineInfo{},
		agentErrs:  map[string]string{},
	}
	window := ui.NewTester(app.View, 1200, 900)
	window.Frame()
	if err := window.RightClick("oneAgent"); err != nil {
		t.Fatal(err)
	}
	if err := window.ChooseMenuItem("编辑…"); err != nil {
		t.Fatal(err)
	}
	window.Frame()
	if got := app.settings.wsEditPaths; !slices.Equal(got, []string{"/repo/oneAgent"}) {
		t.Fatalf("opened editor with %v", got)
	}
	if got := app.settings.wsEditName; got != "oneAgent" {
		t.Fatalf("opened editor with name %q", got)
	}
	if err := window.Click("添加目录"); err != nil {
		t.Fatal(err)
	}
	window.Frame()
	if len(app.settings.wsEditPaths) != 2 {
		t.Fatal("a second directory field was not added")
	}
	app.settings.wsEditName = "oneAgent-main"
	app.settings.wsEditPaths[0] = "/new/oneAgent"
	app.settings.wsEditPaths[1] = "/other/checkout"
	window.Frame()
	if err := window.Click("保存"); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-f.workspaceSaves:
		if req.Name != "oneAgent-main" || req.Create || !slices.Equal(req.Paths, []string{"/new/oneAgent", "/other/checkout"}) {
			t.Fatalf("saved workspace = %+v", req)
		}
	case <-time.After(time.Second):
		t.Fatal("saving did not reach the source")
	}
	f.mu.Lock()
	renamedFrom, renamedTo := f.renamedFrom, f.renamedTo
	f.mu.Unlock()
	if renamedFrom != "oneAgent" || renamedTo != "oneAgent-main" {
		t.Fatalf("renamed %q -> %q, want the edited name", renamedFrom, renamedTo)
	}
	app.watching.Wait()
}

// Creating is a dialog opened from the list header, not a form that sits on
// the page: the name and its first directory are filled in and sent together.
func TestSettingsCreatesAWorkspaceFromTheDialog(t *testing.T) {
	f := newFakeSource(t)
	f.workspaceSaves = make(chan daemonapi.FleetWorkspaceDirectories, 1)
	app := New(f)
	app.settings = &settingsState{
		tab:       1,
		agents:    map[string][]source.EngineInfo{},
		agentErrs: map[string]string{},
		machines:  []model.Machine{{Name: "macbook", Local: true}},
	}
	window := ui.NewTester(app.View, 1200, 900)
	window.Frame()
	if err := window.Click("新建…"); err != nil {
		t.Fatal(err)
	}
	window.Frame()
	if !app.settings.wsCreateOpen {
		t.Fatal("the create button did not open the dialog")
	}
	app.settings.wsName, app.settings.wsPaths = "notes", []string{"/Users/me/notes"}
	window.Frame()
	if err := window.Click("创建工作空间"); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-f.workspaceSaves:
		if !req.Create || req.Name != "notes" || !slices.Equal(req.Paths, []string{"/Users/me/notes"}) {
			t.Fatalf("created workspace = %+v", req)
		}
	case <-time.After(time.Second):
		t.Fatal("creating did not reach the source")
	}
	app.watching.Wait()
	if app.settings.wsCreateOpen {
		t.Fatal("the dialog stayed open after creating")
	}
}
