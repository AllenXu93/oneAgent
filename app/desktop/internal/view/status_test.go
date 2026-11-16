package view

import (
	"bytes"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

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
