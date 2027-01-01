package view

import (
	"context"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

type scheduleTestSource struct {
	*fakeSource
	request store.ScheduleRequest
}

func (s *scheduleTestSource) Schedules(_ context.Context, r store.ScheduleRequest) (out store.ScheduleReply, err error) {
	s.request = r
	when := time.Date(2028, 1, 2, 3, 4, 0, 0, time.UTC)
	rule := store.Schedule{ID: "a", Name: "定时检查", Machine: "laptop", Engine: "codex", Workspace: "demo", Repeat: "daily", Zone: "Asia/Shanghai", StartsAt: when, NextAt: &when, Prompt: "检查构建"}
	switch r.Action {
	case "list":
		out.Rules = []store.Schedule{rule}
	case "runs":
		out.Runs = []store.ScheduleRun{{State: "dispatched", ScheduledAt: when}}
	case "pause", "resume":
		rule.Paused = r.Action == "pause"
		out.Rule = rule
	case "create":
		out.Rule = *r.Rule
		out.Rule.ID = "b"
	}
	return out, nil
}
func TestSettingsScheduleControls(t *testing.T) {
	src := &scheduleTestSource{fakeSource: newFakeSource(t)}
	a := New(src)
	a.openSettings()
	w := ui.NewTester(a.View, 1120, 860)
	click := func(label string) {
		t.Helper()
		w.Frame()
		if err := w.Click(label); err != nil {
			t.Fatal(err)
		}
		w.Frame()
	}
	click("定时任务")
	if src.request.Action != "list" || !w.HasText("定时检查") {
		t.Fatalf("missing schedule: %+v", src.request)
	}
	click("暂停")
	if src.request.ID != "a" || src.request.Action != "pause" {
		t.Fatal(src.request)
	}
	click("恢复")
	click("运行记录")
	if src.request.Action != "runs" {
		t.Fatal(src.request)
	}
	click("删除")
	if src.request.Action == "delete" {
		t.Fatal("deleted without confirmation")
	}
	click("确认删除")
	if len(a.settings.schedules.rules) != 0 {
		t.Fatal("deleted task remains")
	}
	click("新建任务")
	p := &a.settings.schedules
	p.draft = &store.Schedule{Name: "日报", Machine: "dev", Engine: "pi", Workspace: "demo", Zone: "Asia/Shanghai", Prompt: "进度", Repeat: "weekly"}
	p.start = time.Now().AddDate(1, 0, 0).Format(scheduleLayout)
	click("保存任务")
	if src.request.Action != "create" || src.request.Rule == nil || src.request.Rule.Zone != "Asia/Shanghai" || p.draft != nil {
		t.Fatal(src.request, p.err)
	}
}
