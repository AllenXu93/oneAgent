package source

import (
	"testing"

	"github.com/AllenXu93/oneAgent/config"
)

func TestAgentDefaultsPersistAndNormalizeLocalMachine(t *testing.T) {
	db := testState(t)
	s := &Sessions{state: db, cfg: config.Config{Machine: "mac"}}
	local := AgentDefaults{Model: "m1", Effort: "high"}
	remote := AgentDefaults{Model: "m2", Effort: "low"}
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
