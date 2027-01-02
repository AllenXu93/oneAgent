package view

import (
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

func TestInteractionStatus(t *testing.T) {
	for _, agent := range []string{"codex", "claude", "agy", "grok"} {
		s := model.Session{Engine: agent, Key: "current", Status: "in_progress", Active: true}
		old, last := &model.Turn{ID: "old"}, &model.Turn{ID: "new"}
		d := &model.Detail{Session: s, Turns: []*model.Turn{old, last}, Actions: []engine.PendingAction{
			{TurnID: last.ID, Action: engine.Action{Kind: "input"}}, {TurnID: last.ID, Action: engine.Action{Kind: "files"}},
		}}
		row := displaySession(s, d)
		if turnWait(d, old) != "" || turnWait(d, last) != "待审批" || d.Session.IncompleteReason != "" {
			t.Fatal(agent, row)
		}
		for choice, want := range map[string]bool{"待审批": true, "待回答": false, "运行中": false, "待处理": true, "仅活跃": true} {
			if sidebarStatusMatches(choice, row, time.Now()) != want {
				t.Fatal(agent, choice)
			}
		}
		d.Actions = d.Actions[:1]
		if turnWait(d, last) != "待回答" {
			t.Fatal(agent)
		}
		d.Actions = nil
		d.Session.IncompleteReason = store.ReasonApprovalRequired
		last.Blocks = []*model.Block{{Action: &engine.Action{ID: "x"}, ActionKind: engine.ActionResolved}}
		if turnWait(d, last) != "" {
			t.Fatal("resolved wait")
		}
		d.Session.Status = "completed"
		if waitLabel(d.Session) != "" {
			t.Fatal("stale wait")
		}
	}
}

func TestStepGroupLabels(t *testing.T) {
	g := &turnview.StepGroup{Tools: 3, Thinking: 1, Pending: 1}
	if got := stepGroupLabel(g, "待审批"); got != "待审批 · 3 个工具 · 1 段思考" {
		t.Fatal(got)
	}
	g.Pending = 0
	g.Kinds = map[string]int{"computer": 1, "shell": 2}
	if got := stepGroupLabel(g, ""); got != "1 次电脑操作 · 2 条命令" {
		t.Fatal(got)
	}
}

func TestWaitingActionReplacesRunningInSummaryAndSidebar(t *testing.T) {
	a := New(newFakeSource(t))
	s := model.Session{Key: "example", ManagedID: "managed", Engine: "agy", Status: "in_progress", Active: true}
	action := engine.Action{ID: "ask", Kind: "command"}
	steps := &turnview.StepGroup{Tools: 3, Thinking: 1, Pending: 1}
	notice := &model.Block{Kind: model.BlockNotice, Action: &action, ActionKind: engine.ActionRequested}
	last := &model.Turn{ID: "t", Key: "id:t", Blocks: []*model.Block{{Kind: turnview.BlockSteps, Steps: steps}, notice}}
	d := &model.Detail{Session: s, Turns: []*model.Turn{last}, Actions: []engine.PendingAction{{TurnID: last.ID, Action: action}}}
	a.detail = d
	window := ui.NewTester(func(c *ui.Context) {
		a.sessionStateMark(c, &s)
		a.turn(c, transcriptView{detail: d, md: &a.md}, last)
	}, 900, 640)
	window.Frame()
	if !window.HasText("待审批") || !window.HasText("待审批 · 3 个工具 · 1 段思考") || window.HasText("正在思考") {
		t.Fatal(window.Texts())
	}
	d.Actions = nil
	notice.ActionKind = engine.ActionResolved
	window.Frame()
	if window.HasText("待审批") || !window.HasText("正在执行 · 3 个工具 · 1 段思考") {
		t.Fatal(window.Texts())
	}
}
