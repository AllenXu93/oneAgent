package source

import (
	"context"
	"os"
	"testing"

	"github.com/AllenXu93/oneAgent/config"
)

// A model mapping survives a restart, is handed out as a copy, and can be
// removed again.
func TestUsageAliasesPersistAndRemove(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx := context.Background()
	s := &Sessions{cfg: config.Config{Machine: "mac"}}
	if err := s.SetUsageAlias(ctx, "boss/bdx-chat", "deepseek-v4-flash"); err != nil {
		t.Fatal(err)
	}
	restored := &Sessions{cfg: s.cfg, prefs: loadPrefs()}
	got := restored.UsageAliases(ctx)
	if got["boss/bdx-chat"] != "deepseek-v4-flash" {
		t.Fatalf("aliases = %v", got)
	}
	// The copy is the caller's: changing it must not touch the live map.
	got["boss/bdx-chat"] = "claude-opus-4.5"
	if again := restored.UsageAliases(ctx); again["boss/bdx-chat"] != "deepseek-v4-flash" {
		t.Fatalf("preferences leaked through the copy: %v", again)
	}
	if err := restored.SetUsageAlias(ctx, "boss/bdx-chat", ""); err != nil {
		t.Fatal(err)
	}
	if again := (&Sessions{cfg: s.cfg, prefs: loadPrefs()}).UsageAliases(ctx); len(again) != 0 {
		t.Fatalf("removed alias persisted: %v", again)
	}
	if err := restored.SetUsageAlias(ctx, "  ", "x"); err != nil {
		t.Fatalf("blank id: %v", err)
	}

	// A save that fails leaves the live map as the file has it.
	path, err := prefsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = restored.SetUsageAlias(ctx, "boss/bdx-chat", "gpt-5.5"); err == nil {
		t.Fatal("expected save error")
	}
	if _, ok := restored.UsageAliases(ctx)["boss/bdx-chat"]; ok {
		t.Fatal("failed save changed live preferences")
	}
}
