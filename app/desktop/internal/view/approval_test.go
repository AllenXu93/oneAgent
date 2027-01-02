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
	click("修改权限")
	click("Full · 跳过审批")
	click("取消")
	click("修改权限")
	click("Full · 跳过审批")
	if len(src.sent) != 0 {
		t.Fatal("grant before confirmation")
	}
	click("确认开启 Full")
	if len(src.sent) != 1 || src.sent[0].Key != s.Key || src.sent[0].Change.ManagedID != "managed" || src.sent[0].Change.Expected != "native" || src.sent[0].Change.Mode != "bypass" || a.approvalMode != "bypass" {
		t.Fatal(src.sent, a.approvalMode)
	}
	click("修改权限")
	click("交互审批")
	if len(src.sent) != 2 || src.sent[1].Change.Expected != "bypass" || a.approvalMode != "interactive" {
		t.Fatal(src.sent)
	}
}
