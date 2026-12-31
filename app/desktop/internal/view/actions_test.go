package view

import (
	"context"
	"errors"
	"slices"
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
