package view

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/egoist/mygo/ui"
)

type polishHostSource struct{ *fakeSource }

func (f *polishHostSource) Assistant(_ context.Context, p gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error) {
	h := gatewayapi.AssistantHost{ID: "mini", Machine: "studio-workstation-03.local", Local: true, Ready: true, Model: "custom"}
	o := gatewayapi.AssistantSnapshot{
		Host: &h, Hosts: []gatewayapi.AssistantHost{h}, Local: true, Name: "我的助理", Enabled: true,
		Threads: []gatewayapi.AssistantThread{
			{ID: "alpha", Title: "跟进桌面版优化与回归验证", CWD: "/Users/demo/develop/projects/oneAgent/app/desktop"},
			{ID: "beta", Title: "检查发布状态"},
		},
	}
	if p.Op == "open" {
		o.ThreadID = p.ThreadID
	}
	if p.Op == "settings" || p.Op == "save" {
		o.Settings = &gatewayapi.AssistantSettings{Enabled: true, Model: h.Model, URL: "https://model.test/v1", Name: o.Name, KeySet: true}
	}
	return o, nil
}

func TestDesktopPolishAssistant(t *testing.T) {
	a := New(&polishHostSource{newFakeSource(t)})
	w := ui.NewTester(a.View, 760, 520)
	repaint := func() { a.watching.Wait(); w.Frame(); w.Frame() }
	open := func() {
		a.openAssistant("list")
		repaint()
		if err := w.Click("跟进桌面版优化与回归验证"); err != nil {
			t.Fatal(err)
		}
		repaint()
	}
	key := a.selected
	open()
	w.Type("请跟进今天的发布")
	repaint()
	if *a.assistant.drafts["alpha"] != "请跟进今天的发布" {
		t.Fatal("failed to type draft")
	}
	a.openSession(key)
	repaint()
	open()
	st := a.assistant
	if st.hostID != "mini" || st.drafts["alpha"] == nil || *st.drafts["alpha"] != "请跟进今天的发布" {
		t.Fatal("host draft lost on return")
	}
	title, ok := w.AccessByRole(ui.RoleHeading, "跟进桌面版优化与回归验证")
	if !ok || title.Bounds.W < 96 || !w.HasText("切换") {
		t.Fatalf("narrow heading: %+v", title)
	}
	saveRenderIfRequested(t, w, "hostchat-760.png")
	w.SetSize(1120, 760)
	repaint()
	saveRenderIfRequested(t, w, "host-draft-after.png")
	a.openAssistant("settings")
	repaint()
	if err := w.Click("保存设置"); err != nil {
		t.Fatal(err)
	}
	repaint()
	if !w.HasText("已保存") {
		t.Fatal("no save acknowledgement")
	}
	sw, ok := w.AccessByRole(ui.RoleSwitch, "")
	if !ok {
		t.Fatal("missing switch")
	}
	w.ClickAt(sw.Bounds.X+sw.Bounds.W/2, sw.Bounds.Y+sw.Bounds.H/2)
	w.Advance(time.Second)
	repaint()
	if st.edit.Enabled || !w.HasText("尚未保存") || w.HasText("已保存") {
		t.Fatal("stale saved label")
	}
	saveRenderIfRequested(t, w, "model-dirty.png")
	st.edit.Enabled = true
	st.edit.Name += "2"
	repaint()
	if !w.HasText("尚未保存") {
		t.Fatal("nickname not tracked")
	}
	st.edit.Name = st.data.Settings.Name
	repaint()
	if w.HasText("尚未保存") {
		t.Fatal("reverting must clear dirty state")
	}
}

func TestDesktopPolishUnreadScopeAndFold(t *testing.T) {
	f := &displaySource{fakeSource: layoutFakeSource(t)}
	for i := 1; i < len(f.rows); i++ {
		f.rows[i].Unread = true
	}
	a := New(f)
	a.homeMachine = homeLocal
	remote := f.rows[3].Key
	a.completions.unread = []source.TurnCompletion{
		{Session: remote, Machine: "linuxbox", FinishedAt: time.Now()},
		{Session: "remote-early", Machine: "linuxbox", FinishedAt: time.Now()},
	}
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	w.Frame()
	if len(a.unreadSessions()) != 3 || w.HasText("Docs") {
		t.Fatal("remote mixed in local panel")
	}
	saveRenderIfRequested(t, w, "machine-unread.png")
	clickAccess(t, w, "展开或收起未读会话")
	w.Frame()
	if f.prefs.Workspace.UnreadPanel != "closed" {
		t.Fatal("fold not persisted")
	}
	saveRenderIfRequested(t, w, "unread-folded.png")
	clickAccess(t, w, "全部标为已读")
	w.Frame()
	if !a.readAt[remote].IsZero() || len(a.completions.unread) != 2 || len(a.unreadSessions()) != 0 {
		t.Fatal("wrong machine marked")
	}
	a.homeMachine = "linuxbox"
	if len(a.unreadSessions()) != 2 {
		t.Fatal("remote completions lost")
	}
	a.markAllUnread()
	if len(a.unreadSessions()) != 0 || len(a.completions.unread) != 0 {
		t.Fatal("remote unread left")
	}
}

func TestDesktopPolishNavigationAndToolbox(t *testing.T) {
	a, w := newDesktopLayoutTester(t, 760, 520)
	b, ok := w.Access("看板")
	if !ok {
		t.Fatal("board missing")
	}
	a.draft = strings.Repeat("第一行内容\n", 10)
	for range 4 {
		w.Frame()
	}
	tool, ok := w.Access("会话工具箱")
	if !ok || tool.Bounds.Y > 32 || a.display.Appearance.ToolboxCollapsed {
		t.Fatalf("temporary docking failed: %+v", tool)
	}
	a.draft = ""
	for range 4 {
		w.Frame()
	}
	if a.toolbox.docked {
		t.Fatal("toolbox did not float again")
	}
	a.sidebarNewChat()
	w.Frame()
	nc := a.newChat
	nc.Draft = "我的草稿"
	w.Frame()
	now, ok := w.Access("看板")
	if !ok || now.Bounds.Y != b.Bounds.Y {
		t.Fatalf("board moved: %+v", now)
	}
	clickAccess(t, w, "看板")
	if a.board == nil {
		t.Fatal("board closed")
	}
	w.Key(0, ui.KeyEscape)
	w.Frame()
	if a.board != nil || a.newChat != nc || nc.Draft != "我的草稿" {
		t.Fatal("board lost draft")
	}
	w.Key(ui.Cmd, ui.KeyK)
	w.Frame()
	if a.pickOpen != "switch-session" {
		t.Fatal("no search")
	}
	w.Key(0, ui.KeyEscape)
	w.Frame()
	if a.pickOpen != "" || a.newChat != nc || nc.Draft != "我的草稿" {
		t.Fatal("search lost draft")
	}
}

func TestDesktopPolishReturnToReading(t *testing.T) {
	f := newFakeSource(t)
	key, peer := f.rows[0].Key, f.rows[1].Key
	f.rows[0].Status = "completed"
	f.rows[0].Active = false
	f.events[key] = nil
	for i := 1; i <= 24; i++ {
		id := fmt.Sprintf("turn-%02d", i)
		f.events[key] = append(f.events[key],
			engine.Event{Type: engine.TypeUser, Turn: i, TurnID: id, Text: "问题" + id},
			engine.Event{Type: engine.TypeAssistant, Turn: i, TurnID: id, Text: "回复" + id},
		)
	}
	a := New(f)
	a.openSession(key)
	w := ui.NewTester(a.View, 1120, 760)
	draw := func() { w.Frame(); w.Frame(); w.Frame() }
	draw()
	a.chat.ScrollTo(8, ui.Start)
	draw()
	w.Scroll(600, 240, 0, 38)
	draw()
	before, ok := w.Find("问题turn-10")
	if !ok || before.H == 0 || a.chat.AtEnd() {
		first, last := a.chat.Visible()
		t.Fatalf("fixture: %+v %d-%d turns=%d", before, first, last, len(a.detail.Turns))
	}
	a.openSession(peer)
	draw()
	a.openSession(key)
	draw()
	after, ok := w.Find("问题turn-10")
	if !ok || math.Abs(float64(after.Y-before.Y)) > 2 || a.chat.AtEnd() {
		t.Fatalf("reading lost: %+v -> %+v", before, after)
	}
	saveRenderIfRequested(t, w, "reading-restored.png")
	a.openSession(peer)
	draw()
	a.openMessageHit(messageHit{key: key, turn: "turn-02", user: true})
	draw()
	if first, _ := a.chat.Visible(); first > 1 {
		t.Fatalf("search target overridden: %d", first)
	}
	a.chat.ScrollToEnd()
	draw()
	a.openSession(peer)
	draw()
	a.openSession(key)
	draw()
	if !a.chat.AtEnd() {
		t.Fatal("did not follow tail")
	}
}
