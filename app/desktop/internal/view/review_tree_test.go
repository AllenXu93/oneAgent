package view

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	appsource "github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// The sidebar caches its tree between frames, so grouping a frame must not
// rewrite the tree the next frame reads.
func TestGroupedReviewRowsLeaveTheTreeIntact(t *testing.T) {
	now := time.Now()
	origin := model.Session{Key: "c:codex:source", Machine: "mac", Engine: "codex", NativeID: "source",
		Title: "source", CWD: "/repo/app", Workspace: "app", WorkspaceGroupID: "app",
		Started: now.Add(-2 * time.Hour), Updated: now}
	child := model.Session{Key: "m:review", Machine: "cloud", Engine: "agy", ManagedID: "review",
		Title: "review", CWD: "/cloud/app", Workspace: "app", WorkspaceGroupID: "app",
		Started: now.Add(-time.Hour), Updated: now.Add(-time.Minute), Remote: true}
	source := newFakeSource(t)
	source.rows = []model.Session{origin, child}
	app := New(source)
	app.reviews.tasks = []handoff.Task{{
		CurrentWorkspace: "app",
		Record:           handoff.Record{ID: "handoff", Workspace: "app", Source: reviewRef(origin, origin.NativeID)},
		Child:            &handoff.Child{ID: child.ManagedID},
	}}
	roots := tree.BuildWithWorkspaces(source.rows, tree.ByWorkspace, nil)
	groups, membership := app.reviewGroups()
	first := groupReviewRows(roots, groups, membership)
	second := groupReviewRows(roots, groups, membership)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("second frame differs from the first: %+v vs %+v", first, second)
	}
	if len(roots) != 1 || len(roots[0].Children) != 2 || roots[0].Children[0].Session == nil {
		t.Fatalf("grouping rewrote the shared tree: %+v", roots)
	}
}

func TestHandoffSidebarTree(t *testing.T) {
	now := time.Now()
	origin := model.Session{Key: "c:codex:source", Machine: "mac", Engine: "codex", NativeID: "source",
		Title: "排查 TTFT 与 ssl.read 卡顿", CWD: "/repo/litellm", Workspace: "litellm", WorkspaceGroupID: "litellm",
		Started: now.Add(-2 * time.Hour), Updated: now}
	child := model.Session{Key: "m:review", Machine: "cloud", Engine: "agy", ManagedID: "review", NativeID: "agy-review",
		Title: "Codex 推测文档整理", CWD: "/cloud/litellm", Workspace: "litellm", WorkspaceGroupID: "litellm",
		Started: now.Add(-time.Hour), Updated: now.Add(-time.Minute), Remote: true}
	source := newFakeSource(t)
	source.rows = []model.Session{origin, child}
	app := New(source)
	ref := reviewRef(origin, origin.NativeID)
	app.reviews.tasks = []handoff.Task{{
		CurrentWorkspace: "litellm",
		Record:           handoff.Record{ID: "handoff", Workspace: "litellm", Source: ref, Request: handoff.Request{Machine: "cloud", Engine: "agy"}},
		Child:            &handoff.Child{ID: child.ManagedID},
	}}
	for _, mode := range []tree.Mode{tree.ByActivity, tree.ByWorkspace} {
		roots := tree.BuildWithWorkspaces(source.rows, mode, nil)
		groups, membership := app.reviewGroups()
		roots = groupReviewRows(roots, groups, membership)
		if len(roots) != 1 || len(roots[0].Children) != 1 || roots[0].Count != 2 {
			t.Fatalf("mode %v: linked sessions should only appear beneath one task", mode)
		}
		task := roots[0].Children[0]
		if task.Task == nil || *task.Task != ref || task.Count != 2 || len(task.Children) != 2 ||
			task.Children[0].Session.Key != child.Key || task.Children[1].Session.Key != origin.Key ||
			task.Children[1].Depth != task.Depth+1 {
			t.Fatalf("mode %v: unexpected task and member rows: %+v", mode, task)
		}
	}

	// The task row lives in the tree views; the home list is flat.
	app.mode = int(tree.ByWorkspace)
	view := ui.NewTester(app.View, 1200, 800)
	view.Frame()
	if err := view.Click(origin.Title); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if app.reviews.overview != ref || !view.HasText("任务总览") {
		t.Fatal("selecting the task must open its overview")
	}
	title, ok := view.Find(origin.Title)
	if !ok {
		t.Fatal("task title is missing")
	}
	view.ClickAt(title.X-14, title.Y+title.H/2)
	view.Frame()
	member, found := view.Find(child.Title)
	if (found && member.X < app.sidebarWidth) || app.reviews.overview != ref {
		t.Fatal("the chevron must fold the children without switching views")
	}
	view.ClickAt(title.X-14, title.Y+title.H/2)
	view.Frame()
	if err := view.Click(child.Title); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if app.selected != child.Key || app.reviews.overview != (store.Ref{}) || view.HasText("任务总览") {
		t.Fatal("selecting the child must open its own dialogue")
	}
}

func TestHandoffOverviewRendersSessionTurns(t *testing.T) {
	now := time.Now()
	origin := model.Session{Key: "codex-source", Engine: "codex", Machine: "mac", NativeID: "source"}
	child := model.Session{Key: "agy-child", Engine: "agy", Machine: "cloud", ManagedID: "review", Remote: true}
	f := newFakeSource(t)
	f.rows = []model.Session{origin, child}
	f.events[origin.Key] = []engine.Event{
		{Time: now, TurnID: "turn-1", Type: engine.TypeUser, Text: "看一下实现"},
		{Time: now, TurnID: "turn-1", Type: engine.TypeAssistant, Text: "## 实现结果\n\n**已完成**"},
	}
	f.events[child.Key] = []engine.Event{
		{Time: now, TurnID: "turn-1", Type: engine.TypeUser, Text: "复核实现"},
		{Time: now, TurnID: "turn-1", Type: engine.TypeAssistant, Text: "中间调试输出"},
		{Time: now, TurnID: "turn-1", Type: engine.TypeAssistant, Text: "## 复核结果\n\n**已验证**"},
	}
	app := New(f)
	app.openSession(origin.Key)
	ref := reviewRef(origin, origin.NativeID)
	app.reviews.overview = ref
	app.reviews.tasks = []handoff.Task{{
		Record: handoff.Record{
			ID: "handoff", Source: ref,
			Request:     handoff.Request{Engine: "agy", Machine: child.Machine, Instruction: "复核实现"},
			Requirement: "额外的交接元数据",
		},
		Child: &handoff.Child{ID: child.ManagedID},
	}}

	view := ui.NewTester(app.View, 1400, 900)
	view.Frame()
	lastY := float32(-1)
	for _, label := range []string{"Codex · mac", "看一下实现", "实现结果", "Antigravity · cloud", "复核实现", "复核结果"} {
		el, ok := view.Find(label)
		if !ok || el.Y <= lastY {
			t.Fatalf("expected %q in transcript order, after y=%v (found=%v, y=%v)", label, lastY, ok, el.Y)
		}
		lastY = el.Y
	}
	if view.HasText("**已验证**") || view.HasText("额外的交接元数据") || view.HasText("中间调试输出") {
		t.Fatal("overview exposed unformatted Markdown, handoff metadata or a folded step")
	}
	if err := view.Click("运行步骤"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if !view.HasText("中间调试输出") {
		t.Fatal("the overview must use the conversation's expandable trace")
	}
}

type fakeReviewSource struct {
	last appsource.Reviewer
	*fakeSource
	actions  chan daemonapi.ReviewAction
	scanErr  error
	scope    *handoff.ReviewScope
	startErr error
}

func (f *fakeReviewSource) LastReviewer() appsource.Reviewer           { return f.last }
func (f *fakeReviewSource) SetLastReviewer(r appsource.Reviewer) error { f.last = r; return nil }

func (f *fakeReviewSource) Review(_ context.Context, p daemonapi.ReviewAction) (daemonapi.ReviewResult, error) {
	if f.actions != nil && p.Action != "watch" {
		f.actions <- p
	}
	switch p.Action {
	case "loop-start":
		return daemonapi.ReviewResult{LoopStarted: true}, f.startErr
	case "scan":
		if f.scanErr != nil {
			return daemonapi.ReviewResult{}, f.scanErr
		}
		if f.scope != nil {
			return daemonapi.ReviewResult{Scope: f.scope}, nil
		}
		return daemonapi.ReviewResult{Scope: &handoff.ReviewScope{
			Group:   "ws-k8s",
			Targets: []store.WorkspaceRef{{Machine: "mac", Key: "ws-k8s", Name: "demo-server"}},
		}}, nil
	case "publish":
		return daemonapi.ReviewResult{Record: &handoff.Record{ID: "rec-linked-1"}}, nil
	case "start":
		return daemonapi.ReviewResult{}, f.startErr
	default:
		return daemonapi.ReviewResult{}, nil
	}
}

func TestComposerReusesTaskRecipientAndPreservesDrafts(t *testing.T) {
	now := time.Now()
	origin := model.Session{Key: "origin", Engine: "codex", Machine: "mac", NativeID: "root",
		Title: "原任务", WorkspaceID: "app", CWD: "/repo/app", Updated: now}
	first := model.Session{Key: "claude-1", Engine: "claude", Machine: "mac", NativeID: "review-one",
		Title: "边界审查", WorkspaceID: "app", CWD: "/repo/app", Updated: now.Add(-time.Minute)}
	second := model.Session{Key: "claude-2", Engine: "claude", Machine: "mac", NativeID: "review-two",
		Title: "完整审查", WorkspaceID: "app", CWD: "/repo/app", Updated: now}
	unrelated := model.Session{Key: "other", Engine: "claude", Machine: "mac", NativeID: "other-task",
		Title: "另一任务", WorkspaceID: "app", CWD: "/repo/app", Updated: now.Add(time.Minute)}
	base := newFakeSource(t)
	base.rows = []model.Session{origin, first, second, unrelated}
	src := &fakeReviewSource{fakeSource: base, actions: make(chan daemonapi.ReviewAction, 4)}
	app := New(src)
	root := reviewRef(origin, origin.NativeID)
	for _, s := range []model.Session{first, second} {
		app.reviews.tasks = append(app.reviews.tasks, handoff.Task{
			Record: handoff.Record{ID: s.Key, Source: root, Request: handoff.Request{Engine: s.Engine, Machine: s.Machine}},
			Child:  &handoff.Child{NativeID: s.NativeID},
		})
	}
	app.openSession(origin.Key)
	app.drafts[first.Key] = "Claude 单聊的草稿"
	app.draft = "请检查重试失败"
	view := ui.NewTester(app.View, 1400, 900)
	view.Frame()
	click := func(labels ...string) {
		t.Helper()
		for _, label := range labels {
			if err := view.Click(label); err != nil {
				t.Fatal(err)
			}
			view.Frame()
		}
	}
	click("发给 Codex · 原任务", "Claude")
	if app.selected != second.Key || app.reviews.overview != root || app.draft != "请检查重试失败" {
		t.Fatalf("default recipient = %s, task = %v, draft = %q", app.selected, app.reviews.overview, app.draft)
	}
	click("发给 Claude · 完整审查", "续聊 Claude · 边界审查")
	click("发给 Claude · 边界审查", "Codex", "发给 Codex · 原任务", "Claude")
	if app.selected != first.Key || app.draft != "请检查重试失败" {
		t.Fatalf("switch back chose %s with draft %q", app.selected, app.draft)
	}
	if !app.send(app.draft) {
		t.Fatal("could not send to the existing recipient")
	}
	app.watching.Wait()
	events, _ := src.Events(context.Background(), first.Key)
	if len(events) == 0 || events[0].Text != "请检查重试失败" {
		t.Fatalf("existing recipient did not get the message: %+v", events)
	}
	select {
	case action := <-src.actions:
		t.Fatalf("continuing an existing session called handoff: %+v", action)
	default:
	}
	app.openSession(first.Key)
	if app.draft != "Claude 单聊的草稿" {
		t.Fatalf("the recipient's previous draft was lost: %q", app.draft)
	}
}

func TestComposerCreatesLinkedSessionOnlyOnSend(t *testing.T) {
	base := newFakeSource(t)
	src := &fakeReviewSource{fakeSource: base, actions: make(chan daemonapi.ReviewAction, 8), startErr: errors.New("gateway disconnected")}
	app := New(src)
	app.draft = "独立审查重试逻辑"
	view := ui.NewTester(app.View, 1400, 900)
	view.Frame()
	click := func(labels ...string) {
		t.Helper()
		for _, label := range labels {
			if err := view.Click(label); err != nil {
				t.Fatal(err)
			}
			view.Frame()
		}
	}
	next := func(kind string) daemonapi.ReviewAction {
		t.Helper()
		select {
		case action := <-src.actions:
			if action.Action != kind {
				t.Fatalf("action = %+v, want %s", action, kind)
			}
			return action
		default:
			t.Fatalf("missing %s action", kind)
			return daemonapi.ReviewAction{}
		}
	}
	click("CLI · Claude", "＋ 新建 Claude 关联会话")
	next("scan")
	if !view.HasText("新建 Claude 关联会话") {
		t.Fatal("new-session state is not visible")
	}
	click("返回续聊")
	if app.draft != "独立审查重试逻辑" || len(src.actions) != 0 {
		t.Fatal("returning to continue should preserve the draft and leave the handoff unpublished")
	}
	click("CLI · Claude", "＋ 新建 Claude 关联会话", "创建并发送")
	next("scan")
	if action := next("publish"); action.Request.Engine != "claude" || action.Request.Instruction != "独立审查重试逻辑" {
		t.Fatalf("new session did not use the pending message: %+v", action)
	}
	failed := next("start")
	if app.draft != "独立审查重试逻辑" {
		t.Fatal("a failed start lost the draft")
	}
	src.startErr = nil
	click("重试启动")
	if retry := next("start"); retry.ID != failed.ID || app.draft != "" {
		t.Fatalf("retry did not reuse the original handoff: %+v, draft = %q", retry, app.draft)
	}
}

func TestLinkedCreateUsesSourceDirectoryWithoutRegistration(t *testing.T) {
	for _, workspace := range []string{"", "sidebar-only"} {
		t.Run("workspace="+workspace, func(t *testing.T) {
			base := newFakeSource(t)
			origin := base.rows[0]
			origin.Machine, origin.NativeID, origin.CWD = "mac", "native", "/repo/nested"
			origin.Workspace, origin.WorkspaceID, origin.WorkspaceOverride = workspace, workspace, workspace
			base.rows = []model.Session{origin}
			src := &fakeReviewSource{fakeSource: base, actions: make(chan daemonapi.ReviewAction, 8),
				scope: &handoff.ReviewScope{Targets: []store.WorkspaceRef{{Machine: origin.Machine, Path: origin.CWD}}}}
			app := New(src)
			app.openSession(origin.Key)
			app.openLinkedCreate(origin, "claude", "继续核对")
			view := ui.NewTester(app.View, 1400, 900)
			view.Frame()
			if form := app.reviews.create; form == nil || form.err != "" || form.scope == nil {
				t.Fatalf("directory scan failed: %+v", form)
			}
			if !view.HasText("目标 · mac · " + origin.CWD) {
				t.Fatalf("missing current directory: %v", view.Texts())
			}
			if err := view.Click("创建并发送"); err != nil {
				t.Fatal(err)
			}
			if len(src.actions) != 3 {
				t.Fatalf("expected scan, publish and start, got %d actions: %v", len(src.actions), view.Texts())
			}
			scan, publish, start := <-src.actions, <-src.actions, <-src.actions
			if scan.Action != "scan" || publish.Action != "publish" || publish.Key != origin.Key ||
				!publish.Request.UseWorkspace || publish.Request.Machine != origin.Machine || start.Action != "start" {
				t.Fatalf("unexpected actions: %+v %+v %+v", scan, publish, start)
			}
			app.scanReview(origin, "agy")
			if app.reviews.form == nil || app.sendErr != "" {
				t.Fatalf("composer did not scan the source directory: %s", app.sendErr)
			}
		})
	}
}

func TestLinkedCreateScanFinishes(t *testing.T) {
	origin := model.Session{Key: "codex-source", Engine: "codex", Machine: "mac", WorkspaceID: "ws-k8s"}
	for _, tc := range []struct {
		name string
		busy bool
		err  error
	}{
		{name: "another handoff is busy", busy: true},
		{name: "scan failed", err: errors.New("workspace unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeReviewSource{fakeSource: newFakeSource(t), scanErr: tc.err}
			app := New(src)
			app.reviews.busy = tc.busy
			// New has no window attached, so the scan runs before this returns.
			app.openLinkedCreate(origin, "claude", "继续核对")

			form := app.reviews.create
			if form == nil || form.scanning {
				t.Fatalf("linked create still shows workspace loading: %+v", form)
			}
			if tc.err != nil {
				if form.err == "" || form.scope != nil {
					t.Fatalf("scan error did not reach the form: %+v", form)
				}
			} else if form.err != "" || form.scope == nil {
				t.Fatalf("scan scope did not reach the form: %+v", form)
			}
		})
	}
}

func TestHandoffOverviewFixedHeaderAndLinkedCreate(t *testing.T) {
	now := time.Now()
	origin := model.Session{
		Key: "codex-source", Engine: "codex", Machine: "mac", NativeID: "source",
		Title: "启动 Velero 最新前后端", CWD: "/repo/demo-server", Workspace: "demo-server", WorkspaceID: "ws-k8s",
		Model: "gpt-6.2-sol", Status: "completed", Updated: now,
	}
	child := model.Session{
		Key: "agy-child", Engine: "agy", Machine: "mac", ManagedID: "review", NativeID: "agy-1",
		Title: "Velero 代码审查与修复", CWD: "/repo/demo-server", Workspace: "demo-server", WorkspaceID: "ws-k8s",
		Model: "gemini-4-neon-high", Status: "in_progress", Active: true, Updated: now,
	}
	base := newFakeSource(t)
	base.rows = []model.Session{origin, child}
	base.events[origin.Key] = []engine.Event{
		{Time: now, TurnID: "turn-1", Type: engine.TypeUser, Text: "启动最新的 Velero 前后端"},
		{Time: now, TurnID: "turn-1", Type: engine.TypeAssistant, Text: "已启动"},
	}
	base.events[child.Key] = []engine.Event{
		{Time: now, TurnID: "turn-1", Type: engine.TypeUser, Text: "审查回滚逻辑"},
	}
	src := &fakeReviewSource{fakeSource: base, actions: make(chan daemonapi.ReviewAction, 8)}
	app := New(src)
	app.openSession(child.Key)
	ref := reviewRef(origin, origin.NativeID)
	app.reviews.overview = ref
	app.reviews.tasks = []handoff.Task{{
		Record: handoff.Record{
			ID: "handoff-1", Source: ref,
			Request: handoff.Request{Engine: "agy", Machine: "mac", Instruction: "审查回滚逻辑"},
		},
		Child: &handoff.Child{ID: child.ManagedID, NativeID: child.NativeID},
	}}

	view := ui.NewTester(app.View, 1400, 900)
	view.Frame()
	// Even though composer recipient is child (agy-child), the overview header must stay fixed on the main task.
	if !view.HasText("启动 Velero 最新前后端") || !view.HasText("1 个会话运行中") {
		t.Fatalf("overview header must stay fixed on main task: %v", view.Texts())
	}
	if err := view.Click("＋ 新建关联会话"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if app.reviews.create == nil || app.reviews.create.engine != "codex" {
		t.Fatalf("linked create form did not default to main session engine: %+v", app.reviews.create)
	}
	// Wait for scan action.
	select {
	case act := <-src.actions:
		if act.Action != "scan" || act.Key != origin.Key {
			t.Fatalf("first action = %+v, want scan on origin", act)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for scan")
	}
	view.Frame()
	if err := view.Click("带入这轮任务"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if app.reviews.create.draft != "启动最新的 Velero 前后端" {
		t.Fatalf("prefilled draft = %q", app.reviews.create.draft)
	}
	if err := view.Click("创建并发送"); err != nil {
		t.Fatal(err)
	}
	var published, started bool
	for range 2 {
		select {
		case act := <-src.actions:
			switch act.Action {
			case "publish":
				if !act.Request.UseWorkspace || act.Request.Engine != "codex" || act.Request.Instruction != "启动最新的 Velero 前后端" {
					t.Fatalf("unexpected publish request: %+v", act.Request)
				}
				published = true
			case "start":
				if act.ID != "rec-linked-1" {
					t.Fatalf("unexpected start id: %q", act.ID)
				}
				started = true
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for publish/start")
		}
	}
	if !published || !started {
		t.Fatalf("published=%v started=%v", published, started)
	}
}

func TestLinkedCreateReusesTaskGroupWorktreeBranch(t *testing.T) {
	now := time.Now()
	origin := model.Session{
		Key: "codex-root", Engine: "codex", Machine: "mac", NativeID: "root-1",
		Title: "主任务", CWD: "/repo/app", Workspace: "app", WorkspaceID: "ws-app",
		Updated: now,
	}
	child := model.Session{
		Key: "agy-child", Engine: "agy", Machine: "mac", NativeID: "child-1", ManagedID: "m-1",
		Title: "子任务", CWD: "/state/worktrees/abcdef123456/feat-shared", Workspace: "app", WorkspaceID: "ws-app",
		Updated: now,
	}
	base := newFakeSource(t)
	base.rows = []model.Session{origin, child}
	src := &fakeReviewSource{fakeSource: base, actions: make(chan daemonapi.ReviewAction, 4)}
	app := New(src)
	ref := reviewRef(origin, origin.NativeID)
	app.reviews.tasks = []handoff.Task{{
		Record: handoff.Record{
			ID: "handoff-wt", Source: ref,
			Request: handoff.Request{Engine: "agy", Machine: "mac", Instruction: "审查", Worktree: "feat-shared"},
		},
		Child: &handoff.Child{ID: child.ManagedID, NativeID: child.NativeID},
	}}

	app.openLinkedCreate(origin, "claude", "核对测试")
	if app.reviews.create == nil {
		t.Fatal("expected linked create form")
	}
	if !app.reviews.create.useWorktree || !app.reviews.create.hasGroupWorktree || app.reviews.create.worktree != "feat-shared" {
		t.Fatalf("expected form to inherit group worktree feat-shared, got %+v", app.reviews.create)
	}
}

func TestReviewGroupsChronologicalOrderAndSubagentNotificationSuppressed(t *testing.T) {
	baseTime := time.Date(2026, 11, 26, 18, 0, 0, 0, time.UTC)
	root := model.Session{
		Key: "codex-root", Engine: "codex", Machine: "mac", NativeID: "root-1",
		Title: "主任务", Started: baseTime, Updated: baseTime.Add(5 * time.Minute),
	}
	older := model.Session{
		Key: "agy-1", Engine: "agy", Machine: "mac", NativeID: "child-old", ManagedID: "m-old",
		Title: "较早子会话", Started: baseTime.Add(10 * time.Minute), Updated: baseTime.Add(12 * time.Minute),
	}
	newer := model.Session{
		Key: "codex-2", Engine: "codex", Machine: "mac", NativeID: "child-new", ManagedID: "m-new",
		Title: "最新子会话", Started: baseTime.Add(30 * time.Minute), Updated: baseTime.Add(31 * time.Minute),
	}
	sub := model.Session{
		Key: "codex-sub", Engine: "codex", Machine: "mac", NativeID: "sub-1",
		ParentThreadID: "root-1", Title: "子 Agent", Updated: baseTime.Add(40 * time.Minute),
	}
	f := newFakeSource(t)
	f.rows = []model.Session{root, older, newer, sub}
	app := New(f)
	app.sessions = f.rows
	ref := reviewRef(root, root.NativeID)
	// Deliberately put newer task before older task (like SHA-256 hash order).
	app.reviews.tasks = []handoff.Task{
		{
			Record: handoff.Record{ID: "000-newer", Source: ref, Request: handoff.Request{Engine: "codex", Machine: "mac"}},
			Child:  &handoff.Child{ID: newer.ManagedID, NativeID: newer.NativeID},
		},
		{
			Record: handoff.Record{ID: "fff-older", Source: ref, Request: handoff.Request{Engine: "agy", Machine: "mac"}},
			Child:  &handoff.Child{ID: older.ManagedID, NativeID: older.NativeID},
		},
	}
	groups, _ := app.reviewGroups()
	g := groups[ref]
	if g == nil || len(g.sessions) != 3 {
		t.Fatalf("group = %+v", g)
	}
	if g.sessions[0].Key != root.Key || g.sessions[1].Key != older.Key || g.sessions[2].Key != newer.Key {
		t.Fatalf("unexpected chronological order: %s, %s, %s", g.sessions[0].Key, g.sessions[1].Key, g.sessions[2].Key)
	}

	notified := 0
	app.receiveCompletions([]appsource.TurnCompletion{
		{Session: sub.Key, TurnID: "t-sub", Status: "completed"},
	}, false, func(mygo.NotificationOptions) { notified++ })
	if notified != 0 || len(app.completions.unread) != 0 {
		t.Fatalf("subagent completion should not notify: notified=%d unread=%d", notified, len(app.completions.unread))
	}
}

func TestSidebarTaskTitleStaysOnOneLine(t *testing.T) {
	app := New(newFakeSource(t))
	ref := store.Ref{Machine: "mac", Engine: "codex", NativeID: "task"}
	height := func(title string) float32 {
		t.Helper()
		open := false
		view := ui.NewTester(func(c *ui.Context) {
			row := ui.Row(c).Width(170)
			app.reviewTaskRow(c, ui.TreeItemParts{Row: row}, &tree.Node{Name: title, Task: &ref, Depth: 1}, &open, nil)
		}, 170, 160)
		view.Frame()
		item, ok := view.Access(title)
		if !ok {
			t.Fatalf("task title missing: %v", view.Texts())
		}
		return item.Bounds.H
	}
	if short, long := height("工作区交接"), height("核对共享工作区与运行规则后，在另一个环境打开关联会话并继续原任务"); short != long {
		t.Fatalf("long task title uses a different row height: short %.1f, long %.1f", short, long)
	}
}
