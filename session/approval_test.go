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

func TestStoppedApprovalBoundToOriginalConversation(t *testing.T) {
	s := Session{Engine: "codex", CWD: "/repo", NativeID: "original", Status: StatusCancelled, Binary: "/bin/original"}
	original := RunParams{Engine: "codex", CWD: "/repo", Resume: "original", Settings: SessionSettings{Model: "selected"}}
	for _, mode := range []string{"no-tools", "interactive", "default", "bypass"} {
		if err := s.SessionSettings.SetApproval(s.Engine, mode); err != nil {
			t.Fatal(err)
		}
		p := original
		if err := s.restoreApproval(&p); err != nil {
			t.Fatal(err)
		}
		if p.Settings.Model != "selected" || p.Settings.UnsafeBypass != (mode == "bypass") || p.Settings.Interactive != (mode == "interactive") || p.Settings.NoTools != (mode == "no-tools") {
			t.Fatal(mode, p)
		}
		if mode == "bypass" && p.Bin != s.Binary {
			t.Fatal("changed executable")
		}
	}
	for _, change := range []func(*RunParams){
		func(p *RunParams) { p.Resume = "other" },
		func(p *RunParams) { p.Engine = "claude" },
		func(p *RunParams) { p.Fork = true },
		func(p *RunParams) { p.CWD = "/other" },
		func(p *RunParams) { p.Worktree = "another" },
	} {
		p := original
		change(&p)
		if err := s.restoreApproval(&p); err == nil || p.Settings.UnsafeBypass {
			t.Fatal("inherited grant across targets", p)
		}
	}
}

func TestStoppedApprovalRetainsDefaultOrigin(t *testing.T) {
	for _, origin := range []string{"", "original"} {
		s := Session{Engine: "codex", CWD: "/repo", NativeID: "original", Status: StatusCancelled, ResumedFrom: origin}
		want := s.ApprovalMode()
		for range 2 {
			p := RunParams{Engine: s.Engine, CWD: s.CWD, Resume: s.NativeID}
			if err := s.restoreApproval(&p); err != nil {
				t.Fatal(err)
			}
			s.SessionSettings, s.ResumedFrom = p.Settings, p.Resume
			if s.ApprovalMode() != want {
				t.Fatalf("after restart %s became %s", want, s.ApprovalMode())
			}
		}
	}
}

func TestAdoptedACPApprovalMode(t *testing.T) {
	for _, name := range []string{"agy", "grok"} {
		s := Session{Engine: name, NativeID: "original", ResumedFrom: "original"}
		if s.ApprovalMode() != "native" {
			t.Fatalf("%s: %s", name, s.ApprovalMode())
		}
		for _, mode := range []string{"interactive", "bypass", "default"} {
			if err := s.SessionSettings.SetApproval(name, mode); err != nil {
				t.Fatal(err)
			}
			want := mode
			if mode == "default" {
				want = "native"
			}
			if s.ApprovalMode() != want {
				t.Fatalf("%s: got %s, want %s", name, s.ApprovalMode(), want)
			}
		}
		s.ManagedDefaults = true
		if s.ApprovalMode() != "default" {
			t.Fatal("managed defaults changed")
		}
	}
}
