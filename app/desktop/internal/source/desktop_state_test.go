package source

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func testState(t *testing.T) *local.Store {
	t.Helper()
	db, err := local.Open(t.TempDir(), "mac")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func savedPrefs(t *testing.T, db desktopStore) uiPrefs {
	t.Helper()
	p, err := loadPrefs(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

type failedState struct{ desktopStore }

func (failedState) SaveDesktopState(context.Context, store.DesktopUpdate) error {
	return errors.New("write failed")
}

func legacyFile(t *testing.T, data string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("AppData", dir)
	config, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config, "oneagent", "desktop.json")
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLegacyDesktopMigration(t *testing.T) {
	db := testState(t)
	const data = `{
		"pinned":{"m:a":true},"followed":{"m:a":true},
		"titles":{"m:a":"本地标题"},"archived":{"m:a":true},
		"read_at":{"m:a":"2026-01-01T01:02:03Z"},"initialized":true,
		"unread_completions":[{"session":"a","turn_id":"turn-1"},{"session":"a","turn_id":"turn-2"}],
		"paper_marks":{"Places":{"a":{"Message":"位置"}},"Highlights":{"a":[{"Text":"高亮"}]},"Bookmarks":{"a":[{"Note":"书签"}]}},
		"theme":"paper","bubble":"gray","header_autohide":true,"notifications":false,
		"usage_aliases":{"unknown":"known"},"engines":[{"ID":"codex"}],
		"agent_defaults":{"mac\u0000codex":{"model":"m1","effort":"high"}}
	}`
	path := legacyFile(t, data)
	ctx := t.Context()
	if err := importPrefs(ctx, failedState{db}); err == nil {
		t.Fatal("ignored failed transaction")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != data {
		t.Fatal("lost source before commit")
	}
	if err := importPrefs(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("legacy file remains")
	}
	s := &Sessions{state: db, prefs: savedPrefs(t, db)}
	s.migratePrefs("a", "m:a")
	p := savedPrefs(t, db)
	if !p.Initialized || !p.Pinned["a"].Value || !p.Followed["a"].Value || p.Titles["a"] != "本地标题" || !p.Archived["a"] || p.ReadAt["a"].IsZero() {
		t.Fatalf("session state: %+v", p)
	}
	if len(p.UnreadCompletions) != 2 || p.UnreadCompletions[1].TurnID != "turn-2" || p.Paper.Places["a"].Message != "位置" || p.Paper.Bookmarks["a"][0].Note != "书签" || p.Paper.Highlights["a"][0].Text != "高亮" {
		t.Fatal("missing unread turns or paper marks")
	}
	if p.Theme != "paper" || p.Bubble != "gray" || !p.HeaderAutoHide || p.Notifications == nil || *p.Notifications || p.UsageAliases["unknown"] != "known" || p.Engines[0].ID != "codex" || p.AgentDefaults["mac\x00codex"].Model != "m1" {
		t.Fatalf("missing device settings: %+v", p)
	}
	if err := s.SetUnreadCompletions(nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPinned(ctx, "a", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("a write recreated desktop.json")
	}
	// Simulate a crash between the commit and removal.
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if err := importPrefs(ctx, db); err != nil {
		t.Fatal(err)
	}
	p = savedPrefs(t, db)
	if len(p.UnreadCompletions) != 0 || p.Pinned["m:a"].Value || p.Pinned["a"].Value {
		t.Fatal("reimport resurrected data")
	}
}

func TestInvalidDesktopMigrationPreservesFile(t *testing.T) {
	db := testState(t)
	path := legacyFile(t, `{"theme":"dark","read_at":`)
	if importPrefs(t.Context(), db) == nil {
		t.Fatal("malformed file accepted")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if got := savedPrefs(t, db); got.Theme != "" {
		t.Fatal("partial import")
	}
}

func TestDesktopIndependentWindows(t *testing.T) {
	db := testState(t)
	a, b := &Sessions{state: db}, &Sessions{state: db}
	ctx := t.Context()
	now := time.Now().UTC()
	if err := a.MarkRead(ctx, map[string]time.Time{"a": now}); err != nil {
		t.Fatal(err)
	}
	if err := b.MarkRead(ctx, map[string]time.Time{"a": now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := a.SetUnreadCompletions([]TurnCompletion{{Session: "a", TurnID: "1"}}); err != nil {
		t.Fatal(err)
	}
	if err := b.SetUnreadCompletions([]TurnCompletion{{Session: "a", TurnID: "2"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.SetUnreadCompletions(nil); err != nil {
		t.Fatal(err)
	}
	if err := b.SetTheme(ctx, "dark"); err != nil {
		t.Fatal(err)
	}
	p := savedPrefs(t, db)
	if !p.ReadAt["a"].Equal(now) || p.Theme != "dark" || len(p.UnreadCompletions) != 1 || p.UnreadCompletions[0].TurnID != "2" {
		t.Fatalf("lost changes: %+v", p)
	}
}

func TestConcurrentDesktopImport(t *testing.T) {
	db := testState(t)
	path := legacyFile(t, `{"theme":"paper","read_at":{"session":"2026-10-01T00:00:00Z"},"unread_completions":[{"session":"session","turn_id":"turn"}]}`)
	results := make(chan error, 8)
	for range cap(results) {
		go func() { results <- importPrefs(t.Context(), db) }()
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("file left behind")
	}
	p := savedPrefs(t, db)
	if p.Theme != "paper" || len(p.ReadAt) != 1 || len(p.UnreadCompletions) != 1 {
		t.Fatal("concurrent import changed data")
	}
}

func TestLegacyFollowIsPinnedUntilExplicitUnpin(t *testing.T) {
	db := testState(t)
	s := &Sessions{state: db}
	old := store.SessionFlag{Value: true, At: time.Now().UnixMilli() + 500}
	if err := s.saveOne("followed", "a", old); err != nil {
		t.Fatal(err)
	}
	s.prefs = savedPrefs(t, db)
	row := model.Session{Key: "a"}
	s.applyPrefs(&row)
	if !row.Pinned {
		t.Fatal("legacy follow hidden")
	}
	for _, pinned := range []bool{false, true, false} {
		if err := s.SetPinned(t.Context(), row.Key, pinned); err != nil {
			t.Fatal(err)
		}
		s.prefs = savedPrefs(t, db)
		s.applyPrefs(&row)
		pin, follow := s.prefs.Pinned[row.Key], s.prefs.Followed[row.Key]
		if row.Pinned != pinned || follow.Value || pin.At <= old.At || pin.At != follow.At {
			t.Fatalf("pin=%+v follow=%+v shown=%v", pin, follow, row.Pinned)
		}
		old = pin
	}
}

func TestDesktopFailedWriteDoesNotChangeCache(t *testing.T) {
	s := &Sessions{state: failedState{testState(t)}}
	if s.SetUnreadCompletions([]TurnCompletion{{Session: "s", TurnID: "t"}}) == nil || len(s.UnreadCompletions()) != 0 {
		t.Fatal("uncommitted unread turn")
	}
	if s.SetPinned(t.Context(), "s", true) == nil || s.prefs.Pinned["s"].Value {
		t.Fatal("uncommitted pin")
	}
	if s.SetNotificationsEnabled(false) == nil || !s.NotificationsEnabled() {
		t.Fatal("uncommitted notifications")
	}
}

func TestAgentIslandPreference(t *testing.T) {
	db := testState(t)
	s := &Sessions{state: db, prefs: savedPrefs(t, db)}
	if s.AgentIsland() {
		t.Fatal("floating window enabled without consent")
	}
	if err := s.SetAgentIsland(true); err != nil {
		t.Fatal(err)
	}
	if !savedPrefs(t, db).AgentIsland {
		t.Fatal("missing island preference after reload")
	}
	s.state = failedState{db}
	if err := s.SetAgentIsland(false); err == nil || !s.AgentIsland() {
		t.Fatal("failed save changed island preference")
	}
}

func TestDisplayPreferencesPersistByGroup(t *testing.T) {
	db := testState(t)
	first := &Sessions{state: db, prefs: savedPrefs(t, db)}
	second := &Sessions{state: db, prefs: savedPrefs(t, db)}
	p := first.DisplayPreferences()
	if p != (DisplayPreferences{}) {
		t.Fatal("unexpected defaults")
	}
	p.Appearance = ChatAppearance{FontSize: 16, LineHeight: 1.7, Width: "wide", CodeSize: 14, Monospace: true, ToolboxCollapsed: true}
	p.Behavior.PreferSteer = true
	p.Behavior.PromptSuggestions = true
	p.IslandPrivacy = true
	if err := first.SetDisplayPreferences(p); err != nil {
		t.Fatal(err)
	}
	other := second.DisplayPreferences()
	other.Workspace.ShowEmpty = true
	other.Workspace.HideSubagents = true
	other.Workspace.UnreadPanel = "closed"
	if err := second.SetDisplayPreferences(other); err != nil {
		t.Fatal(err)
	}
	want := p
	want.Workspace = other.Workspace
	if got := savedPrefs(t, db).Display; got != want {
		t.Fatalf("settings overwritten: %+v", got)
	}
	first.state = failedState{db}
	if err := first.SetDisplayPreferences(DisplayPreferences{}); err == nil || first.DisplayPreferences() != p {
		t.Fatal("failed write changed cache")
	}
}

func TestWorkspaceDefaultsIsolation(t *testing.T) {
	db := testState(t)
	s := &Sessions{state: db}
	want := WorkspaceDefaults{Engine: "codex", Model: "model-a", Effort: "high"}
	if err := s.SetWorkspaceDefaults("id-1", want); err != nil {
		t.Fatal(err)
	}
	restored := &Sessions{state: db, prefs: savedPrefs(t, db)}
	if restored.WorkspaceDefaults("id-1") != want || restored.WorkspaceDefaults("id-2") != (WorkspaceDefaults{}) || restored.AgentDefaults("", "codex") != (AgentDefaults{}) {
		t.Fatal("wrong workspace or global defaults after reload")
	}
	restored.state = failedState{db}
	if err := restored.SetWorkspaceDefaults("id-1", WorkspaceDefaults{}); err == nil || restored.WorkspaceDefaults("id-1") != want {
		t.Fatal("failed reset changed cache")
	}
	if err := s.SetWorkspaceDefaults("id-1", WorkspaceDefaults{}); err != nil {
		t.Fatal(err)
	}
	if len(savedPrefs(t, db).WorkspaceDefaults) != 0 {
		t.Fatal("reset persisted stale values")
	}
}
