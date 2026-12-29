package view

import (
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

type presetSource struct {
	*fakeSource
	presets map[string]source.WorkspaceDefaults
}

func (s *presetSource) WorkspaceDefaults(key string) source.WorkspaceDefaults { return s.presets[key] }
func (s *presetSource) SetWorkspaceDefaults(key string, p source.WorkspaceDefaults) error {
	s.presets[key] = p
	return nil
}

func newPresetSource(t *testing.T) *presetSource {
	f := newFakeSource(t)
	f.workspaces = []source.Workspace{{ID: "local-1", GroupID: "team", Name: "oneAgent", Path: "/repo/oneAgent"}, {ID: "other", Name: "other", Path: "/repo/other"}}
	f.engineCatalog = []source.EngineInfo{
		{ID: "claude", Name: "Claude Code", Installed: true, Models: []string{"claude-opus-5.5"}, Efforts: []string{"high", "max"}},
		{ID: "codex", Name: "Codex", Installed: true, Models: []string{"gpt-5.4", "gpt-5.5"}, Efforts: []string{"low", "medium", "high", "xhigh"}},
	}
	return &presetSource{fakeSource: f, presets: map[string]source.WorkspaceDefaults{"local-1": {Engine: "codex", Model: "gpt-5.5", Effort: "high"}}}
}

func TestWorkspaceOverviewScopeAndStart(t *testing.T) {
	src := newPresetSource(t)
	src.rows[0].WorkspaceGroupID = "team"
	src.rows[1].WorkspaceGroupID = "team"
	src.rows[1].Unread = true
	src.rows[2].WorkspaceGroupID = "other-team"
	src.rows[2].Workspace = "oneAgent"
	a := New(src)
	a.switchSidebarMode(int(tree.ByWorkspace))
	w := ui.NewTester(a.View, 1240, 820)
	w.Frame()
	// TreeBase exposes the entire row as one accessibility item. The
	// board button precedes the overflow menu and new-chat button.
	if w.HasText("会话总览") {
		t.Fatal("workspace action should only show its icon")
	}
	item, ok := w.Access("oneAgent 2 工作空间看板 · oneAgent")
	if !ok {
		t.Fatal("workspace row not found")
	}
	w.ClickAt(item.Bounds.X+item.Bounds.W-73, item.Bounds.Y+item.Bounds.H/2)
	w.Frame()
	w.Frame()
	if a.board == nil || len(a.board.sessions) != 2 || a.board.byKey[src.rows[2].Key] != nil || !a.board.byKey[src.rows[1].Key].Unread {
		t.Fatal("workspace scope or unread mismatch")
	}
	if err := w.Click("对话偏好"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if a.settings == nil || a.settings.preset == nil {
		t.Fatal("missing editor")
	}
	if err := w.Click("保存偏好"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if a.settings != nil || a.board == nil || a.board.workspaceKey != "ws:team" {
		t.Fatal("did not return to board")
	}
	clickAccess(t, w, "在工作空间新建对话")
	w.Frame()
	nc := a.newChat
	if a.board != nil || nc == nil || nc.Engine != "codex" || nc.Model != "gpt-5.5" || nc.Effort != "high" || nc.Workspace != "oneAgent" || nc.Machine != "" {
		t.Fatalf("incorrect workspace launch: %+v", nc)
	}
	nc.Draft = "project specific"
	if !a.createSession() {
		t.Fatal(nc.Err)
	}
	a.watching.Wait()
	src.mu.Lock()
	defer src.mu.Unlock()
	if len(src.newReqs) != 1 {
		t.Fatal("missing request")
	}
	req := src.newReqs[0]
	if req.Engine != "codex" || req.Model != "gpt-5.5" || req.Effort != "high" || req.Workspace != "oneAgent" || req.Machine != "" {
		t.Fatalf("wrong target %+v", req)
	}
}

func TestWorkspacePresetTransitions(t *testing.T) {
	src := newPresetSource(t)
	a := New(src)
	a.openNewChat("")
	nc := a.newChat
	nc.Model = "claude-opus-5.5"
	nc.Draft = "keep me"
	nc.Workspace = "oneAgent"
	a.syncNewChat(nc)
	if nc.Engine != "codex" || nc.Model != "gpt-5.5" {
		t.Fatal("workspace defaults missing")
	}
	nc.Effort = "medium"
	a.syncNewChat(nc)
	if nc.Effort != "medium" {
		t.Fatal("manual effort overridden")
	}
	nc.Workspace, nc.workspacePath = "other", ""
	a.syncNewChat(nc)
	if nc.Engine != "claude" || nc.Model != "claude-opus-5.5" || nc.Draft != "keep me" || nc.Effort != "" {
		t.Fatalf("preset leaked: %+v", nc)
	}
	a.openSameDirChat(src.rows[0])
	if a.newChat.Engine != "claude" || a.newChat.Model != src.rows[0].Model {
		t.Fatal("same-dir inherited preset")
	}
	a.openNewChatMachine("/repo/oneAgent", "remote")
	if a.newChat.presetID != "" || a.newChat.Model == "gpt-5.5" {
		t.Fatal("local preset reached remote")
	}
}

func TestWorkspacePresetEdit(t *testing.T) {
	src := newPresetSource(t)
	a := New(src)
	a.openSettings()
	a.settings.tab = 1
	w := ui.NewTester(a.View, 1160, 820)
	w.Frame()
	clickAccess(t, w, "对话偏好 · oneAgent")
	if a.settings.preset == nil || !w.HasText("保存偏好") {
		t.Fatal("no workspace defaults")
	}
	if err := w.Click("恢复通用设置"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if err := w.Click("保存偏好"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if src.presets["local-1"].Engine != "" || a.settings.preset != nil {
		t.Fatal("workspace reset failed")
	}
}

func TestWorkspaceBoardOpenPending(t *testing.T) {
	src := newPresetSource(t)
	src.rows[0].WorkspaceGroupID = "team"
	src.rows[1].WorkspaceGroupID = "team"
	src.rows[1].Status = "waiting"
	src.rows[2].WorkspaceGroupID = "other"
	src.rows[2].Status = "waiting"
	src.rows[2].Updated = src.rows[0].Updated
	a := New(src)
	a.switchSidebarMode(int(tree.ByWorkspace))
	_, roots := a.sidebarTree()
	for _, n := range roots {
		if n.Key == "ws:team" {
			a.showWorkspaceBoard(n)
		}
	}
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	if err := w.Click("预览首条"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if a.board == nil || a.board.preview == nil || a.board.preview.session.Key != src.rows[1].Key || a.selected == src.rows[1].Key {
		t.Fatal("pending shortcut skipped preview")
	}
	clickAccess(t, w, "进入对话")
	if a.board != nil || a.selected != src.rows[1].Key {
		t.Fatalf("opened %q", a.selected)
	}
}

func TestWorkspaceSessionIndent(t *testing.T) {
	src := newPresetSource(t)
	for i := 0; i < 3; i++ {
		src.rows[i].WorkspaceGroupID = "team"
		src.rows[i].Workspace = "oneAgent"
	}
	src.rows[0].NativeID = "main"
	src.rows[2].ParentThreadID = "main"
	src.rows[2].Engine = src.rows[0].Engine
	src.rows[2].NativeID = "child"
	a := New(src)
	a.switchSidebarMode(int(tree.ByWorkspace))
	w := ui.NewTester(a.View, 1200, 800)
	w.Frame()
	parent, ok := visibleSidebarTitle(w, src.rows[0].Title)
	sibling, found := visibleSidebarTitle(w, src.rows[1].Title)
	if !ok || !found || parent.X != sibling.X || parent.X != 46 {
		t.Fatalf("misaligned session titles: %+v %+v", parent, sibling)
	}
	badge, ok := w.Find("子 Agent 1")
	if !ok || badge.X >= a.sidebarWidth {
		t.Fatalf("missing sidebar child toggle %v", w.Texts())
	}
	w.ClickAt(badge.X+badge.W/2, badge.Y+badge.H/2)
	w.Frame()
	child, ok := visibleSidebarTitle(w, tree.AgentLabel(src.rows[2]))
	if !ok || child.X-parent.X != 12 {
		t.Fatalf("child indentation lost %+v %v", child, w.Texts())
	}
}
