package view

import (
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

func sidebarAgentRows() []model.Session {
	return []model.Session{
		{Key: "codex:parent", NativeID: "parent", Engine: "codex", Machine: "mac",
			Title: "original main conversation", CWD: "/ChatGPT/agent", Updated: time.Now().Add(-48 * time.Hour)},
		{Key: "codex:child", NativeID: "child", ParentThreadID: "parent", AgentPath: "ChatGPT/agent/controller_impl",
			Engine: "codex", Machine: "mac", Title: "inherited prompt", CWD: "/pilot", Updated: time.Now(), Active: true},
	}
}

func TestAgentSidebarKeepsAncestorContextForRecentActiveAndSearchFilters(t *testing.T) {
	app := &App{sessions: sidebarAgentRows(), windowChoice: "1 天", engineChoice: "全部引擎"}
	for _, scenario := range []struct {
		name   string
		mode   tree.Mode
		active bool
		query  string
	}{
		{name: "recent", mode: tree.ByActivity},
		{name: "active", mode: tree.ByLocal, active: true},
		{name: "agent path search", mode: tree.ByLocal, query: "controller_impl"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			app.mode, app.activeOnly, app.query = int(scenario.mode), scenario.active, scenario.query
			visible := app.filteredSessions()
			if len(visible) != 2 {
				t.Fatalf("filtered child lost ancestor context: %+v", visible)
			}
			roots := tree.Build(visible, scenario.mode)
			if len(roots) != 1 || roots[0].Count != 2 || len(roots[0].Children) != 1 || roots[0].Children[0].Session.Key != "codex:parent" {
				t.Fatalf("child did not stay under the main conversation's directory: %+v", roots)
			}
		})
	}
	app.sessions[0].Archived = true
	if visible := app.filteredSessions(); len(visible) != 1 || visible[0].Key != "codex:child" {
		t.Fatalf("hidden archived ancestor should leave child visible as orphan: %+v", visible)
	}
}

func TestAgentSidebarFoldStateAndDirectoryArchiveIncludesChildren(t *testing.T) {
	app := &App{sessions: sidebarAgentRows(), expanded: map[string]bool{}}
	roots := tree.Build(app.sessions, tree.ByDirectory)
	parent := roots[0].Children[0]
	if got := archivableKeys(roots[0]); len(got) != 2 {
		t.Fatalf("directory archive omitted child agents: %v", got)
	}
	render := func() {
		t.Helper()
		if ui.Render(func(c *ui.Context) { app.treeView(c, roots) }, 400, 500, 1) == nil {
			t.Fatal("sidebar render failed")
		}
	}
	render()
	if !app.expanded[roots[0].Key] || app.expanded[parent.Key] {
		t.Fatal("folders must initially open and agent children must initially fold")
	}
	// Opening the disclosure keeps the parent selectable and reveals the child
	// row; a redraw must retain the user's expansion choice.
	app.expanded[parent.Key] = true
	render()
	if !app.expanded[parent.Key] {
		t.Fatal("parent expansion was lost after redraw")
	}
	if _, drawn := app.expanded[parent.Children[0].Key]; !drawn {
		t.Fatal("expanding the parent did not render its child row")
	}
}
