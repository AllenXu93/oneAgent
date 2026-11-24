package view

import (
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/handoff"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

func TestHandoffSidebarTree(t *testing.T) {
	now := time.Now()
	origin := model.Session{Key: "c:codex:source", Machine: "mac", Engine: "codex", NativeID: "source",
		Title: "排查 TTFT 与 ssl.read 卡顿", CWD: "/repo/litellm", Workspace: "litellm", WorkspaceGroupID: "litellm",
		Started: now.Add(-2 * time.Hour), Updated: now}
	child := model.Session{Key: "m:review", Machine: "cloud", Engine: "agy", ManagedID: "review", NativeID: "agy-review",
		Title: "Codex 推测文档整理", CWD: "/cloud/litellm", Workspace: "litellm", WorkspaceGroupID: "litellm",
		Started: now.Add(-time.Hour), Updated: now.Add(-time.Minute), Remote: true}
	source := newFakeSource(t)
	source.rows = []model.Session{origin, child}
	app := New(source)
	ref := reviewRef(origin, origin.NativeID)
	app.reviews.tasks = []handoff.Task{{
		CurrentWorkspace: "litellm",
		Record:           handoff.Record{ID: "handoff", Workspace: "litellm", Source: ref, Request: handoff.Request{Machine: "cloud", Engine: "agy"}},
		Child:            &handoff.Child{ID: child.ManagedID},
	}}
	for _, mode := range []tree.Mode{tree.ByActivity, tree.ByWorkspace} {
		roots := tree.BuildWithWorkspaces(source.rows, mode, nil)
		groups, membership := app.reviewGroups()
		groupReviewRows(roots, groups, membership)
		if len(roots) != 1 || len(roots[0].Children) != 1 || roots[0].Count != 2 {
			t.Fatalf("mode %v: linked sessions should only appear beneath one task", mode)
		}
		task := roots[0].Children[0]
		if task.Task == nil || *task.Task != ref || task.Count != 2 || len(task.Children) != 2 ||
			task.Children[0].Session.Key != child.Key || task.Children[1].Session.Key != origin.Key ||
			task.Children[1].Depth != task.Depth+1 {
			t.Fatalf("mode %v: unexpected task and member rows: %+v", mode, task)
		}
	}

	view := ui.NewTester(app.View, 1200, 800)
	view.Frame()
	if err := view.Click(origin.Title); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if app.reviews.overview != ref || !view.HasText("任务总览") {
		t.Fatal("selecting the task must open its overview")
	}
	title, ok := view.Find(origin.Title)
	if !ok {
		t.Fatal("task title is missing")
	}
	view.ClickAt(title.X-14, title.Y+title.H/2)
	view.Frame()
	member, found := view.Find(child.Title)
	if (found && member.X < app.sidebarWidth) || app.reviews.overview != ref {
		t.Fatal("the chevron must fold the children without switching views")
	}
	view.ClickAt(title.X-14, title.Y+title.H/2)
	view.Frame()
	if err := view.Click(child.Title); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if app.selected != child.Key || app.reviews.overview != (store.Ref{}) || view.HasText("任务总览") {
		t.Fatal("selecting the child must open its own dialogue")
	}
}

func TestHandoffOverviewRendersSessionTurns(t *testing.T) {
	now := time.Now()
	origin := model.Session{Key: "codex-source", Engine: "codex", Machine: "mac", NativeID: "source"}
	child := model.Session{Key: "agy-child", Engine: "agy", Machine: "cloud", ManagedID: "review", Remote: true}
	f := newFakeSource(t)
	f.rows = []model.Session{origin, child}
	f.events[origin.Key] = []engine.Event{
		{Time: now, TurnID: "turn-1", Type: engine.TypeUser, Text: "看一下实现"},
		{Time: now, TurnID: "turn-1", Type: engine.TypeAssistant, Text: "## 实现结果\n\n**已完成**"},
	}
	f.events[child.Key] = []engine.Event{
		{Time: now, TurnID: "turn-1", Type: engine.TypeUser, Text: "复核实现"},
		{Time: now, TurnID: "turn-1", Type: engine.TypeAssistant, Text: "中间调试输出"},
		{Time: now, TurnID: "turn-1", Type: engine.TypeAssistant, Text: "## 复核结果\n\n**已验证**"},
	}
	app := New(f)
	app.openSession(origin.Key)
	ref := reviewRef(origin, origin.NativeID)
	app.reviews.overview = ref
	app.reviews.tasks = []handoff.Task{{
		Record: handoff.Record{
			ID: "handoff", Source: ref,
			Request:     handoff.Request{Engine: "agy", Machine: child.Machine, Instruction: "复核实现"},
			Requirement: "额外的交接元数据",
		},
		Child: &handoff.Child{ID: child.ManagedID},
	}}

	view := ui.NewTester(app.View, 1400, 900)
	view.Frame()
	lastY := float32(-1)
	for _, label := range []string{"Codex · mac", "看一下实现", "实现结果", "Agy · cloud", "复核实现", "复核结果"} {
		el, ok := view.Find(label)
		if !ok || el.Y <= lastY {
			t.Fatalf("expected %q in transcript order, after y=%v (found=%v, y=%v)", label, lastY, ok, el.Y)
		}
		lastY = el.Y
	}
	if view.HasText("**已验证**") || view.HasText("额外的交接元数据") || view.HasText("中间调试输出") {
		t.Fatal("overview exposed unformatted Markdown, handoff metadata or a folded step")
	}
	if err := view.Click("运行步骤"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if !view.HasText("中间调试输出") {
		t.Fatal("the overview must use the conversation's expandable trace")
	}
}
