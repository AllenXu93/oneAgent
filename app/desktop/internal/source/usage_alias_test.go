package source

import (
	"context"
	"testing"

	"github.com/AllenXu93/oneAgent/config"
)

// A model mapping survives a restart, is handed out as a copy, and can be
// removed again.
func TestUsageAliasesPersistAndRemove(t *testing.T) {
	db := testState(t)
	ctx := context.Background()
	s := &Sessions{state: db, cfg: config.Config{Machine: "mac"}}
	if err := s.SetUsageAlias(ctx, "boss/bdx-chat", "deepseek-v4-flash"); err != nil {
		t.Fatal(err)
	}
	restored := &Sessions{state: db, cfg: s.cfg, prefs: savedPrefs(t, db)}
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
	if again := (&Sessions{state: db, cfg: s.cfg, prefs: savedPrefs(t, db)}).UsageAliases(ctx); len(again) != 0 {
		t.Fatalf("removed alias persisted: %v", again)
	}
	if err := restored.SetUsageAlias(ctx, "  ", "x"); err != nil {
		t.Fatalf("blank id: %v", err)
	}

	// A save that fails leaves the live map as the database has it.
	restored.state = failedState{db}
	if err := restored.SetUsageAlias(ctx, "boss/bdx-chat", "gpt-5.5"); err == nil {
		t.Fatal("expected save error")
	}
	if _, ok := restored.UsageAliases(ctx)["boss/bdx-chat"]; ok {
		t.Fatal("failed save changed live preferences")
	}
}
