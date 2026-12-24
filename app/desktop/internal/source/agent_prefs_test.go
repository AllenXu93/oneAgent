package source

import (
	"testing"

	"github.com/AllenXu93/oneAgent/config"
)

func TestLastReviewerPersistsIndependently(t *testing.T) {
	db := testState(t)
	s := &Sessions{state: db}
	want := Reviewer{Engine: "agy", Model: "gemini-4-neon-high", Effort: "high"}
	if err := s.SetLastReviewer(want); err != nil {
		t.Fatal(err)
	}
	next := &Sessions{state: db, prefs: savedPrefs(t, db)}
	if next.LastReviewer() != want || next.AgentDefaults("", "agy") != (AgentDefaults{}) {
		t.Fatal("reviewer did not persist independently")
	}
}

func TestAgentDefaultsPersistAndNormalizeLocalMachine(t *testing.T) {
	db := testState(t)
	s := &Sessions{state: db, cfg: config.Config{Machine: "mac"}}
	local := AgentDefaults{Model: "m1", Effort: "high", ServiceTier: "priority"}
	remote := AgentDefaults{Model: "m2", Effort: "low", ServiceTier: "default"}
	if err := s.SetAgentDefaults("mac", "codex", local); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentDefaults("cloud", "codex", remote); err != nil {
		t.Fatal(err)
	}
	restored := &Sessions{state: db, cfg: s.cfg, prefs: savedPrefs(t, db)}
	if restored.AgentDefaults("", "codex") != local || restored.AgentDefaults("cloud", "codex") != remote || restored.AgentDefaults("", "claude") != (AgentDefaults{}) {
		t.Fatal("preferences did not retain machine/agent scope")
	}
	if err := restored.SetAgentDefaults("", "codex", AgentDefaults{}); err != nil {
		t.Fatal(err)
	}
	if again := (&Sessions{state: db, cfg: s.cfg, prefs: savedPrefs(t, db)}).AgentDefaults("mac", "codex"); again != (AgentDefaults{}) {
		t.Fatal("reset was not persisted")
	}
	restored.state = failedState{db}
	if err := restored.SetAgentDefaults("cloud", "codex", local); err == nil {
		t.Fatal("expected save error")
	}
	if restored.AgentDefaults("cloud", "codex") != remote {
		t.Fatal("failed save changed live preferences")
	}
}

func TestSessionSpeedPersistsAndMigrates(t *testing.T) {
	db := testState(t)
	s := &Sessions{state: db, cfg: config.Config{Machine: "mac"}}
	if err := s.SetSessionSpeed("c:codex:thr-1", "priority"); err != nil {
		t.Fatal(err)
	}
	restored := &Sessions{state: db, cfg: s.cfg, prefs: savedPrefs(t, db)}
	if got := restored.SessionSpeed("c:codex:thr-1"); got != "priority" {
		t.Fatalf("restored speed = %q, want priority", got)
	}
	restored.migratePrefs("m-1", "c:codex:thr-1")
	again := &Sessions{state: db, cfg: s.cfg, prefs: savedPrefs(t, db)}
	if got := again.SessionSpeed("m-1"); got != "priority" {
		t.Fatalf("migrated speed = %q, want priority", got)
	}
	if got := again.SessionSpeed("c:codex:thr-1"); got != "" {
		t.Fatalf("old alias still kept speed = %q", got)
	}
	if err := again.SetSessionSpeed("m-1", ""); err != nil {
		t.Fatal(err)
	}
	if cleared := (&Sessions{state: db, cfg: s.cfg, prefs: savedPrefs(t, db)}).SessionSpeed("m-1"); cleared != "" {
		t.Fatalf("cleared speed = %q", cleared)
	}
}
