package view

import (
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

func TestFollowedActivitySection(t *testing.T) {
	f := newFakeSource(t)
	old := time.Now().AddDate(0, -2, 0)
	f.rows[1].Followed, f.rows[1].Updated, f.rows[1].Pinned = true, old, true
	f.rows[2].Followed = true
	f.rows[3].Followed = true
	f.rows[4].Updated = old
	a := New(f)
	a.draft = "keep"
	a.homeMachine = homeLocal
	a.windowChoice = "1 天"
	w := ui.NewTester(a.View, 1120, 800)
	w.Frame()
	inList := func(title string) bool { _, ok := w.AccessByRole(ui.RoleListItem, title); return ok }
	rows := a.treeCache.timeline.rows
	if len(rows) != 5 || rows[0].header != "已关注" || rows[1].session.Key != f.rows[2].Key || rows[2].session.Key != f.rows[1].Key || !rows[2].session.Pinned || rows[4].session.Key != f.rows[0].Key {
		t.Fatalf("followed order or scope: %+v", rows)
	}
	clickAccess(t, w, "已关注 2")
	w.Frame()
	if inList(f.rows[1].Title) || !inList(f.rows[0].Title) || a.draft != "keep" {
		t.Fatal("fold should only hide the followed rows")
	}
	clickAccess(t, w, "已关注 2")
	w.Frame()
	if !inList(f.rows[1].Title) {
		t.Fatal("missing followed row")
	}
	a.mode = int(tree.ByWorkspace)
	if slices.ContainsFunc(a.homeSessions(), func(s model.Session) bool { return s.Key == f.rows[1].Key }) {
		t.Fatal("activity exception leaked to workspace")
	}
	a.mode = modeHome
	now := time.Now()
	board, _ := a.filterSessionRows(sessionRowFilter{cutoff: windowCutoff("1 天", now)})
	if slices.ContainsFunc(board, func(s model.Session) bool { return s.Key == f.rows[1].Key }) {
		t.Fatal("board ignored its date filter")
	}
	a.query = "pagination"
	w.Frame()
	if a.treeCache.timeline.followed != 1 || inList(f.rows[1].Title) {
		t.Fatal("followed rows bypassed search")
	}
	a.query = ""
	updated := slices.Clone(f.rows)
	updated[1].Followed = false
	updated[2].Archived = true
	a.setSessions(updated)
	w.Frame()
	if a.treeCache.timeline.followed != 0 || w.HasText("已关注") || inList(f.rows[1].Title) {
		t.Fatal("empty header or stale follow")
	}
}

func TestFollowedBranchDoesNotHideBehindParent(t *testing.T) {
	a := New(newFakeSource(t))
	rows := sidebarAgentRows()
	rows[1].BTW, rows[1].Followed = true, true
	rows[1].Updated = time.Now().AddDate(-1, 0, 0)
	a.setSessions(slices.Clone(rows))
	a.sidebarTree()
	list := a.treeCache.timeline
	if list.followed != 1 || list.rows[1].session.Key != rows[1].Key || list.branches[rows[0].Key] != nil || list.older != 0 {
		t.Fatal("followed branch hidden or duplicated")
	}
	rows[1].Followed = false
	a.setSessions(slices.Clone(rows))
	a.sidebarTree()
	if a.treeCache.timeline.branches[rows[0].Key] == nil || len(a.treeCache.timeline.branches[rows[0].Key].children) != 1 {
		t.Fatal("unfollow did not restore nesting")
	}
}
