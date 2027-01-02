package view

import (
	"image/color"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

// Large selectors include the action in their accessible name. The
// visible label remains the text to measure for clipping.
func toolbarControl(view *ui.Tester, label string) (ui.AccessInfo, bool) {
	for _, item := range view.AccessAll() {
		if item.Role == ui.RoleButton && strings.HasSuffix(item.Name, " · "+label) {
			return item, true
		}
	}
	return view.Access(label)
}

// newChatHitBox returns the outer clickable box of a new-chat toolbar
// control: the 30×30 button bounds for role=button, or the bordered chip
// box (30pt interior + 2pt border for 13pt selectors, ~20pt for compact
// destination/worktree chips) for text-labelled triggers.
func newChatHitBox(view *ui.Tester, label string) (ui.Rect, bool) {
	item, ok := toolbarControl(view, label)
	if !ok || item.Bounds.W <= 0 || item.Bounds.H <= 0 {
		return ui.Rect{}, false
	}
	if item.Role == ui.RoleButton || item.Bounds.H >= 24 {
		// Primary buttons already report their outer 30×30 hit bounds.
		return item.Bounds, true
	}
	r := item.Bounds
	img := view.Image()
	b := img.Bounds()
	clamp := func(v, lo, hi int) int { return min(max(v, lo), hi) }
	dist := func(a, c color.RGBA) int {
		d := func(x, y uint8) int { return int(math.Abs(float64(x) - float64(y))) }
		return max(d(a.R, c.R), d(a.G, c.G), d(a.B, c.B))
	}
	x := clamp(int(r.X)+1, 0, b.Dx()-1)
	yAbove := clamp(int(r.Y)-1, 0, b.Dy()-1)
	yBelow := clamp(int(r.Y+r.H)+1, 0, b.Dy()-1)
	bgA, bgB := img.RGBAAt(x, yAbove), img.RGBAAt(x, yBelow)
	top, bot := yAbove, yBelow
	for top > 0 && dist(img.RGBAAt(x, top-1), bgA) < 18 {
		top--
	}
	for bot < b.Dy()-1 && dist(img.RGBAAt(x, bot+1), bgB) < 18 {
		bot++
	}
	midY := clamp(int(r.Y+r.H/2), 0, b.Dy()-1)
	bgL := img.RGBAAt(clamp(int(r.X)-1, 0, b.Dx()-1), midY)
	bgR := img.RGBAAt(clamp(int(r.X+r.W)+1, 0, b.Dx()-1), midY)
	left, right := clamp(int(r.X)-1, 0, b.Dx()-1), clamp(int(r.X+r.W)+1, 0, b.Dx()-1)
	for left > 0 && dist(img.RGBAAt(left-1, midY), bgL) < 18 {
		left--
	}
	for right < b.Dx()-1 && dist(img.RGBAAt(right+1, midY), bgR) < 18 {
		right++
	}
	return ui.Rect{X: float32(left), Y: float32(top - 1), W: float32(right - left + 1), H: float32(bot - top + 3)}, true
}

// assertNewChatToolbarLayout checks that every toolbar control stays inside
// the window with non-overlapping outer hit boxes, that the 13pt Agent and
// Model names remain legible, and that the Agent menu opens on click. At
// The shared send controls occupy one row on wide windows. The destination
// stays below the card at every width.
func assertNewChatToolbarLayout(t *testing.T, view *ui.Tester, width int, singleLine bool, agent, model string, rest ...string) {
	t.Helper()
	view.Frame()
	labels := append([]string{agent, model, "创建并发送"}, rest...)
	hits := make(map[string]ui.Rect, len(labels))
	ink := make(map[string]ui.Rect, len(labels))
	centers := make(map[string]float32, len(labels))
	for _, label := range labels {
		item, ok := toolbarControl(view, label)
		if !ok {
			t.Fatalf("%d: toolbar control %q missing", width, label)
		}
		box, _ := newChatHitBox(view, label)
		if box.X < 0 || box.Y < 0 || box.X+box.W > float32(width) || box.Y+box.H > 800 {
			t.Fatalf("%d: toolbar control %q hit box outside window: %+v", width, label, box)
		}
		hits[label], ink[label] = box, item.Bounds
		if label == agent || label == model {
			text, visible := view.Find(label)
			if !visible || text.X < box.X || text.X+text.W > box.X+box.W+1 {
				t.Fatalf("label %q outside trigger: %+v %+v", label, text, box)
			}
			ink[label] = text
		}
		centers[label] = box.Y + box.H/2
	}
	for _, label := range []string{agent, model} {
		minWidth := float32(60)
		if label == "CLI · Antigravity" {
			minWidth = 55 // Full short name is just over 56pt at 13pt.
		}
		if r := ink[label]; r.W < minWidth || r.H < 14.2 {
			t.Fatalf("%d: selector %q clipped or too small to read: %+v", width, label, r)
		}
	}
	for i, a := range labels {
		for _, b := range labels[i+1:] {
			ra, rb := hits[a], hits[b]
			if ra.X < rb.X+rb.W-1 && rb.X < ra.X+ra.W-1 && ra.Y < rb.Y+rb.H-1 && rb.Y < ra.Y+ra.H-1 {
				t.Fatalf("%d: toolbar hit boxes %q and %q overlap: %+v vs %+v", width, a, b, ra, rb)
			}
		}
	}
	for _, label := range []string{model, "推理 · 默认", "创建并发送"} {
		if singleLine && math.Abs(float64(centers[label]-centers[agent])) > 0.5 {
			t.Fatalf("%d: %s is not aligned with the CLI picker", width, label)
		}
	}
	for _, label := range rest {
		if label != "推理 · 默认" && centers[label] <= centers["创建并发送"] {
			t.Fatalf("%d: destination %q should follow the composer", width, label)
		}
	}
	if err := view.Click(agent); err != nil {
		t.Fatalf("%d: agent selector %q not clickable: %v", width, agent, err)
	}
	view.Frame()
	view.Key(0, ui.KeyEscape)
	view.Frame()
}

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
	app.setWorkspaces([]source.Workspace{{Name: "demo-server", Path: worktree}})
	app.openNewChat(worktree)
	app.newChat.Model = "gemini-4-neon-medium"

	for _, width := range []int{1512, 1180, 1040, 760} {
		view := ui.NewTester(app.View, width, 800)
		assertNewChatToolbarLayout(t, view, width, width == 1512,
			"CLI · Antigravity", "gemini-4-neon-medium",
			"环境 · 本机", "demo-server", "推理 · 默认", "共用目录")
	}
}

func TestGlobalNewChatSelectsRemoteWorkspaceAndRetainsDraftOffline(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.machines = []model.Machine{{Name: "macbook", Local: true, Online: true}, {Name: "demo-cloud", Online: true}}
	app.setWorkspaceGroups([]source.WorkspaceGroup{{
		ID: "cloud", Name: "演示工作区",
		Members: []store.WorkspaceRef{{Machine: "demo-cloud", Key: "remote-ws", Name: "演示工作区", Path: "/srv/workspace"}},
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
	for _, label := range []string{"选择工作区", "演示工作区"} {
		if err := view.Click(label); err != nil {
			t.Fatal(err)
		}
		view.Frame()
	}
	if nc.Dir != "/srv/workspace" {
		t.Fatalf("selected directory = %q", nc.Dir)
	}
	for _, width := range []int{1512, 1040, 760} {
		tester := ui.NewTester(app.View, width, 800)
		model := "默认（claude-opus-5.5）"
		if width == 760 {
			model = "模型 · 默认"
		}
		assertNewChatToolbarLayout(t, tester, width, width == 1512,
			"CLI · Claude", model,
			"环境 · demo-cloud", "演示工作区", "推理 · 默认")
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
	if view.HasText("交接任务") || !view.HasText("交接") {
		t.Fatal("conversation actions should be inside the composer menu")
	}
	if view.HasText("＋ 新建关联对话") || view.HasText("新建关联对话") {
		t.Fatal("linked creation should only appear inside the handoff menu")
	}
	if err := view.Click("交接"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if err := view.Click("新建关联对话"); err != nil {
		t.Fatal(err)
	}
	if form := app.reviews.create; form == nil || form.handoff || form.recipient != "" || form.draft != "" {
		t.Fatalf("create form = %+v", form)
	}
	app.reviews.create = nil
	app.reviews.tasks = []handoff.Task{{
		Record: handoff.Record{Source: reviewRef(origin, origin.NativeID),
			Request: handoff.Request{Machine: "mac", Engine: recipient.Engine}},
		Child: &handoff.Child{NativeID: recipient.NativeID},
	}}
	view.Frame()
	if err := view.Click("交接"); err != nil {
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
	if err := view.Click("交接"); err != nil {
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
