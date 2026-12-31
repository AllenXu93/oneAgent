package view

import (
	"context"
	"slices"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func TestSessionTabsOpenCycleClose(t *testing.T) {
	a := New(newFakeSource(t))
	a.draft = "first draft"
	w := ui.NewTester(a.View, 1200, 800)
	w.Frame()
	w.Key(ui.Cmd, ui.KeyT)
	w.Frame()
	if !w.HasText("在新标签页打开") {
		t.Fatal("new tab picker missing")
	}
	w.Type("pagination")
	w.Frame()
	w.Key(0, ui.KeyEnter)
	w.Frame()
	w.Frame()
	if a.selected != "c:codex:n2" || !slices.Equal(a.tabs.keys, []string{"m:a", "c:codex:n2"}) {
		t.Fatalf("tabs=%v selected=%s", a.tabs.keys, a.selected)
	}
	a.draft = "second draft"
	w.Key(ui.Ctrl, ui.KeyTab)
	w.Frame()
	if a.selected != "m:a" || a.draft != "first draft" {
		t.Fatalf("keyboard switch: %s %q", a.selected, a.draft)
	}
	clickAccess(t, w, "标签 · Pagination test")
	if a.selected != "c:codex:n2" || a.draft != "second draft" {
		t.Fatalf("mouse switch: %s %q", a.selected, a.draft)
	}
	clickAccess(t, w, "关闭标签 · Pagination test")
	if a.selected != "m:a" || a.draft != "first draft" || len(a.tabs.keys) != 0 {
		t.Fatalf("close selected tab: %s %q %v", a.selected, a.draft, a.tabs.keys)
	}
	a.openSession("c:codex:n2")
	if a.draft != "second draft" {
		t.Fatal("closing a tab lost its draft")
	}
}

func TestSessionTabsPairRoutesSendAndPreservesUnread(t *testing.T) {
	src := newFakeSource(t)
	const peer = "c:codex:n2"
	src.rows[2].Unread = true
	src.events[peer] = []engine.Event{userEvent(0, 1, "first", "peer prompt")}
	a := New(src)
	a.draft = "left draft"
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	w.Key(ui.Cmd, ui.KeyD)
	w.Frame()
	w.Type("pagination")
	w.Frame()
	w.Key(0, ui.KeyEnter)
	w.Frame()
	w.Frame()
	s, _ := a.session(peer)
	if a.tabs.right != peer || a.selected != "m:a" || !w.HasText("peer prompt") || !s.Unread || a.detail.Session.Key != "m:a" {
		t.Fatalf("peer=%q selection=%q unread=%v", a.tabs.right, a.selected, s.Unread)
	}
	clickAccess(t, w, "切换到主区")
	if a.selected != peer || a.tabs.right != "m:a" || a.draft != "" {
		t.Fatalf("peer=%q selected=%q draft=%q", a.tabs.right, a.selected, a.draft)
	}
	a.draft = "only send to Codex"
	w.Frame()
	clickAccess(t, w, "发送")
	a.watching.Wait()
	w.Frame()
	src.mu.Lock()
	for _, key := range []string{"m:a", peer} {
		found := slices.ContainsFunc(src.events[key], func(e engine.Event) bool { return e.Type == engine.TypeUser && e.Text == "only send to Codex" })
		if (key == peer) != found {
			src.mu.Unlock()
			t.Fatalf("wrong recipient %s, sent=%v", key, found)
		}
	}
	src.mu.Unlock()
	clickAccess(t, w, "标签 · Fix long-context pricing")
	if a.selected != "m:a" || a.draft != "left draft" || a.tabs.right != peer {
		t.Fatalf("return to main %q draft %q", a.selected, a.draft)
	}
	clickAccess(t, w, "退出分屏")
	if a.tabs.preview != nil || a.tabs.right != "" || len(a.tabs.keys) != 2 {
		t.Fatal("leaving split should keep both tabs")
	}
}

func TestSessionTabsCompactAndRemoval(t *testing.T) {
	a := New(newFakeSource(t))
	a.draft = "test"
	w := ui.NewTester(a.View, 760, 520)
	w.Frame()
	if err := w.RightClick("Wire the desktop"); err != nil {
		t.Fatal(err)
	}
	if err := w.ChooseMenuItem("在右侧分屏打开"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	w.Frame()
	if a.tabs.preview == nil || !a.sidebarCollapsed {
		t.Fatal("narrow split failed")
	}
	send, ok := w.AccessByRole(ui.RoleButton, "排队")
	if !ok || send.Bounds.X+send.Bounds.W > a.tabs.mainWidth {
		t.Fatalf("send button outside left pane: %+v %v", send.Bounds, a.tabs.mainWidth)
	}
	a.setSessions(slices.DeleteFunc(slices.Clone(a.sessions), func(s model.Session) bool { return s.Key == "c:codex:n1" }))
	w.Frame()
	if a.tabs.preview != nil || a.tabs.right != "" || len(a.tabs.keys) > 0 {
		t.Fatal("deleted peer stayed visible")
	}
}

func TestSideConversationLiveResetAndRevocation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &sideConversation{cancel: cancel}
	p.apply(source.ConversationWindow{Events: []engine.Event{userEvent(0, 1, "t1", "hello")}})
	p.apply(source.ConversationWindow{Delta: []engine.Event{{Type: engine.TypeAssistantDelta, Time: feedAt(1), TurnID: "t1", Turn: 1, StreamID: "a", Text: "world"}}})
	if b := finalReply(p.detail.Turns[0]); b == nil || b.Text != "world" {
		t.Fatal("peer lost assistant delta")
	}
	p.apply(source.ConversationWindow{Reset: true, Events: []engine.Event{userEvent(0, 2, "t2", "new")}})
	if len(p.detail.Turns) != 1 || p.detail.Turns[0].ID != "t2" {
		t.Fatal("peer retained old history")
	}
	p.apply(source.ConversationWindow{Revoked: true})
	p.apply(source.ConversationWindow{Events: []engine.Event{userEvent(0, 1, "t1", "late")}})
	if p.detail != nil || len(p.events) > 0 || ctx.Err() == nil {
		t.Fatal("revoked transcript resurfaced")
	}
}

func TestAssistantSideHistoryPaginationAndReset(t *testing.T) {
	f := newFakeSource(t)
	key := f.rows[1].Key
	src := &messageSearchSource{fakeSource: f, older: map[string][]engine.Event{key: {userEvent(0, 1, "old", "earlier prompt")}}}
	a := New(src)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &sideConversation{session: f.rows[1], ctx: ctx, cancel: cancel}
	a.tabs.preview = p
	page := source.ConversationWindow{Events: []engine.Event{userEvent(1, 2, "new", "latest prompt")}, Previous: 42, HasEarlier: true}
	p.apply(page)
	a.loadPreviewHistory(p, src)
	p.apply(page)
	if p.history.hasEarlier || len(p.detail.Turns) != 2 || p.detail.Turns[0].ID != "old" {
		t.Fatal("lost earlier page after tail refresh")
	}
	p.apply(source.ConversationWindow{Reset: true, Events: page.Events})
	if len(p.detail.Turns) != 1 || len(p.history.earlier) != 0 {
		t.Fatal("stale history after reset")
	}
	p.apply(source.ConversationWindow{Revoked: true})
	if p.detail != nil || p.history != nil {
		t.Fatal("history retained after revocation")
	}
}
