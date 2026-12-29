package view

import (
	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"testing"
	"time"
)

func TestAgentIslandScopeAndDisclosure(t *testing.T) {
	now := time.Now()
	rows := []model.Session{
		{Key: "old", Title: "Old", Status: "waiting", Updated: now.Add(-72 * time.Hour), Active: true},
		{Key: "failed", Title: "Check", Status: "failed", Updated: now},
		{Key: "run", Title: "Run", Status: "working"},
		{Key: "read", Title: "Read", Status: "completed"},
		{Key: "done", Title: "Unread", Status: "completed", Unread: true, Remote: true},
		{Key: "hidden", Title: "Archived", Status: "waiting", Archived: true},
	}
	a := New(newFakeSource(t))
	i := &a.island
	a.sessions = rows
	i.snapshot = islandSessions(rows, now, false)
	if len(i.snapshot.items) > 0 {
		t.Fatal("collapsed panel retains session titles")
	}
	if i.snapshot.counts != [3]int{2, 1, 1} {
		t.Fatal(i.snapshot)
	}
	w := ui.NewTester(a.islandView, 370, 228)
	w.Frame()
	if w.HasText("Check") || w.HasText("Unread") {
		t.Fatal("title visible in collapsed panel")
	}
	clickAccess(t, w, "展开灵动岛")
	if i.snapshot.items[0].key != "failed" || !w.HasText("Check") || !w.HasText("Unread") || w.HasText("Read") || w.HasText("Archived") {
		t.Fatalf("list %v", w.Texts())
	}
	w.Key(0, ui.KeyEscape)
	w.Frame()
	if i.expanded || w.HasText("Check") {
		t.Fatal("escape must hide titles")
	}
}

func TestAgentIslandNavigation(t *testing.T) {
	a := New(newFakeSource(t))
	a.draft = "keep"
	a.island.snapshot = islandSessions(a.sessions, time.Now(), true)
	a.island.expanded = true
	w := ui.NewTester(a.islandView, 370, 316)
	w.Frame()
	a.islandAction("removed")
	if !a.island.expanded || a.draft != "keep" {
		t.Fatal("disappeared entry changed conversation")
	}
	clickAccess(t, w, "切换到 Wire the desktop")
	if a.island.expanded || a.selected != "c:codex:n1" || a.draft != "" {
		t.Fatalf("open %q", a.selected)
	}
	a.openSession("m:a")
	if a.draft != "keep" {
		t.Fatal("lost draft")
	}
}

func TestAgentIslandPlacement(t *testing.T) {
	area := mygo.Rectangle{X: -1600, Y: 42, Width: 1600, Height: 800}
	compact := islandBounds(area, false, 0)
	expanded := islandBounds(area, true, 150)
	if compact.Y != expanded.Y || expanded.Y <= area.Y || compact.X+compact.Width/2 != -800 || expanded.X+expanded.Width/2 != -800 || expanded.Height != 316 {
		t.Fatal(compact, expanded)
	}
}

func TestAgentIslandKeepsNewChatDraft(t *testing.T) {
	a := New(newFakeSource(t))
	a.newChat = &newChatState{Draft: "draft with attachment", Attachments: []string{"one.png"}}
	a.island.snapshot = islandSessions(a.sessions, time.Now(), true)
	a.islandAction("c:codex:n1")
	if a.newChat == nil || !a.island.draftBlocked || a.newChat.Draft != "draft with attachment" || len(a.newChat.Attachments) != 1 {
		t.Fatal("island replaced a new chat with an unsent draft")
	}
}

type islandSource struct {
	*fakeSource
	enabled bool
}

func (s *islandSource) AgentIsland() bool           { return s.enabled }
func (s *islandSource) SetAgentIsland(v bool) error { s.enabled = v; return nil }

func TestAgentIslandSwitch(t *testing.T) {
	src := &islandSource{fakeSource: newFakeSource(t)}
	a := New(src)
	w := ui.NewTester(a.islandSetting, 460, 90)
	w.Frame()
	for _, enabled := range []bool{true, false} {
		toggle, ok := w.AccessByRole(ui.RoleSwitch, "Agent 灵动岛")
		if !ok {
			t.Fatal("island switch missing")
		}
		w.ClickAt(toggle.Bounds.X+5, toggle.Bounds.Y+5)
		w.Frame()
		if a.island.enabled != enabled || src.enabled != enabled {
			t.Fatal("island preference not applied")
		}
	}
}

func TestIslandReservesCameraAndFollowsSecondaryDisplay(t *testing.T) {
	cut := mygo.Rectangle{X: -847, Y: -70, Width: 185, Height: 32}
	for _, expanded := range []bool{true, false} {
		r := notchBounds(cut, expanded, 14)
		if r.Y != cut.Y || r.X*2+r.Width != cut.X*2+cut.Width || r.Height < 32 || (!expanded && r.Height != 32) {
			t.Fatal(r)
		}
		a := New(newFakeSource(t))
		a.island.notch = cut
		a.island.expanded = expanded
		a.island.snapshot.counts = [3]int{3, 2, 1}
		w := ui.NewTester(a.islandView, r.Width, r.Height)
		w.Frame()
		for _, label := range []string{"1", "2", "3"} {
			rect, ok := w.Find(label)
			if !ok || rect.Y >= 32 || rect.X+rect.W > float32(cut.X-r.X) && rect.X < float32(cut.X+cut.Width-r.X) {
				t.Fatalf("%s behind cutout: %v", label, rect)
			}
		}
	}
}
