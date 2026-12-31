package view

import (
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
)

func nativeProjectRow() model.Session {
	return model.Session{
		Key: "codex:thread", NativeID: "thread", Engine: "codex", Machine: "mac",
		Title: "worktree task", CWD: "/worktrees/task", Updated: time.Now(),
		ProjectID: "native-project-1", ProjectName: "Native project", ProjectPath: "/repo/main",
	}
}

func nativeProjectGroup(nodes []*tree.Node) *tree.Node {
	for _, n := range nodes {
		if n.Project {
			return n
		}
		if found := nativeProjectGroup(n.Children); found != nil {
			return found
		}
	}
	return nil
}

func TestNativeProjectSearchAndWorkspaceAliasRemainSeparate(t *testing.T) {
	s := nativeProjectRow()
	app := &App{
		sessions: []model.Session{s}, mode: int(tree.ByLocal),
		workspaces: []source.Workspace{{Name: "Wrong alias", Path: "/repo/main"}},
	}
	for _, query := range []string{"native-project-1", "native project", "/repo/main"} {
		app.query = query
		if len(app.filteredSessions()) != 1 {
			t.Fatalf("project field query %q did not match its session", query)
		}
	}
	group := nativeProjectGroup(tree.Build(app.sessions, tree.ByLocal))
	if group == nil {
		t.Fatal("native project missing from directory hierarchy")
	}
	if label, workspace := app.groupLabel(group); label != "Native project" || workspace != "" {
		t.Fatalf("native project inherited workspace registry alias: %q/%q", label, workspace)
	}
	if options := app.directoryOptions(); !slices.Contains(options, s.CWD) {
		t.Fatalf("execution CWD disappeared from directory choices: %v", options)
	}
}

func TestNativeProjectNewChatUsesProjectDirectoryWhileForkKeepsWorktree(t *testing.T) {
	s := nativeProjectRow()
	app := &App{
		sessions: []model.Session{s}, enginesLoaded: true,
		workspaces: []source.Workspace{{Name: "oneAgent alias", Path: "/repo/main"}},
	}
	group := nativeProjectGroup(tree.Build(app.sessions, tree.ByLocal))
	if group == nil {
		t.Fatal("native project missing from directory hierarchy")
	}
	app.openGroupChat(group)
	if app.newChat == nil || app.newChat.Dir != "/repo/main" || app.newChat.Workspace != noWorkspace {
		t.Fatalf("new project chat should prepare explicit project directory, not an unrelated workspace: %+v", app.newChat)
	}
	app.selected, app.detail = s.Key, &model.Detail{Session: s}
	app.openForkChat(app.detail.Session, turnview.ForkAction{Target: engine.ForkTarget{Kind: engine.ForkNative, ID: "message-id"}}, "try another design")
	if app.newChat == nil || app.newChat.Dir != "/worktrees/task" || app.newChat.forkKey != s.Key {
		t.Fatalf("fork inherited project directory instead of source execution CWD: %+v", app.newChat)
	}
	if app.sessions[0].CWD != s.CWD {
		t.Fatal("opening new/fork forms changed existing session CWD")
	}
}
