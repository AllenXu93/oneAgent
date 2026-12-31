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

func TestScheduledPromptMarkdown(t *testing.T) {
	fs := newFakeSource(t)
	fs.rows = fs.rows[:1]
	fs.rows[0].Engine, fs.rows[0].Status, fs.rows[0].Active = "codex", "completed", false
	command := "loopx --format json " + strings.Repeat("--option value ", 16) + "--end"
	prompt := "LoopX managed heartbeat bootstrap v2\n**每次唤醒先执行：**\n```sh\n" + command + "\n```\n读取完整结果，保留 `task_body`。"
	fs.events["m:a"] = []engine.Event{
		{Type: engine.TypeNotice, Time: time.Now(), TurnID: "job", Kind: engine.NoticeScheduledTask, Summary: "巡检", Text: prompt},
	}
	a := New(fs)
	a.watching.Wait()
	w := ui.NewTester(a.View, 1120, 780)
	w.Frame()
	w.Frame()
	checkPreview := func() {
		t.Helper()
		if !w.HasText("显示更多") || !w.HasText("LoopX managed heartbeat bootstrap v2\n每次唤醒先执行：") || w.HasText("--end") || w.HasText("```") || w.HasText("**") {
			t.Fatalf("unexpected preview: %q", w.Texts())
		}
	}
	checkPreview()
	clickAccess(t, w, "显示更多")
	w.Frame()
	if !w.HasText("每次唤醒先执行") || !w.HasText("task_body") || w.HasText("```") || w.HasText("**") || w.HasText("`task_body`") {
		t.Fatalf("expected rendered Markdown: %q", w.Texts())
	}
	code, ok := w.Find(command)
	if !ok || code.H > 32 || code.W < 200 || code.X+code.W > 1120 {
		t.Fatalf("expected single, unwrapped command, got %+v in %q", code, w.Texts())
	}
	w.Scroll(code.X+50, code.Y+5, 5000, 0)
	w.Frame()
	moved, ok := w.Find(command)
	if !ok || moved.X >= code.X || moved.X+moved.W > 1120 {
		t.Fatalf("code did not scroll horizontally: %+v -> %+v", code, moved)
	}
	if a.detail.Turns[0].Scheduled.Prompt != prompt {
		t.Fatal("rendering changed the stored prompt")
	}
	clickAccess(t, w, "收起")
	w.Frame()
	checkPreview()
}

func TestScheduledPromptPreservesCode(t *testing.T) {
	const code = "~~~sh\nprintf 'a  b'\n  echo **literal**\n~~~"
	p := prepareScheduledPrompt(code + "\n第一行\n第二行")
	if p.preview != "printf 'a  b'\necho **literal**" || p.body != code+"\n第一行  \n第二行" {
		t.Fatalf("unexpected prompt: %+v", p)
	}
}
