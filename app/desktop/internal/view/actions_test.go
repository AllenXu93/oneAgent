package view

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/egoist/mygo/ui"
)

type actionSource struct {
	*fakeSource
	sent []daemonapi.FleetActionReply
	err  error
}

func (s *actionSource) ReplyAgentAction(_ context.Context, r daemonapi.FleetActionReply) error {
	s.sent = append(s.sent, r)
	return s.err
}

func TestInteractionCardAnswersOriginalTurn(t *testing.T) {
	src := &actionSource{fakeSource: newFakeSource(t)}
	a := New(src)
	a.detail.Session.ManagedID = "managed"
	a.detail.Session.Status = "in_progress"
	a.detail.Actions = []engine.PendingAction{{TurnID: "turn", Action: engine.Action{
		ID: "request", Kind: "input", Questions: []engine.ActionQuestion{
			{ID: "q", Header: "主题", Question: "选择颜色", MultiSelect: true, IsOther: true, Options: []engine.ActionOption{{Label: "蓝色"}, {Label: "紫色"}}},
			{ID: "note", Question: "补充说明", Prefill: "第一行\n第二行"},
		},
	}}}
	window := ui.NewTester(a.agentActions, 700, 1000)
	click := func(label string) {
		t.Helper()
		if err := window.Click(label); err != nil {
			t.Fatalf("%v: %+v", err, window.Texts())
		}
		window.Frame()
	}
	click("蓝色")
	click("紫色")
	click("提交回答")
	if len(src.sent) != 1 {
		t.Fatalf("submitted %+v", src.sent)
	}
	got := src.sent[0]
	if got.Key != a.detail.Session.Key || got.TurnID != "turn" || got.ActionID != "request" || !slices.Equal(got.Answer.Choices["q"], []string{"蓝色", "紫色"}) || got.Answer.Answers["note"] != "第一行\n第二行" {
		t.Fatal(got)
	}
	a.detail.Actions = nil
	window.Frame()
	if len(a.actionForms) != 0 || window.HasText("提交回答") {
		t.Fatal("resolved request still shown")
	}
}

func TestInteractionApprovalRetry(t *testing.T) {
	src := &actionSource{fakeSource: newFakeSource(t), err: errors.New("暂时离线")}
	a := New(src)
	a.detail.Session.ManagedID = "managed"
	a.detail.Session.Status = "in_progress"
	a.detail.Actions = []engine.PendingAction{{TurnID: "t", Action: engine.Action{ID: "r", Kind: "command", Command: "echo hello", Decisions: []string{"accept", "decline"}}}}
	window := ui.NewTester(a.agentActions, 480, 720)
	if window.HasText("停止本轮") || !window.HasText("echo hello") {
		t.Fatal(window.Texts())
	}
	if err := window.Click("拒绝"); err != nil {
		t.Fatal(err)
	}
	window.Frame()
	if !window.HasText("暂时离线") {
		t.Fatal(window.Texts())
	}
	src.err = nil
	if err := window.Click("允许一次"); err != nil {
		t.Fatal(err)
	}
	if len(src.sent) != 2 || src.sent[0].Answer.Decision != "decline" || src.sent[1].Answer.Decision != "accept" {
		t.Fatal(src.sent)
	}
	a.detail.Session.Status = "completed"
	window.Frame()
	if window.HasText("允许一次") {
		t.Fatal("stale approval")
	}
}

func TestInteractionFileApprovalCollapsesLongWrite(t *testing.T) {
	src := &actionSource{fakeSource: newFakeSource(t)}
	a := New(src)
	a.detail.Session.ManagedID = "managed"
	a.detail.Session.Status = "in_progress"
	const path = "/repo/site/article.md"
	body := strings.Repeat("正文\n", 2500) + "最后一行"
	raw, _ := json.Marshal(map[string]any{"Content": body, "Path": path, "Overwrite": true})
	input, _ := json.Marshal(engine.Action{ID: "write", Kind: "files", Reason: "File site/article.md", Command: path + "\n" + string(raw), Decisions: []string{"accept", "decline"}})
	a.detail.Actions = engine.PendingActions([]engine.Event{{TurnID: "t", Type: engine.TypeNotice, Kind: engine.ActionRequested, CallID: "write", Input: input}})
	w := ui.NewTester(a.agentActions, 470, 610)
	w.Frame()
	if !w.HasText("允许覆盖文件？") || !w.HasText(path) || !w.HasText("允许一次") || !w.HasText("拒绝") || !w.HasText("查看完整内容") || w.HasText(body) {
		t.Fatalf("missing compact write card: %.250s", strings.Join(w.Texts(), ","))
	}
	if err := w.Click("查看完整内容"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if !w.HasText(body) || !w.HasText("收起内容") || len(src.sent) != 0 {
		t.Fatal("preview must show decoded text without confirming")
	}
	if err := w.Click("收起内容"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if w.HasText(body) {
		t.Fatal("write remained open")
	}
	if err := w.Click("拒绝"); err != nil {
		t.Fatal(err)
	}
	if len(src.sent) != 1 || src.sent[0].ActionID != "write" || src.sent[0].Answer.Decision != "decline" {
		t.Fatal(src.sent)
	}
}
