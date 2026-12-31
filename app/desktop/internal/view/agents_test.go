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
	app := &App{sessions: sidebarAgentRows()}
	for _, scenario := range []struct {
		name   string
		mode   tree.Mode
		status string
		query  string
		window string
	}{
		{name: "recent", mode: tree.ByActivity, window: "1 天"},
		{name: "active", mode: tree.ByLocal, status: "运行中"},
		{name: "agent path search", mode: tree.ByLocal, query: "controller_impl"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			app.mode, app.query, app.windowChoice = int(scenario.mode), scenario.query, scenario.window
			app.statusChoices = nil
			if scenario.status != "" {
				app.statusChoices = []string{scenario.status}
			}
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
	sidebar := ui.NewTester(func(c *ui.Context) { app.treeView(c, roots) }, 400, 500)
	sidebar.Frame()
	childLabel := tree.AgentLabel(*parent.Children[0].Session)
	if !sidebar.HasText("original main conversation") || sidebar.HasText(childLabel) {
		t.Fatal("folders must initially open and agent children must initially fold")
	}
	// Opening the disclosure keeps the parent selectable and reveals the child.
	app.expanded[parent.Key] = true
	sidebar.Frame()
	if !app.expanded[parent.Key] || !sidebar.HasText(childLabel) {
		t.Fatal("parent expansion did not persist and reveal its child")
	}
}

func TestAgentFamilyUsesExplicitSameMachineAncestry(t *testing.T) {
	rows := sidebarAgentRows()
	rows = append(rows,
		model.Session{Key: "nested", NativeID: "nested", ParentThreadID: "child", Engine: "codex", Machine: "mac"},
		model.Session{Key: "other", NativeID: "other", ParentThreadID: "parent", Engine: "codex", Machine: "other"},
	)
	main, children := familyLinks(rows[2], rows)
	if main.Key != rows[0].Key || len(children) != 0 {
		t.Fatalf("nested links = %v %v", main.Key, children)
	}
	main, children = familyLinks(rows[0], rows)
	if main.Key != "" || len(children) != 1 || children[0].Key != rows[1].Key {
		t.Fatalf("main links = %v %v", main.Key, children)
	}
}

func TestHideSubagentsBeforeSidebarFiltering(t *testing.T) {
	rows := append(sidebarAgentRows(),
		model.Session{Key: "nested", ParentThreadID: "child", Engine: "codex", Machine: "mac", Followed: true},
		model.Session{Key: "orphan", ParentThreadID: "missing", Engine: "claude", Remote: true},
		model.Session{Key: "archived", ParentThreadID: "parent", Archived: true},
		model.Session{Key: "btw", ParentThreadID: "parent", BTW: true, Engine: "codex", Machine: "mac"},
	)
	a := &App{sessions: rows}
	a.display.Workspace.HideSubagents = true
	if total, archived := a.sidebarTotals(); total != 2 || archived != 0 {
		t.Fatalf("sidebar counts = %d, archived = %d", total, archived)
	}
	for _, mode := range []int{modeHome, int(tree.ByWorkspace)} {
		a.mode = mode
		visible, roots := a.sidebarTree()
		if len(visible) != 2 || a.treeCache.counts != (sidebarCounts{}) {
			t.Fatalf("mode %d: rows = %d, counts = %v", mode, len(visible), a.treeCache.counts)
		}
		for _, s := range visible {
			if s.Key != "codex:parent" && s.Key != "btw" {
				t.Fatalf("unexpected session %s", s.Key)
			}
		}
		if mode != modeHome && treeSessionPath(roots, "codex:child") != nil {
			t.Fatal("workspace tree restored hidden child")
		}
	}
	a.query = "controller_impl"
	if visible := a.filteredSessions(); len(visible) != 0 {
		t.Fatal("matching hidden child brought back its ancestors")
	}
	a.query = ""
	a.statusChoices = []string{sidebarArchived}
	if visible := a.filteredSessions(); len(visible) != 0 {
		t.Fatal("hidden child visible in archive")
	}
}
