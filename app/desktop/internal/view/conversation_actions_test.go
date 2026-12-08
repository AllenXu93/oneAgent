package view

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/daemonapi"
	"github.com/AllenXu93/oneAgent/handoff"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

func TestNewChatToolbarFitsOneLineWhenThereIsSpace(t *testing.T) {
	worktree := t.TempDir()
	if err := os.Mkdir(filepath.Join(worktree, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	src := newFakeSource(t)
	src.engineCatalog = []source.EngineInfo{{
		ID: "agy", Name: "Antigravity CLI", Installed: true,
		Models: []string{"gemini-4-neon-medium"}, Efforts: []string{"medium"},
	}}
	app := New(src)
	app.setWorkspaces([]source.Workspace{{Name: "k8s-manager", Path: worktree}})
	app.openNewChat(worktree)
	app.newChat.Model = "gemini-4-neon-medium"

	for _, width := range []int{1180, 760} {
		view := ui.NewTester(app.View, width, 800)
		view.Frame()
		center := func(label string) float32 {
			t.Helper()
			item, ok := view.Access(label)
			if !ok || item.Bounds.W <= 0 || item.Bounds.X+item.Bounds.W > float32(width) {
				t.Fatalf("%d: toolbar control %q outside window: %+v", width, label, item.Bounds)
			}
			return item.Bounds.Y + item.Bounds.H/2
		}
		top := center("环境 · 本机")
		for _, label := range []string{"k8s-manager", "Antigravity CLI", "gemini-4-neon-medium"} {
			if math.Abs(float64(center(label)-top)) > 0.5 {
				t.Fatalf("%d: selector %q split from the environment", width, label)
			}
		}
		action := center("创建并发送")
		for _, label := range []string{"推理 · 默认", "共用目录"} {
			if math.Abs(float64(center(label)-action)) > 0.5 {
				t.Fatalf("%d: action %q split from the send button", width, label)
			}
		}
		if width == 1180 && math.Abs(float64(action-top)) > 0.5 {
			t.Fatalf("wide toolbar takes two lines: selectors %.1f, actions %.1f", top, action)
		}
		if width == 760 && action <= top {
			t.Fatalf("narrow toolbar did not wrap after the selectors: selectors %.1f, actions %.1f", top, action)
		}
	}
}

func TestGlobalNewChatSelectsRemoteWorkspaceAndRetainsDraftOffline(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.machines = []model.Machine{{Name: "macbook", Local: true, Online: true}, {Name: "demo-cloud", Online: true}}
	app.setWorkspaceGroups([]source.WorkspaceGroup{{
		ID: "cloud", Name: "腾讯云工作区",
		Members: []store.WorkspaceRef{{Machine: "demo-cloud", Key: "remote-ws", Name: "腾讯云工作区", Path: "/srv/workspace"}},
	}})
	app.openNewChat("")
	app.newChat.Draft = "仅在云端运行"
	app.changeNewChatMachine(app.newChat, "demo-cloud")
	app.watching.Wait()
	nc := app.newChat
	if nc.Dir != "" || nc.Draft != "仅在云端运行" || nc.Engine != "claude" {
		t.Fatalf("remote form = %+v", nc)
	}
	view := ui.NewTester(app.View, 1040, 800)
	view.Frame()
	for _, label := range []string{"选择工作区", "腾讯云工作区"} {
		if err := view.Click(label); err != nil {
			t.Fatal(err)
		}
		view.Frame()
	}
	if nc.Dir != "/srv/workspace" {
		t.Fatalf("selected directory = %q", nc.Dir)
	}
	want := []string{"环境 · demo-cloud", "腾讯云工作区", "Claude Code (demo-cloud)", "默认（claude-opus-5.5）"}
	for _, width := range []int{1040, 760} {
		tester := ui.NewTester(app.View, width, 800)
		tester.Frame()
		first, ok := tester.Access(want[0])
		if !ok {
			t.Fatalf("environment missing at %v: %v", width, tester.Texts())
		}
		for _, label := range want[1:] {
			item, ok := tester.Access(label)
			center := item.Bounds.Y + item.Bounds.H/2
			baseline := first.Bounds.Y + first.Bounds.H/2
			if !ok || math.Abs(float64(center-baseline)) > 0.5 || item.Bounds.X+item.Bounds.W > float32(width) {
				t.Fatalf("control %q at %v: %+v (environment %+v)", label, width, item.Bounds, first.Bounds)
			}
		}
	}
	view.Frame()
	env, envOK := view.Access("环境 · demo-cloud")
	send, sendOK := view.Access("创建并发送")
	if !envOK || !sendOK || math.Abs(float64(env.Bounds.Y+env.Bounds.H/2-send.Bounds.Y-send.Bounds.H/2)) > 0.5 {
		t.Fatalf("remote controls should fit on one line at 1040 points: environment %+v, send %+v", env.Bounds, send.Bounds)
	}
	app.machines[1].Online = false
	if app.createSession() || !strings.Contains(nc.Err, "离线") || nc.Draft != "仅在云端运行" {
		t.Fatalf("offline form = %+v", nc)
	}
	app.machines[1].Online = true
	if !app.createSession() {
		t.Fatalf("send after reconnect: %s", nc.Err)
	}
	app.watching.Wait()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.newReqs) != 1 || fs.newReqs[0].Machine != "demo-cloud" || fs.newReqs[0].Dir != "/srv/workspace" {
		t.Fatalf("new requests = %+v", fs.newReqs)
	}
}

func TestExplicitConversationActionsKeepCreateAndHandoffDistinct(t *testing.T) {
	base := newFakeSource(t)
	origin, recipient := base.rows[0], base.rows[1]
	origin.NativeID, origin.WorkspaceID, origin.Machine = "source-native", "ws-k8s", "mac"
	recipient.NativeID, recipient.WorkspaceID, recipient.Machine = "peer-native", "ws-k8s", "mac"
	base.rows = []model.Session{origin, recipient}
	src := &fakeReviewSource{fakeSource: base, actions: make(chan daemonapi.ReviewAction, 8)}
	app := New(src)
	app.openSession(origin.Key)
	view := ui.NewTester(app.View, 1400, 900)
	view.Frame()
	if view.HasText("交接任务") || !view.HasText("对话操作") {
		t.Fatal("conversation actions should be inside the composer menu")
	}
	if err := view.Click("＋ 新建关联对话"); err != nil {
		t.Fatal(err)
	}
	if form := app.reviews.create; form == nil || form.handoff || form.recipient != "" {
		t.Fatalf("create form = %+v", form)
	}
	app.reviews.create = nil
	app.reviews.tasks = []handoff.Task{{
		Record: handoff.Record{Source: reviewRef(origin, origin.NativeID),
			Request: handoff.Request{Machine: "mac", Engine: recipient.Engine}},
		Child: &handoff.Child{NativeID: recipient.NativeID},
	}}
	view.Frame()
	if err := view.Click("对话操作"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if !view.HasText("续聊关联对话") {
		t.Fatal("the existing peer should be available for resume")
	}
	if err := view.Click("交接任务"); err != nil {
		t.Fatal(err)
	}
	form := app.reviews.create
	if form == nil || !form.handoff || form.recipient != recipient.Key || !strings.Contains(form.draft, "修复长上下文计价") {
		t.Fatalf("handoff form = %+v", form)
	}
	form.draft = "请继续验证长上下文边界"
	app.submitLinkedCreate(form)
	if app.selected != recipient.Key || app.reviews.handoffFrom != origin.Key {
		t.Fatalf("selected = %q, handoff source = %q", app.selected, app.reviews.handoffFrom)
	}
	events, err := base.Events(t.Context(), recipient.Key)
	if err != nil || len(events) < 2 || events[len(events)-2].Text != form.draft {
		t.Fatalf("recipient history = %+v, error = %v", events, err)
	}
	for len(src.actions) > 0 {
		if action := <-src.actions; action.Action != "scan" {
			t.Fatalf("existing recipient unexpectedly published a new conversation: %+v", action)
		}
	}
}

func TestHandoffContinuesRelatedRemoteConversationOutsideNewSessionScope(t *testing.T) {
	base := newFakeSource(t)
	origin, peer := base.rows[0], base.rows[1]
	origin.NativeID, origin.WorkspaceID, origin.Machine = "source-native", "ws-k8s", "mac"
	peer.NativeID, peer.WorkspaceID, peer.Machine, peer.Remote = "peer-native", "ws-cloud", "demo-cloud", true
	peer.Title = "云端已关联对话"
	base.rows = []model.Session{origin, peer}
	src := &fakeReviewSource{fakeSource: base, actions: make(chan daemonapi.ReviewAction, 8)}
	app := New(src)
	app.machines = []model.Machine{{Name: "mac", Local: true, Online: true}, {Name: "demo-cloud", Online: true}}
	app.openSession(origin.Key)
	app.reviews.tasks = []handoff.Task{{
		Record: handoff.Record{Source: reviewRef(origin, origin.NativeID), Request: handoff.Request{Machine: peer.Machine, Engine: peer.Engine}},
		Child:  &handoff.Child{NativeID: peer.NativeID},
	}}
	view := ui.NewTester(app.View, 1280, 900)
	view.Frame()
	if err := view.Click("对话操作"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if err := view.Click("交接任务"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	form := app.reviews.create
	if form == nil || form.recipient != peer.Key || !view.HasText("发送交接说明") {
		t.Fatalf("related cloud conversation unavailable: %v", view.Texts())
	}
	form.draft = "继续原任务"
	if err := view.Click("发送交接说明"); err != nil {
		t.Fatal(err)
	}
	if app.selected != peer.Key || app.reviews.handoffFrom != origin.Key {
		t.Fatalf("selected = %q, handoff source = %q", app.selected, app.reviews.handoffFrom)
	}
	for len(src.actions) > 0 {
		if action := <-src.actions; action.Action != "scan" {
			t.Fatalf("existing recipient unexpectedly created a new conversation: %+v", action)
		}
	}
}

func TestLinkedHandoffExplainsUnmappedTarget(t *testing.T) {
	base := newFakeSource(t)
	origin := base.rows[0]
	origin.NativeID, origin.WorkspaceID, origin.Machine = "source-native", "ws-k8s", "mac"
	base.rows[0] = origin
	local := store.WorkspaceRef{Machine: "mac", Key: origin.WorkspaceID, Name: origin.Workspace, Path: "/mac/repo"}
	remote := store.WorkspaceRef{Machine: "demo-cloud", Key: "name:cloud", Name: "云端项目目录", Path: "/srv/plain"}
	base.groups = []source.WorkspaceGroup{
		{ID: "ws-k8s", Name: origin.Workspace, Members: []store.WorkspaceRef{local}},
		{ID: "cloud", Name: remote.Name, Members: []store.WorkspaceRef{remote}},
	}
	src := &fakeReviewSource{fakeSource: base, actions: make(chan daemonapi.ReviewAction, 8)}
	src.scope = &handoff.ReviewScope{Group: "ws-k8s", Targets: []store.WorkspaceRef{local}}
	app := New(src)
	app.machines = []model.Machine{{Name: "mac", Local: true, Online: true}, {Name: "demo-cloud", Online: true}}
	app.openSession(origin.Key)
	app.openLinkedForm(origin, origin.Engine, "继续原任务", true)
	view := ui.NewTester(app.View, 1280, 900)
	view.Frame()
	if err := view.Click("环境 · mac"); err != nil {
		t.Fatalf("missing handoff environment picker: %v", err)
	}
	view.Frame()
	if !view.HasText("未映射目录") {
		t.Fatalf("missing mapping status: %v", view.Texts())
	}
	if err := view.Click("demo-cloud"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	form := app.reviews.create
	if form.machine != "demo-cloud" || form.draft != "继续原任务" || !view.HasText("配置目录映射") {
		t.Fatalf("target or mapping action missing: %v", view.Texts())
	}
	app.submitLinkedCreate(form)
	view.Frame()
	for len(src.actions) > 0 {
		if action := <-src.actions; action.Action != "scan" {
			t.Fatalf("published to an unmapped environment: %+v", action)
		}
	}
	for _, label := range []string{"配置目录映射", "添加环境目录…", remote.Name, "完成"} {
		if err := view.Click(label); err != nil {
			t.Fatalf("%v; visible: %v", err, view.Texts())
		}
		view.Frame()
	}
	want := store.WorkspaceMapping{Machine: remote.Machine, Key: remote.Key, From: "cloud", To: "ws-k8s"}
	if base.mapping != want {
		t.Fatalf("mapping = %+v, want %+v", base.mapping, want)
	}
	src.scope = &handoff.ReviewScope{Group: "ws-k8s", Targets: []store.WorkspaceRef{local, remote}}
	if err := view.Click("返回应用"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if app.reviews.create != form || form.draft != "继续原任务" || !view.HasText("目标 · demo-cloud · "+remote.Name) {
		t.Fatalf("mapped handoff did not recover the remote target and draft: %v", view.Texts())
	}
	if err := view.Click("创建并发送"); err != nil {
		t.Fatal(err)
	}
	var published bool
	for len(src.actions) > 0 {
		if action := <-src.actions; action.Action == "publish" {
			published = true
			if !action.Request.UseWorkspace || action.Request.Machine != remote.Machine || action.Request.Instruction != form.draft || action.Request.Worktree != "" {
				t.Fatalf("remote publish = %+v", action)
			}
		}
	}
	if !published {
		t.Fatal("the mapped remote environment did not receive the handoff")
	}
}

func TestSidebarNewConversationOpensRemoteWorkspaceDirectly(t *testing.T) {
	app := New(newFakeSource(t))
	app.machines = []model.Machine{{Name: "macbook", Local: true, Online: true}, {Name: "demo-cloud", Online: true}}
	app.setWorkspaceGroups([]source.WorkspaceGroup{{
		ID: "shared", Name: "共享工作区",
		Members: []store.WorkspaceRef{{Machine: "demo-cloud", Key: "name:cloud", Name: "云端仓库", Path: "/srv/cloud", Paths: []string{"/srv/cloud", "/srv/secondary"}}},
	}})
	view := ui.NewTester(app.View, 1040, 800)
	view.Frame()
	if err := view.Click("在远端环境新建对话"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if !view.HasText("demo-cloud") || !view.HasText("云端仓库 · /srv/secondary") {
		t.Fatalf("remote target options: %v", view.Texts())
	}
	if err := view.Click("云端仓库 · /srv/secondary"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if nc := app.newChat; nc == nil || nc.Machine != "demo-cloud" || nc.Dir != "/srv/secondary" {
		t.Fatalf("sidebar destination: %+v", nc)
	}
	if !view.HasText("环境 · demo-cloud") || !view.HasText("demo-cloud · 共享工作区 · /srv/secondary") {
		t.Fatalf("new chat did not show its target: %v", view.Texts())
	}
}

func TestLinkedFormKeepsRemoteDestinationVisibleDuringCreateAndRetry(t *testing.T) {
	app := New(newFakeSource(t))
	origin := app.sessions[0]
	app.openSession(origin.Key)
	origin.Machine, origin.WorkspaceGroup, origin.WorkspaceID = "mac", "共享工作区", "git:example.invalid/local"
	form := &linkedCreateForm{
		source: origin, machine: "cloud", engine: "claude", useWorktree: true, draft: "开始处理",
		scope: &handoff.ReviewScope{Scope: handoff.Scope{SourceRevision: &handoff.Revision{Branch: "work"}},
			Targets: []store.WorkspaceRef{{Machine: "cloud", Key: "name:cloud", Name: "云端目录", Path: "/srv/cloud"}}},
	}
	app.reviews.create = form
	view := ui.NewTester(app.View, 760, 800)
	render := func(status string) {
		t.Helper()
		view.Frame()
		if !view.HasText("目标 · cloud · 共享工作区 · 云端目录") || !view.HasText(status) {
			t.Fatalf("missing destination or %q: %v", status, view.Texts())
		}
	}
	render("创建并发送")
	if form.worktreeAvailable() {
		t.Fatal("an unrelated directory cannot reuse the source task's worktree")
	}
	app.reviews.busy = true
	render("正在创建关联对话…")
	form.launchID = "published"
	render("正在启动目标对话并发送…")
	app.reviews.busy = false
	render("继续启动")
}
