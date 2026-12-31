package view

import (
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func TestScheduledCheck(t *testing.T) {
	fs := newFakeSource(t)
	fs.rows = fs.rows[:1]
	fs.rows[0].Engine = "codex"
	fs.rows[0].Active, fs.rows[0].Status = false, "completed"
	at := time.Date(2026, 12, 31, 18, 0, 0, 0, time.Local)
	const title = "社区巡检"
	const report = "所有检查均已通过"
	fs.events["m:a"] = []engine.Event{
		{Type: engine.TypeNotice, Time: at, TurnID: "job", Kind: engine.NoticeScheduledTask, Summary: title,
			Text: "每天按 Asia/Singapore 时间巡检社区仓库。" + strings.Repeat("检查开放的 PR、审查意见和 CI 的状态。", 8)},
		{Type: engine.TypeAssistant, Time: at.Add(time.Minute), TurnID: "job", Kind: engine.AssistantNoUpdate, Summary: title, Text: report},
	}
	a := New(fs)
	a.watching.Wait()
	w := ui.NewTester(a.View, 1120, 780)
	w.Frame()
	w.Frame()
	const toggle = "1 次检查 · 无更新"
	texts := func() string { return strings.Join(w.Texts(), " ") }
	for _, label := range []string{"已安排的任务 · " + title, toggle, "18:00", "由定时任务发送", "显示更多"} {
		if !strings.Contains(texts(), label) {
			t.Fatalf("missing %q in %s", label, texts())
		}
	}
	if strings.Contains(texts(), report) {
		t.Fatal("check was not folded")
	}
	clickAccess(t, w, "显示更多")
	if !a.detail.Turns[0].PromptOpen || a.detail.Turns[0].CheckOpen {
		t.Fatal("prompt and report should open independently")
	}
	clickAccess(t, w, "收起")
	clickAccess(t, w, toggle)
	w.Frame()
	if !strings.Contains(texts(), report) || a.detail.Turns[0].PromptOpen {
		t.Fatalf("report did not open: %s", texts())
	}
	clickAccess(t, w, toggle)
	w.Frame()
	if strings.Contains(texts(), report) {
		t.Fatal("report did not fold again")
	}
}

func TestScheduledUpdateVisible(t *testing.T) {
	fs := newFakeSource(t)
	fs.rows = fs.rows[:1]
	fs.rows[0].Engine, fs.rows[0].Status, fs.rows[0].Active = "codex", "completed", false
	fs.events["m:a"] = []engine.Event{
		{Type: engine.TypeAssistant, Time: time.Now(), TurnID: "job", Kind: engine.AssistantUpdate, Summary: "巡检", Text: "发现新问题"},
	}
	a := New(fs)
	a.watching.Wait()
	w := ui.NewTester(a.View, 920, 680)
	w.Frame()
	w.Frame()
	text := strings.Join(w.Texts(), " ")
	if !strings.Contains(text, "发现新问题") || strings.Contains(text, "无更新") || strings.Contains(text, "由定时任务发送") {
		t.Fatalf("unexpected task update: %s", text)
	}
}
