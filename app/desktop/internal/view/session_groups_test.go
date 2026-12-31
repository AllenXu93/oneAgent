package view

import (
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui"
)

func groupedFixture(t *testing.T) *App {
	t.Helper()
	f := newFakeSource(t)
	rows := sidebarAgentRows()
	rows[0].Status = "completed"
	rows[0].Updated = time.Now().AddDate(-1, 0, 0)
	rows[1].Status = "working"
	rows[1].Updated = time.Now().Add(-time.Hour)
	now := time.Now()
	f.rows = append(rows,
		model.Session{Key: "peer", Engine: "codex", Machine: "mac", NativeID: "peer", Status: "completed", Updated: now.Add(-time.Minute), Title: "peer chat"},
		model.Session{Key: "review", Engine: "codex", Machine: "mac", NativeID: "review", ParentThreadID: "child", AgentPath: "worker/reviewer", Status: "incomplete", IncompleteReason: "input_required", Updated: now, Title: "review task", Unread: true},
	)
	a := New(f)
	a.openSession("peer")
	a.draft = "unsent"
	return a
}

func TestSessionGroupsHomeWaitingAndRecent(t *testing.T) {
	a := groupedFixture(t)
	w := ui.NewTester(a.View, 1230, 800)
	w.Frame()
	if w.HasText("全部标为已读") {
		t.Fatal("a waiting child alone should not create an unread panel")
	}
	tl := a.treeCache.timeline
	g := tl.branches["codex:parent"]
	if tl.older != 0 || len(tl.rows) != 3 || tl.rows[1].session.Key != "codex:parent" || g == nil || g.waiting != 1 || g.firstWaiting.Key != "review" {
		t.Fatalf("group activity/order: %+v", tl.rows)
	}
	if _, ok := w.AccessByRole(ui.RoleListItem, "Agent · controller_impl"); ok {
		t.Fatal("child visible while folded")
	}
	checkHeight := func() {
		t.Helper()
		parent, ok := w.AccessByRole(ui.RoleListItem, "original main conversation")
		peer, found := w.AccessByRole(ui.RoleListItem, "peer chat")
		fold, hasFold := w.Access("展开或收起子会话 · session:codex:parent")
		answer, hasAnswer := w.Access("待回答子会话 · session:codex:parent")
		if !ok || !found || !hasFold || !hasAnswer || parent.Bounds.H != peer.Bounds.H || parent.Bounds.H > 49 || fold.Bounds.X+fold.Bounds.W > answer.Bounds.X || answer.Bounds.X+answer.Bounds.W > parent.Bounds.X+parent.Bounds.W {
			t.Fatalf("parent %+v peer %+v fold %+v waiting %+v", parent.Bounds, peer.Bounds, fold.Bounds, answer.Bounds)
		}
	}
	checkHeight()
	saveRenderIfRequested(t, w, "family-collapsed.png")
	clickAccess(t, w, "展开或收起子会话 · session:codex:parent")
	w.Frame()
	checkHeight()
	saveRenderIfRequested(t, w, "family-expanded.png")
	parent, ok := w.AccessByRole(ui.RoleListItem, "original main conversation")
	child, visible := w.AccessByRole(ui.RoleListItem, "Agent · controller_impl")
	if !ok || !visible || child.Bounds.Y <= parent.Bounds.Y || a.selected != "peer" || a.draft != "unsent" {
		t.Fatal("fold opened parent or hid child")
	}
	clickAccess(t, w, "展开或收起子会话 · session:codex:parent")
	clickAccess(t, w, "待回答子会话 · session:codex:parent")
	w.Frame()
	if a.selected != "review" {
		t.Fatalf("question routed to %s", a.selected)
	}
	if _, ok := w.AccessByRole(ui.RoleListItem, "Agent · reviewer"); !ok {
		t.Fatal("waiting grandchild still hidden after navigation")
	}
	a.openSession("peer")
	if a.draft != "unsent" {
		t.Fatal("lost main draft")
	}
}

func TestSessionGroupsBoardPreviewAndLiveColumn(t *testing.T) {
	a := groupedFixture(t)
	w := ui.NewTester(a.View, 1440, 850)
	w.Frame()
	a.showAgentBoard()
	w.Frame()
	b := a.board
	if len(b.rows[boardAttention]) != 1 || b.rows[boardAttention][0].Key != "codex:parent" || len(b.rows[boardRunning]) != 0 || len(b.rows[boardDone]) != 1 || b.matches != 4 {
		t.Fatal("incorrect family columns")
	}
	clickAccess(t, w, "待回答子会话 · board:codex:parent")
	w.Frame()
	if b.preview == nil || b.preview.session.Key != "review" || a.selected != "peer" || a.draft != "unsent" {
		t.Fatal("waiting badge did not preview grandchild")
	}
	w.Key(0, ui.KeyEscape)
	w.Frame()
	clickAccess(t, w, "预览首条")
	if b.preview == nil || b.preview.session.Key != "review" {
		t.Fatal("first preview picked a completed parent")
	}
	w.Key(0, ui.KeyEscape)
	w.Frame()
	clickAccess(t, w, "展开或收起子会话 · board:codex:parent")
	w.Frame()
	if b.preview != nil {
		t.Fatal("fold click opened parent")
	}
	clickAccess(t, w, "预览会话 · Agent · controller_impl")
	if b.preview == nil || b.preview.session.Key != "codex:child" {
		t.Fatal("child preview missing")
	}
	w.Key(0, ui.KeyEscape)
	w.Frame()
	rows := slices.Clone(a.sessions)
	for i := range rows {
		if rows[i].Key == "review" {
			rows[i].Status = "completed"
			rows[i].IncompleteReason = ""
			rows[i].Unread = true
		}
	}
	a.setSessions(rows)
	w.Frame()
	if len(b.rows[boardAttention]) != 0 || len(b.rows[boardRunning]) != 1 || b.rows[boardRunning][0].Key != "codex:parent" || b.branches["codex:parent"].waiting != 0 {
		t.Fatal("stale waiting state after completion")
	}
	b.query = "reviewer"
	w.Frame()
	if w.HasText("未读") {
		t.Fatal("filtered child should not display an unread badge")
	}
	if b.singleMatch() != "review" {
		t.Fatal("filtered child no longer independently reachable")
	}
}

func TestSessionGroupsNoCrossMachineOrEngine(t *testing.T) {
	rows := sidebarAgentRows()
	for _, change := range []func(*model.Session){func(s *model.Session) { s.Machine = "other" }, func(s *model.Session) { s.Engine = "other" }} {
		a := New(newFakeSource(t))
		data := slices.Clone(rows)
		change(&data[1])
		a.setSessions(data)
		a.sidebarTree()
		if len(a.treeCache.timeline.branches) != 0 {
			t.Fatal("joined unrelated sessions")
		}
	}
}
