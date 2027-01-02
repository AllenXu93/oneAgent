package view

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func TestSessionSwitchKeyboardPreservesDraftAndOrder(t *testing.T) {
	a := New(newFakeSource(t))
	a.draft = "未发送"
	a.sidebarCollapsed = true
	w := ui.NewTester(a.View, 960, 620)
	w.Frame()
	open := func() {
		w.Key(ui.Cmd, ui.KeyK)
		w.Frame()
		if _, ok := w.AccessByRole(ui.RoleHeading, "搜索"); !ok {
			t.Fatalf("missing switcher: %v", w.Texts())
		}
	}
	open()
	w.Key(0, ui.KeyDown)
	w.Frame()
	rows := slices.Clone(a.sessions)
	rows[2].Updated = time.Now().Add(time.Hour)
	a.setSessions(rows)
	w.Frame()
	w.Key(0, ui.KeyEnter)
	w.Frame()
	w.Frame()
	if a.tabs.right != "c:codex:n1" || a.tabs.preview == nil || a.pickOpen != "" || a.draft != "未发送" || a.selected != "m:a" || !a.sidebarCollapsed {
		t.Fatal("search did not open the frozen selection on the right")
	}
	clickAccess(t, w, "切换到主区")
	if a.selected != "c:codex:n1" || a.draft != "" {
		t.Fatal("failed to promote peer")
	}
	open()
	w.Type("pricing")
	w.Frame()
	w.Key(0, ui.KeyEnter)
	w.Frame()
	w.Frame()
	if a.tabs.right != "m:a" || a.pickOpen != "" {
		t.Fatal("did not reopen right peer")
	}
	clickAccess(t, w, "切换到主区")
	if a.selected != "m:a" || a.draft != "未发送" || a.query != "" {
		t.Fatalf("return to %q draft=%q search=%q", a.selected, a.draft, a.query)
	}
	open()
	w.Key(0, ui.KeyEscape)
	w.Frame()
	if a.pickOpen != "" || a.draft != "未发送" || a.selected != "m:a" {
		t.Fatal("Escape did not dismiss just the switcher")
	}
}

func TestSessionSwitchCompactClickAndClose(t *testing.T) {
	f := newFakeSource(t)
	f.rows[1].Status, f.rows[1].Active = "waiting", false
	s := f.rows[1]
	f.events[s.Key] = []engine.Event{{TurnID: "long", Type: engine.TypeAssistant, Text: strings.Repeat("long text in preview\n\n", 60)}}
	a := New(&messageSearchSource{fakeSource: f})
	a.draft = "keep draft"
	a.sidebarCollapsed = true
	w := ui.NewTester(a.View, 760, 520)
	w.Frame()
	w.Key(ui.Cmd, ui.KeyK)
	w.Frame()
	w.Type("desktop")
	w.Frame()
	status, hasStatus := w.Find("待回答")
	stamp, hasTime := w.Find(clock(s.Updated))
	if !hasStatus || !hasTime || status.X < 380 || status.X+status.W > stamp.X+1 || status.Y > stamp.Y+stamp.H || stamp.Y > status.Y+status.H {
		t.Fatalf("status and timestamp not together on the right: %v %v", status, stamp)
	}
	clickAccess(t, w, s.Title)
	w.Frame()
	if a.tabs.preview == nil || a.tabs.right != s.Key || a.selected != f.rows[0].Key || a.draft != "keep draft" || a.pickQuery != "" || a.pickOpen != "" {
		t.Fatal("click did not open a split and preserve the draft")
	}
	for _, name := range []string{"退出分屏", "切换到主区"} {
		info, ok := w.Access(name)
		b := info.Bounds
		if !ok || b.X < a.tabs.mainWidth || b.X+b.W > 760 || b.Y < 0 || b.Y+b.H > 520 {
			t.Fatalf("split control %s outside right pane: %v", name, b)
		}
	}
	clickAccess(t, w, "退出分屏")
	w.Frame()
	if a.tabs.preview != nil || a.tabs.right != "" || a.draft != "keep draft" {
		t.Fatal("closing peer lost draft or left split active")
	}
}

func TestQuickStatusScopeAndRefresh(t *testing.T) {
	for _, mode := range []int{modeHome, int(tree.ByWorkspace)} {
		a := New(newFakeSource(t))
		a.mode = mode
		a.homeMachine = homeLocal
		a.draft = "keep"
		rows := slices.Clone(a.sessions)
		rows[1].Status, rows[1].IncompleteReason = "incomplete", "input_required"
		rows[2].Status = "error"
		rows[3].Status = "failed" // remote
		rows = append(rows, model.Session{Key: "archived", Archived: true, Status: "failed"})
		a.setSessions(rows)
		w := ui.NewTester(a.View, 1120, 760)
		w.Frame()
		if a.treeCache.counts != (sidebarCounts{1, 1, 1}) {
			t.Fatalf("counts %v", a.treeCache.counts)
		}
		clickAccess(t, w, "筛选待回答 1")
		if !slices.Equal(a.statusChoices, []string{"待回答"}) || len(a.treeCache.visible) != 1 || a.treeCache.visible[0].Key != "c:codex:n1" {
			t.Fatalf("filter=%v visible=%v", a.statusChoices, a.treeCache.visible)
		}
		rows = slices.Clone(a.sessions)
		for i := range rows {
			if rows[i].Key == "c:codex:n1" {
				rows[i].Status = "completed"
			}
		}
		a.setSessions(rows)
		w.Frame()
		clickAccess(t, w, "筛选待回答 0")
		if len(a.statusChoices) != 0 || a.homeMachine != homeLocal || a.draft != "keep" || a.selected != "m:a" {
			t.Fatal("reset changed session, draft or scope")
		}
		a.query = "pagination"
		w.Frame()
		if a.treeCache.counts != (sidebarCounts{0, 0, 1}) {
			t.Fatalf("search counts: %v", a.treeCache.counts)
		}
	}
}

func TestSessionSwitchEscapeKeepsReview(t *testing.T) {
	a := New(&resultTestSource{fakeSource: newFakeSource(t)})
	a.openTurnResult(a.selected, testResultTurn, false)
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	clickAccess(t, w, "app.go")
	p := a.results.panel
	if w.HasText("筛选当前列表") {
		t.Fatal("unexpected second search entry")
	}
	clickAccess(t, w, "搜索")
	if _, ok := w.AccessByRole(ui.RoleHeading, "搜索"); !ok {
		t.Fatal("switcher did not open")
	}
	w.Key(0, ui.KeyEscape)
	w.Frame()
	if a.results.panel != p || a.pickOpen != "" || !w.HasText("app.go") {
		t.Fatal("Escape closed the review behind the switcher")
	}
	w.Key(ui.Cmd, ui.KeyK)
	w.Frame()
	w.Type("desktop")
	w.Frame()
	w.Key(0, ui.KeyEnter)
	w.Frame()
	w.Frame()
	if a.results.panel != nil || a.tabs.preview == nil || a.tabs.right != "c:codex:n1" {
		t.Fatal("review hid the selected side conversation")
	}
}

func TestSessionSwitchScopesAndSearchesBeyondFirstPage(t *testing.T) {
	src := benchSource(t, 70, 0)
	a := New(src)
	rows := slices.Clone(a.sessions)
	rows[51].Title = "target beyond initial page"
	rows[52].Title = "target on other machine"
	rows[52].Remote = true
	rows[52].Machine = "other"
	a.setSessions(rows)
	a.homeMachine = homeLocal
	a.sidebarCollapsed = true
	w := ui.NewTester(a.View, 960, 680)
	w.Frame()
	w.Key(ui.Cmd, ui.KeyK)
	w.Frame()
	w.Type("target")
	w.Frame()
	if !w.HasText("target beyond initial page") || w.HasText("target on other machine") {
		t.Fatal("switcher omitted a scoped match or included another machine")
	}
}

func TestCompactHeaderKeepsControlsAboveMessages(t *testing.T) {
	a := New(newFakeSource(t))
	a.display.Appearance.ToolboxCollapsed = true
	a.detail.Session.Title = "很长的会话标题，用于验证工具栏是否挤占正文"
	a.detail.Session.Workspace = "very-long-workspace-name-that-would-otherwise-squeeze-out-the-title"
	w := ui.NewTester(a.View, 760, 520)
	w.Frame()
	title, ok := w.AccessByRole(ui.RoleHeading, "")
	if !ok || title.Bounds.W < 65 {
		t.Fatalf("title squeezed: %+v", title)
	}
	tool, ok := w.Access("会话工具箱")
	if !ok || tool.Bounds.Y >= title.Bounds.Y+title.Bounds.H || tool.Bounds.X < title.Bounds.X+title.Bounds.W {
		t.Fatalf("toolbox outside title row: %+v title=%+v", tool, title)
	}
	clickAccess(t, w, "工具栏选项")
	if !w.HasText("目录终端") || !w.HasText("会话正在运行，结束后才能接管 CLI") {
		t.Fatalf("missing running terminal state: %v", w.Texts())
	}
	closePicker(t, w)
	a.detail.Session.Remote = true
	a.detail.Session.Status = "completed"
	w.Frame()
	clickAccess(t, w, "工具栏选项")
	if w.HasText("目录终端") || !w.HasText("接管 CLI") {
		t.Fatal("remote compact toolbar exposed shell or hid attach")
	}
}

func TestLargeActivityListBuildsOnlyVisibleRows(t *testing.T) {
	a := New(benchSource(t, 1500, 0))
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	if len(a.treeCache.visible) != 1500 || len(a.homeMenus) > 40 || !w.HasText("the open session") {
		t.Fatalf("initial activity list rows=%d menus=%d", len(a.treeCache.visible), len(a.homeMenus))
	}
	a.homeList.ScrollToEnd()
	w.Frame()
	w.Frame()
	if !w.HasText("session 1499") || len(a.homeMenus) > 90 {
		t.Fatalf("did not reach last row or built offscreen rows: %d", len(a.homeMenus))
	}
	clickAccess(t, w, "筛选运行中 1")
	w.Frame()
	if !w.HasText("the open session") || len(a.treeCache.visible) != 1 {
		t.Fatal("new filter did not restore first row")
	}
}

func TestSidebarSearchDestination(t *testing.T) {
	f := newFakeSource(t)
	peer := f.rows[1]
	f.events[peer.Key] = []engine.Event{{Type: engine.TypeUser, Time: peer.Updated, Text: "完整消息检索", TurnID: "question"}}
	a := New(&messageSearchSource{fakeSource: f})
	a.status = "本机 · macbook · 网关"
	w := ui.NewTester(a.View, 1200, 800)
	w.Frame()
	if w.HasText(a.status) {
		t.Fatal("raw source line should not be visible")
	}
	for _, label := range []string{"打开新标签页", "选择分屏会话"} {
		if _, ok := w.AccessByRole(ui.RoleButton, label); ok {
			t.Fatal("redundant title action", label)
		}
	}
	clickAccess(t, w, "搜索")
	w.Frame()
	w.Type("pagination")
	w.Frame()
	if !w.HasText("右侧分屏") || !w.HasText("新标签页") {
		t.Fatal(w.Texts())
	}
	if err := w.Click("新标签页"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if !a.tabs.searchInTab || a.pickQuery != "pagination" {
		t.Fatalf("tab %v query %q", a.tabs.searchInTab, a.pickQuery)
	}
	w.Key(0, ui.KeyEnter)
	w.Frame()
	w.Frame()
	if a.selected != "c:codex:n2" || a.tabs.right != "" || len(a.tabs.keys) != 2 {
		t.Fatalf("selection %s tabs %v right %s", a.selected, a.tabs.keys, a.tabs.right)
	}
	w.Key(ui.Cmd|ui.Shift, ui.KeyF)
	w.Frame()
	if a.tabs.searchInTab {
		t.Fatal("a new search should default to the right pane")
	}
	w.Type("完整消息")
	w.Frame()
	if err := w.Click("新标签页"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	w.Key(0, ui.KeyEnter)
	w.Frame()
	w.Frame()
	if a.selected != peer.Key || a.tabs.right != "" || !a.completions.searchQuestion {
		t.Fatalf("message match lost: selection %s, right %s, question %v", a.selected, a.tabs.right, a.completions.searchQuestion)
	}
	a.status = "本机 · macbook · 网关读取失败"
	w.Frame()
	if !w.HasText("远程会话同步失败") {
		t.Fatal("gateway failure hidden")
	}
}

func TestSidebarSource(t *testing.T) {
	for _, tc := range []struct{ status, notice string }{
		{"本机 · macbook", ""},
		{"本机 · macbook · 网关", ""},
		{"本机 · macbook · 网关同步中", "正在同步远程会话…"},
		{"本机 · macbook · 网关读取失败", "远程会话同步失败"},
		{"本机 · macbook · 未连接网关", "未连接网关，仅显示本机会话"},
	} {
		tip, notice := sidebarSource(tc.status)
		if !strings.Contains(tip, "macbook") || notice != tc.notice {
			t.Fatal(tc.status, tip, notice)
		}
	}
}
