//go:build darwin || linux

package session

import "testing"

func TestSetApprovalAndSnapshot(t *testing.T) {
	h := newHarness(t)
	s := Session{Engine: "codex", ResumedFrom: "native-id", NativeID: "native-id"}
	if err := createSession(h.state, &s); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"interactive", "bypass", "no-tools", "default"} {
		current, err := h.manager.Set(t.Context(), SetParams{ID: s.ID, Approval: mode})
		if err != nil {
			t.Fatal(err)
		}
		want := mode
		if mode == "default" {
			want = "native"
		}
		snap, err := h.manager.QueueSnapshot(s.ID)
		if err != nil || snap.Approval != want || current.ApprovalMode() != want {
			t.Fatal(snap, err)
		}
	}
	if _, err := update(h.state, s.ID, func(s *Session) error { s.Active = &ActiveTurn{ID: "target"}; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := h.manager.Set(t.Context(), SetParams{ID: s.ID, Approval: "bypass"}); err == nil {
		t.Fatal("changed active policy")
	}
	if snap, err := h.manager.QueueSnapshot(s.ID); err != nil || snap.Approval != "native" || snap.ActiveTurn != "target" {
		t.Fatal(snap, err)
	}
}
