package view

import (
	"context"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

type displaySource struct {
	*fakeSource
	prefs source.DisplayPreferences
}

func (s *displaySource) DisplayPreferences() source.DisplayPreferences { return s.prefs }
func (s *displaySource) SetDisplayPreferences(next source.DisplayPreferences) error {
	s.prefs = next
	return nil
}

func TestDisplaySettingsLivePreviewAndReset(t *testing.T) {
	src := &displaySource{fakeSource: newFakeSource(t)}
	src.prefs.Behavior.KeepPosition = true
	a := New(src)
	a.openSettings()
	w := ui.NewTester(a.View, 1160, 960)
	w.Frame()
	if err := w.Click("对话"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	clickAccess(t, w, "开关 · 推荐下一句")
	if !src.prefs.Behavior.PromptSuggestions {
		t.Fatal("suggestion preference not saved")
	}
	clickAccess(t, w, "开关 · 后续消息默认排队")
	if !src.prefs.Behavior.PreferSteer {
		t.Fatal("queue preference not saved")
	}
	clickAccess(t, w, "增大文字大小")
	w.Frame()
	if src.prefs.Appearance.FontSize != 15 || a.settings.sample.Theme.FontSize != 15 {
		t.Fatalf("size=%+v", src.prefs)
	}
	if err := w.Click("等宽"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if !src.prefs.Appearance.Monospace {
		t.Fatal("font choice not saved")
	}
	if err := w.Click("全宽"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if a.chatWidth() != 1160 {
		t.Fatal("width not applied")
	}
	if err := w.Click("重置"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if src.prefs.Appearance != (source.ChatAppearance{}) || !src.prefs.Behavior.KeepPosition {
		t.Fatal("reset affected behavior")
	}
}

func TestWorkspaceDisplayAndFilter(t *testing.T) {
	src := &displaySource{fakeSource: newFakeSource(t)}
	src.prefs.Workspace.StartInWorkspaces = true
	a := New(src)
	a.setWorkspaces([]source.Workspace{{ID: "blank", Name: "blank", Path: "/blank"}})
	if a.mode != int(tree.ByWorkspace) {
		t.Fatal("startup ignored")
	}
	visible := func() bool {
		_, roots := a.sidebarTree()
		for _, r := range roots {
			if r.Name == "blank" {
				return true
			}
		}
		return false
	}
	if visible() {
		t.Fatal("empty workspace visible by default")
	}
	a.openSettings()
	a.settings.tab = 1
	w := ui.NewTester(a.View, 1160, 800)
	w.Frame()
	clickAccess(t, w, "开关 · 显示空工作空间")
	if !visible() || !src.prefs.Workspace.ShowEmpty {
		t.Fatalf("empty workspace missing, app=%+v saved=%+v list=%+v", a.display.Workspace, src.prefs.Workspace, a.workspaces)
	}
	a.query = "pagination"
	if visible() {
		t.Fatal("empty workspace leaked into search")
	}
}

func TestDisplaySendBehavior(t *testing.T) {
	for _, image := range []bool{false, true} {
		src := newFakeSource(t)
		a := New(src)
		a.sending[a.selected] = true
		a.display.Behavior.PreferSteer = true
		if image {
			a.attachments = []string{"/tmp/photo.png"}
		}
		if !a.send("hello") {
			t.Fatal("send refused")
		}
		a.watching.Wait()
		if src.steers != 1 || len(a.pending) != 0 || image && len(a.echo[a.selected].Images) != 1 {
			t.Fatalf("image=%v steers=%v pending=%d", image, src.steers, len(a.pending))
		}
	}
	src := newFakeSource(t)
	src.rows[0].Active = false
	src.rows[0].Status = "completed"
	a := New(src)
	a.display.Behavior.KeepPosition = true
	a.chat.FollowEnd = false
	a.scrollToLast = false
	if !a.send("hello") {
		t.Fatal("send refused")
	}
	a.watching.Wait()
	if a.scrollToLast || a.chat.FollowEnd {
		t.Fatal("reading position lost")
	}
}

func TestDisplayWorkspaceWelcome(t *testing.T) {
	a := NewDeferred(newFakeSource(t))
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	if err := w.Click("创建工作空间"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if a.settings == nil || a.settings.tab != 1 || !a.settings.wsCreateOpen || !w.HasText("新建工作空间") {
		t.Fatal("workspace dialog did not open")
	}
}

func TestDisplayCtrlEnterReversesQueuePreference(t *testing.T) {
	for _, preferSteer := range []bool{false, true} {
		src := newFakeSource(t)
		a := New(src)
		a.sending[a.selected] = true
		a.display.Behavior.PreferSteer = preferSteer
		w := ui.NewTester(a.View, 1160, 800)
		focusComposer(t, a, w)
		a.modelChoice = a.sessionModel
		w.Type("keyboard")
		w.Frame()
		w.Key(ui.Ctrl, ui.KeyEnter)
		w.Frame()
		a.watching.Wait()
		if preferSteer && (src.steers != 0 || len(a.pending) != 1) || !preferSteer && src.steers != 1 {
			t.Fatalf("preferSteer=%v steers=%v queued=%d", preferSteer, src.steers, len(a.pending))
		}
	}
}

func TestToolboxPositionAndRestore(t *testing.T) {
	src := &displaySource{fakeSource: newFakeSource(t)}
	a := New(src)
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	check := func(collapsed bool) {
		t.Helper()
		w.Frame()
		tool, ok := w.Access("会话工具箱")
		title, found := w.AccessByRole(ui.RoleHeading, "")
		if !ok || !found || (tool.Bounds.Y < title.Bounds.Y+title.Bounds.H) != collapsed || src.prefs.Appearance.ToolboxCollapsed != collapsed || a.toolbox.open {
			t.Fatalf("collapsed=%t tool=%+v heading=%+v prefs=%+v open=%v", collapsed, tool.Bounds, title.Bounds, src.prefs, a.toolbox.open)
		}
	}
	check(false)
	clickAccess(t, w, "会话工具箱")
	clickAccess(t, w, "收起工具箱")
	check(true)
	a = New(src)
	w = ui.NewTester(a.View, 1120, 760)
	check(true)
	clickAccess(t, w, "会话工具箱")
	clickAccess(t, w, "悬浮工具箱")
	check(false)
	a.openSettings()
	w.Frame()
	if err := w.Click("对话"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if err := w.Click("收起"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if !src.prefs.Appearance.ToolboxCollapsed {
		t.Fatal("settings did not persist collapsed mode")
	}
}

type gatewaySettingsSource struct {
	*fakeSource
	writes int
}

func (*gatewaySettingsSource) RemoteSettings(context.Context) (source.RemoteSettings, error) {
	return source.RemoteSettings{Enabled: true, TokenSet: true, URL: "https://gateway.test"}, nil
}
func (s *gatewaySettingsSource) SetRemoteSettings(_ context.Context, p source.RemoteSettingsChange) (source.RemoteSettings, error) {
	s.writes++
	return source.RemoteSettings{URL: p.URL, TokenSet: true, Enabled: p.Enabled}, nil
}

func TestSettingsGatewayRequiresNewToken(t *testing.T) {
	src := &gatewaySettingsSource{fakeSource: newFakeSource(t)}
	a := New(src)
	a.openSettings()
	a.settings.tab = 2
	w := ui.NewTester(a.View, 760, 540)
	w.Frame()
	a.settings.remoteURL = "https://other.test"
	a.saveRemoteSettings()
	if src.writes != 0 || a.settings.remoteErr == "" {
		t.Fatal("reused token across gateway change")
	}
	a.settings.remoteToken = "new"
	a.saveRemoteSettings()
	if src.writes != 1 || a.settings.remoteToken != "" || a.settings.remoteErr != "" {
		t.Fatal("new connection not applied")
	}
}

func TestShowSubagentsSetting(t *testing.T) {
	src := &displaySource{fakeSource: newFakeSource(t)}
	src.rows = sidebarAgentRows()
	a := New(src)
	parent := "codex:parent"
	hasBranch := func(a *App) bool {
		a.sidebarTree()
		return a.treeCache.timeline.branches[parent] != nil
	}
	if !hasBranch(a) {
		t.Fatal("missing child branch by default")
	}
	a.openSettings()
	a.settings.tab = 1
	w := ui.NewTester(a.View, 1160, 800)
	w.Frame()
	clickAccess(t, w, "开关 · 显示子 Agent")
	if hasBranch(a) || !src.prefs.Workspace.HideSubagents {
		t.Fatal("toggle did not hide the child branch and save the preference")
	}
	reopened := New(src)
	if reopened.selected != parent {
		t.Fatalf("startup selected %q instead of the visible main session", reopened.selected)
	}
	if hasBranch(reopened) || len(reopened.treeCache.visible) != 1 || reopened.treeCache.visible[0].Key != parent {
		t.Fatal("sidebar did not restore the hidden preference")
	}
	_, children := familyLinks(reopened.treeCache.visible[0], reopened.sessions)
	if len(children) != 1 || children[0].Key != "codex:child" {
		t.Fatal("hiding a child removed it from the main conversation")
	}
	w.Frame()
	clickAccess(t, w, "开关 · 显示子 Agent")
	if !hasBranch(a) || src.prefs.Workspace.HideSubagents {
		t.Fatal("toggle did not restore the child branch")
	}
}
