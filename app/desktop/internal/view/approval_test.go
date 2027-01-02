package view

import (
	"context"
	"testing"

	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/egoist/mygo/ui"
)

type approvalRecorder struct {
	*fakeSource
	sent []daemonapi.FleetApproval
}

func (s *approvalRecorder) SetApproval(_ context.Context, p daemonapi.FleetApproval) (string, error) {
	s.sent = append(s.sent, p)
	return p.Change.Mode, nil
}

func TestSessionApprovalRequiresLocalConfirmation(t *testing.T) {
	src := &approvalRecorder{fakeSource: newFakeSource(t)}
	a := New(src)
	s := a.detail.Session
	s.ManagedID = "managed"
	s.Active = false
	s.Remote = false
	a.approvalKey, a.approvalManaged, a.approvalMode = s.Key, s.ManagedID, "native"
	a.approvalOptions = []string{"default", "interactive", "bypass"}
	w := ui.NewTester(func(c *ui.Context) { ui.Column(c).Children(func() { a.sessionApproval(c, s) }) }, 650, 350)
	click := func(label string) {
		t.Helper()
		if err := w.Click(label); err != nil {
			t.Fatalf("%v: %v", err, w.Texts())
		}
		w.Frame()
	}
	click("原生权限")
	click("Full · 跳过审批")
	click("取消")
	click("原生权限")
	click("Full · 跳过审批")
	if len(src.sent) != 0 {
		t.Fatal("grant before confirmation")
	}
	click("确认开启 Full")
	if len(src.sent) != 1 || src.sent[0].Key != s.Key || src.sent[0].Change.ManagedID != "managed" || src.sent[0].Change.Expected != "native" || src.sent[0].Change.Mode != "bypass" || a.approvalMode != "bypass" {
		t.Fatal(src.sent, a.approvalMode)
	}
	click("Full access")
	click("交互审批")
	if len(src.sent) != 2 || src.sent[1].Change.Expected != "bypass" || a.approvalMode != "interactive" {
		t.Fatal(src.sent)
	}
}

func TestComposerPermissionAndHandoff(t *testing.T) {
	for _, width := range []int{760, 1120, 1512} {
		src := &approvalRecorder{fakeSource: layoutFakeSource(t)}
		src.rows = src.rows[:1]
		src.rows[0].ManagedID = "managed"
		src.rows[0].Active, src.rows[0].Status = false, "completed"
		a := New(src)
		a.sidebarWidth = testSidebarWidth
		a.approvalMode, a.approvalKey, a.approvalManaged = "native", a.selected, "managed"
		a.approvalOptions = []string{"default", "interactive", "bypass"}
		a.draft = "* 保留草稿"
		w := ui.NewTester(a.View, width, 640)
		w.Frame()
		for _, label := range []string{"Markdown 格式", "对话操作", "修改权限"} {
			if _, ok := w.Access(label); ok {
				t.Errorf("obsolete control %s", label)
			}
		}
		plus, p := w.Access("添加附件")
		policy, q := w.Access("原生权限")
		handoff, h := w.Access("交接")
		if !p || !q || !h || policy.Bounds.Y < 320 || plus.Bounds.X+plus.Bounds.W > policy.Bounds.X || policy.Bounds.X+policy.Bounds.W > handoff.Bounds.X {
			t.Fatalf("width %d: plus=%+v policy=%+v handoff=%+v", width, plus.Bounds, policy.Bounds, handoff.Bounds)
		}
		clickAccess(t, w, "原生权限")
		if !w.HasText("Full · 跳过审批") {
			t.Fatalf("missing local options: %v selected=%s status=%s managed=%s active=%v open=%v", width, a.selected, a.detail.Session.Status, a.detail.Session.ManagedID, a.detail.Session.Active, a.pickOpen)
		}
		clickAccess(t, w, "交互审批")
		if a.approvalMode != "interactive" || a.draft != "* 保留草稿" {
			t.Fatal(a.approvalMode, a.draft)
		}
		clickAccess(t, w, "交接")
		if !w.HasText("交接任务") || !w.HasText("发到其他工作区") {
			t.Fatal("handoff unavailable")
		}
	}
}

func TestNewChatComposerApproval(t *testing.T) {
	a := New(newFakeSource(t))
	a.openNewChat(t.TempDir())
	w := ui.NewTester(a.View, 1050, 720)
	w.Frame()
	clickAccess(t, w, "默认权限")
	clickAccess(t, w, "交互审批")
	if !a.newChat.Interactive {
		t.Fatal("interactive not selected")
	}
	clickAccess(t, w, "交互审批")
	clickAccess(t, w, "默认权限")
	if a.newChat.Interactive {
		t.Fatal("default not restored")
	}
}
