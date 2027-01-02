package view

import (
	"testing"
	"time"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func traceFixture() []engine.Event {
	events := []engine.Event{
		{Type: engine.TypeNotice, Text: "开始会话", TurnID: "a"},
		{Type: engine.TypeUser, Text: "检查这次改动，确认测试结果", TurnID: "a"},
		{Type: engine.TypeNotice, Kind: engine.NoticeAttachedFile, Text: "README.md", TurnID: "a"},
		{Type: engine.TypeAssistant, Text: "我先核对改动范围，再运行相关测试。", TurnID: "a"},
		{Type: engine.TypeToolUse, Tool: "Shell", CallID: "test", Input: []byte(`{"command":"go test ./..."}`), TurnID: "a"},
		{Type: engine.TypeToolResult, CallID: "test", Output: "ok   example.com/project   1.007s", TurnID: "a"},
		{Type: engine.TypeAssistant, Text: "测试全部通过。", Usage: &engine.TokenUsage{Input: 4020, Output: 124, CacheRead: 1300}, UsageID: "1", TurnID: "a"},
		{Type: engine.TypeUser, Text: "还有未提交的文件吗？", TurnID: "b"},
		{Type: engine.TypeToolUse, Tool: "Shell", CallID: "status", Command: "git status --short", TurnID: "b"},
		{Type: engine.TypeToolResult, CallID: "status", Output: "M README.md", TurnID: "b"},
		{Type: "text", Text: "README.md 有一处未提交的修改。", TurnID: "b"},
	}
	for i := range events {
		events[i].Time = time.Date(2026, 1, 1, 10, 0, i, 0, time.Local)
	}
	return events
}

func TestSessionTraceGrouping(t *testing.T) {
	events := traceFixture()
	events = append(events,
		engine.Event{Type: engine.TypeToolResult, TurnID: "b", CallID: "test", Output: "failed", IsError: true},
		engine.Event{Type: engine.TypeUsage, TurnID: "b", UsageID: "1", Usage: events[6].Usage},
	)
	d := buildTrace("codex", events)
	if d.turns != 2 || d.calls != 2 || d.cost.Input != 4020 || d.last.Sub(d.first) != 10*time.Second {
		t.Fatalf("wrong trace statistics: %d %d %+v", d.turns, d.calls, d.cost)
	}
	if d.rows[4].preview != "go test ./..." || d.rows[4].duration != "1s" || d.rows[5].tool != "Shell" || d.rows[10].lane != traceModel || !d.rows[11].failed || d.rows[11].tool != "" {
		t.Fatal("tool pair, error or legacy reply mismatch")
	}
	if traceEvent("codex", engine.Event{Type: engine.TypeUser, Imported: true}).role != "上下文" || traceEvent("codex", engine.Event{Type: engine.TypeUser, Kind: engine.UserSteer}).role != "插话" {
		t.Fatal("lost context or steer")
	}
	if !utf8.ValidString(tracePrefix("测试", 4)) {
		t.Fatal("split unicode")
	}
}

func TestSessionTraceNavigation(t *testing.T) {
	f := newFakeSource(t)
	key := f.rows[0].Key
	f.events[key] = traceFixture()
	s := &messageSearchSource{fakeSource: f}
	a := New(s)
	a.draft = "未发草稿"
	w := ui.NewTester(a.View, 1260, 820)
	w.Frame()
	if len(s.reads) > 0 {
		t.Fatal("chat eagerly read a trace")
	}
	if err := w.Click("轨迹"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	w.Frame()
	tr := a.tracePane
	if tr == nil || len(tr.matches) != 11 || !w.HasText("工具") || a.draft != "未发草稿" {
		t.Fatalf("missing trace: %v", w.Texts())
	}
	clickAccess(t, w, "事件 5 · 第 1 轮 · 调用")
	w.Frame()
	if tr.expanded != 4 || !w.HasText("定位到对话") {
		t.Fatal("overview did not reveal tool input")
	}
	clickAccess(t, w, "搜索轨迹")
	w.Type("Go Test")
	w.Frame()
	w.Frame()
	if len(tr.matches) != 1 || tr.matches[0] != 4 {
		t.Fatal("filter failed", tr.query, tr.matches)
	}
	clickAccess(t, w, "事件 5 · 调用")
	w.Frame()
	clickAccess(t, w, "定位到对话")
	w.Frame()
	if a.tracePane != nil || a.selected != key || a.draft != "未发草稿" || a.completions.target.TurnID != "" {
		t.Fatal("failed to return to the matching turn")
	}
}

func TestSessionTracePagesAndRevocation(t *testing.T) {
	f := newFakeSource(t)
	key := f.rows[0].Key
	f.events[key] = traceFixture()[7:]
	s := &messageSearchSource{fakeSource: f, older: map[string][]engine.Event{key: traceFixture()[:7]}}
	a := New(s)
	w := ui.NewTester(a.View, 880, 660)
	w.Frame()
	if err := w.Click("轨迹"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if a.tracePane == nil || a.tracePane.before != 42 {
		t.Fatal("missing previous page")
	}
	clickAccess(t, w, "加载更早")
	w.Frame()
	if len(a.tracePane.rows) != 11 || a.tracePane.before != 0 || a.tracePane.rows[0].body != "开始会话" {
		t.Fatal("incorrect history order")
	}
	if err := w.Click("对话"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if a.tracePane != nil {
		t.Fatal("trace retained after returning to chat")
	}
	a.src = &revokedPageSearch{s}
	if err := w.Click("轨迹"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	clickAccess(t, w, "加载更早")
	w.Frame()
	if len(a.tracePane.rows) > 0 || !w.HasText("会话已删除或无权读取") {
		t.Fatal("retained revoked records")
	}
	a.openSession(f.rows[1].Key)
	if a.tracePane != nil {
		t.Fatal("old trace leaked across sessions")
	}
}

func TestSessionTraceDecodesQuestionReplies(t *testing.T) {
	const raw = `<send_user_message_question_reply>
[{"questionItemId":"[\"request_user_input_async\",\"call_example\",0]","question":"推荐用哪种方式？","answer":"先比较两种方案"}]
</send_user_message_question_reply>`
	for _, event := range []engine.Event{
		{Type: engine.TypeUser, Text: raw},
		{Type: engine.TypeUser, Parts: []engine.MessagePart{{Type: "text", Text: raw}}},
		{Type: engine.TypeUser, UserDisplay: &engine.PromptDisplay{Text: raw}},
	} {
		tr := sessionTrace{traceData: buildTrace("codex", []engine.Event{event}), query: "call_example"}
		tr.filter()
		if tr.rows[0].body != "> 推荐用哪种方式？\n\n先比较两种方案" || len(tr.matches) > 0 {
			t.Fatal("raw reply leaked into trace")
		}
	}
}
