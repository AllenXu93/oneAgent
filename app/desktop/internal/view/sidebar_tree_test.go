package view

import (
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
)

// The sidebar reuses its tree between frames, so the cache must follow every
// input a frame can change.
func TestSidebarTreeFollowsItsInputs(t *testing.T) {
	now := time.Now()
	a := model.Session{Key: "m:a", Engine: "claude", Title: "alpha", CWD: "/repo/app", Updated: now}
	b := model.Session{Key: "m:b", Engine: "codex", Title: "beta", CWD: "/repo/app", Updated: now.Add(-time.Minute)}
	app := New(newFakeSource(t))
	app.mode = int(tree.ByWorkspace)
	app.setSessions([]model.Session{a, b})

	visible, roots := app.sidebarTree()
	if len(visible) != 2 || len(roots) == 0 {
		t.Fatalf("rows = %d, roots = %d", len(visible), len(roots))
	}
	if again, _ := app.sidebarTree(); len(again) == 0 || &again[0] != &visible[0] {
		t.Fatal("the tree was rebuilt without a change")
	}

	app.query = "alpha"
	if visible, _ = app.sidebarTree(); len(visible) != 1 || visible[0].Key != a.Key {
		t.Fatalf("query did not filter: %+v", visible)
	}
	app.query = ""

	app.setSessions([]model.Session{a})
	if visible, _ = app.sidebarTree(); len(visible) != 1 {
		t.Fatalf("a new list did not rebuild: %+v", visible)
	}

	app.mode = int(tree.ByLocal)
	if _, roots = app.sidebarTree(); len(roots) == 0 {
		t.Fatal("a mode change did not rebuild")
	}
}

// Exercise the current mode without the sidebar cache.
func (a *App) filteredSessions() []model.Session {
	rows, _ := a.filterSidebar(a.mode != modeHome)
	return rows
}
