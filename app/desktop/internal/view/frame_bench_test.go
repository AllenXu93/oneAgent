package view

import (
	"fmt"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

// A delta from a running turn repaints the window, and a repaint rebuilds
// every row the sidebar shows. These benchmarks measure what one frame costs,
// so a change that makes frames expensive shows up as a number: with 2856
// rows a frame is about 7.4 ms on x86_64 (Rosetta) and 4.4 ms on arm64, which
// is why live deltas gather into one frame per deltaFrame instead of painting
// on every display frame.

// benchSource is a fake source with many rows, so a frame pays what a real
// library makes it pay.
func benchSource(tb testing.TB, rows, events int) *fakeSource {
	tb.Helper()
	fs := &fakeSource{events: map[string][]engine.Event{}}
	now := time.Now()
	key := "m:a"
	fs.rows = append(fs.rows, model.Session{
		Key: key, Engine: "claude", Title: "the open session",
		CWD: "/repo/oneAgent", Workspace: "oneAgent", Machine: "macbook",
		Status: "in_progress", Active: true, Updated: now,
	})
	for i := 1; i < rows; i++ {
		fs.rows = append(fs.rows, model.Session{
			Key: fmt.Sprintf("c:claude:n%d", i), Engine: "claude", Title: fmt.Sprintf("session %d", i),
			CWD: "/repo/oneAgent", Workspace: "oneAgent", Machine: "macbook",
			Status: "completed", Updated: now.Add(-time.Duration(i) * time.Minute),
		})
	}
	var list []engine.Event
	for i := 0; i < events/4; i++ {
		at := now.Add(-time.Duration(events/4-i) * time.Second)
		list = append(list,
			engine.Event{Time: at, Turn: i + 1, TurnID: fmt.Sprintf("t%d", i+1), Type: engine.TypeUser, Text: "请检查这一轮的输出"},
			engine.Event{Time: at, Turn: i + 1, TurnID: fmt.Sprintf("t%d", i+1), Type: engine.TypeAssistant, Text: "我先看一下当前的实现，然后给出结论。"},
			engine.Event{Time: at, Turn: i + 1, TurnID: fmt.Sprintf("t%d", i+1), Type: engine.TypeToolUse, Tool: "shell", CallID: fmt.Sprintf("c%d", i), Summary: "go test ./...", Input: []byte(`{"command":"go test ./..."}`)},
			engine.Event{Time: at, Turn: i + 1, TurnID: fmt.Sprintf("t%d", i+1), Type: engine.TypeToolResult, Tool: "shell", CallID: fmt.Sprintf("c%d", i), Output: "ok  oneAgent/daemon  1.2s"},
		)
	}
	fs.events[key] = list
	return fs
}

func BenchmarkFrameWithManyRows(b *testing.B) {
	for _, rows := range []int{50, 500, 2856} {
		b.Run(fmt.Sprintf("rows=%d", rows), func(b *testing.B) {
			fs := benchSource(b, rows, 200)
			app := New(fs)
			tt := ui.NewTester(app.View, 1200, 800)
			tt.Frame()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				tt.Frame()
			}
		})
	}
}

func BenchmarkFrameWithLongTranscript(b *testing.B) {
	for _, events := range []int{200, 2000, 8000} {
		b.Run(fmt.Sprintf("events=%d", events), func(b *testing.B) {
			fs := benchSource(b, 200, events)
			app := New(fs)
			tt := ui.NewTester(app.View, 1200, 800)
			tt.Frame()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				tt.Frame()
			}
		})
	}
}
