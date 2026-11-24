package view

import (
	"bytes"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func TestCodexWriterWaitShowsInTurnStatus(t *testing.T) {
	const waiting = "Codex 正占用此会话，释放后会自动发送。"
	app := New(newFakeSource(t))
	session := model.Session{Engine: "codex", Status: "in_progress"}
	now := time.Now()
	events := []engine.Event{
		{Time: now, Turn: 1, Type: engine.TypeUser, Text: "继续"},
		{Time: now, Turn: 1, Type: engine.TypeNotice, Kind: engine.NoticeWriterBusy, Text: waiting},
	}
	app.detail = present.Detail(session, events)
	window := ui.NewTester(func(c *ui.Context) {
		app.turn(c, transcriptView{detail: app.detail, md: &app.md}, app.detail.Turns[0])
	}, 840, 300)
	window.Frame()
	if !window.HasText(waiting) || window.HasText("正在执行…") {
		t.Fatal("a blocked turn should show the Codex writer wait in its status line")
	}

	events = append(events, engine.Event{Time: now, Turn: 1, Type: engine.TypeNotice, Text: "消息已自动发送。"})
	app.detail = present.Detail(session, events)
	window.Frame()
	if window.HasText(waiting) || !window.HasText("正在执行…") {
		t.Fatal("a turn should show its running status once the message was sent")
	}
}

func TestCompletedSessionDotDisappearsAfterOpening(t *testing.T) {
	f := newFakeSource(t)
	app := New(f)
	s := app.sessions[1]
	s.Status, s.Active, s.Unread = "completed", false, true
	app.sessions = []model.Session{s}
	theme := ui.LightTheme()
	hasUnreadDot := func() bool {
		img := ui.Render(func(c *ui.Context) {
			c.SetTheme(theme)
			tr := ui.TreeBase(c)
			tr.Root.Children(func() {
				open := false
				app.sessionRow(c, tr.Item(nil), &tree.Node{Session: &app.sessions[0]}, &open, false)
			})
		}, 380, 40, 1)
		for i := 0; i < len(img.Pix); i += 4 {
			pixel := img.Pix[i : i+4]
			if pixel[0] == theme.Success.R && pixel[1] == theme.Success.G && pixel[2] == theme.Success.B {
				return true
			}
		}
		return false
	}
	if !hasUnreadDot() {
		t.Fatal("unread completed session has no unread dot")
	}
	app.openSession(s.Key)
	if app.sessions[0].Unread {
		t.Fatal("opening the transcript did not mark the session as read")
	}
	if hasUnreadDot() {
		t.Fatal("completed session still shows an unread dot after reading")
	}
}

// TestFinishedSessionStopsSpinning draws a running session and then the same
// session once its turn has ended. A running row spins, so its frames differ
// as the spokes turn; a finished row must come to rest, or the window keeps
// showing work that is over.
func TestFinishedSessionStopsSpinning(t *testing.T) {
	f := newFakeSource(t)
	now := time.Now()
	f.rows = []model.Session{{
		Key: "c:codex:01a1d8f4", Engine: "codex", Title: "对比线上 Dynamo 模型兼容性",
		CWD: "/repo/oneAgent", Machine: "macbook",
		Status: "in_progress", Active: true, Updated: now,
	}}
	f.events = map[string][]engine.Event{}

	app := New(f)
	tt := ui.NewTester(app.View, 1100, 700)
	tt.Frame()
	if !animates(tt) {
		t.Fatal("a running session should spin in the sidebar")
	}

	// The turn ends, and the next list read carries the new status.
	f.mu.Lock()
	f.rows[0].Status, f.rows[0].Active = "completed", false
	f.rows[0].Updated = now.Add(time.Minute)
	done := f.rows[0]
	f.mu.Unlock()
	app.sessions = []model.Session{done}
	if app.detail != nil {
		app.detail.Session.Status, app.detail.Session.Active = "completed", false
	}
	tt.Frame()
	if animates(tt) {
		t.Fatal("a finished session still spins, so the row keeps showing work")
	}
}

// animates reports whether the window draws something different a moment
// later, as a spinner does.
func animates(tt *ui.Tester) bool {
	before := tt.Image()
	tt.Advance(150 * time.Millisecond)
	tt.Frame()
	return !bytes.Equal(before.Pix, tt.Image().Pix)
}
