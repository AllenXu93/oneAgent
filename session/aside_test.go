//go:build darwin || linux

package session

import "testing"

func TestAsideUsesConfiguredParentSettings(t *testing.T) {
	h := newHarness(t)
	for _, disabled := range []bool{false, true} {
		parent := Session{Engine: "claude", Status: StatusCompleted, NativeID: "parent",
			SessionSettings: SessionSettings{Effort: "high", SystemPrompt: "project", NoTools: disabled}}
		if err := createSession(h.manager.root, &parent); err != nil {
			t.Fatal(err)
		}
		aside := Aside{Engine: parent.Engine, NativeID: parent.NativeID, ManagedID: parent.ID, Model: "reported-alias"}
		got, err := h.manager.asideSettings(t.Context(), aside)
		if err != nil || got.Model != "" || got.Effort != "high" || got.SystemPrompt != "project" || got.NoTools != disabled || got.Labels[BTWParentLabel] != parent.NativeID {
			t.Fatalf("settings=%+v err=%v", got, err)
		}
		aside.NativeID = "different"
		if _, err := h.manager.asideSettings(t.Context(), aside); err == nil {
			t.Fatal("used another session's settings")
		}
	}
}
