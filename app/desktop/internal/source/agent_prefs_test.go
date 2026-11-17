package source

import (
	"os"
	"testing"

	"github.com/AllenXu93/oneAgent/config"
)

func TestAgentDefaultsPersistAndNormalizeLocalMachine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	s := &Sessions{cfg: config.Config{Machine: "mac"}}
	local := AgentDefaults{Model: "m1", Effort: "high"}
	remote := AgentDefaults{Model: "m2", Effort: "low"}
	if err := s.SetAgentDefaults("mac", "codex", local); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentDefaults("cloud", "codex", remote); err != nil {
		t.Fatal(err)
	}
	restored := &Sessions{cfg: s.cfg, prefs: loadPrefs()}
	if restored.AgentDefaults("", "codex") != local || restored.AgentDefaults("cloud", "codex") != remote || restored.AgentDefaults("", "claude") != (AgentDefaults{}) {
		t.Fatal("preferences did not retain machine/agent scope")
	}
	if err := restored.SetAgentDefaults("", "codex", AgentDefaults{}); err != nil {
		t.Fatal(err)
	}
	if again := (&Sessions{cfg: s.cfg, prefs: loadPrefs()}).AgentDefaults("mac", "codex"); again != (AgentDefaults{}) {
		t.Fatal("reset was not persisted")
	}
	path, _ := prefsPath()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := restored.SetAgentDefaults("cloud", "codex", local); err == nil {
		t.Fatal("expected save error")
	}
	if restored.AgentDefaults("cloud", "codex") != remote {
		t.Fatal("failed save changed live preferences")
	}
}
