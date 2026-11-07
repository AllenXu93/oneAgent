package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
)

func TestBinPathsReachTheEngine(t *testing.T) {
	t.Cleanup(func() { engine.SetBinOverrides(nil) })
	t.Setenv("ONEAGENT_BIN_CLAUDE", "")
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[bin]\nclaude = \"/opt/claude/bin/claude\"\npi = \"~/bin/pi\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bin["claude"] != "/opt/claude/bin/claude" {
		t.Fatalf("cfg.Bin = %+v", cfg.Bin)
	}
	if got := engine.ConfiguredBin("claude"); got != "/opt/claude/bin/claude" {
		t.Fatalf("engine claude bin = %q", got)
	}
	home, _ := os.UserHomeDir()
	if got := engine.ConfiguredBin("pi"); got != filepath.Join(home, "bin", "pi") {
		t.Fatalf("engine pi bin = %q", got)
	}
}

func TestEnvironmentOverridesBinFile(t *testing.T) {
	t.Cleanup(func() { engine.SetBinOverrides(nil) })
	t.Setenv("ONEAGENT_BIN_CLAUDE", "/from/env")
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[bin]\nclaude = \"/from/file\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	if got := engine.ConfiguredBin("claude"); got != "/from/env" {
		t.Fatalf("engine bin = %q", got)
	}
}

func TestSessionDirsAreFoundByName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "config.toml")
	content := "[collect]\nclaude_dir = \"~/c\"\nnewcli_dir = \"/n\"\nexclude_dirs = [\"~/private\"]\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.SessionRoot("claude", "/default"); got != filepath.Join(home, "c") {
		t.Fatalf("claude root = %q", got)
	}
	if got := cfg.SessionRoot("newcli", "/default"); got != "/n" {
		t.Fatalf("newcli root = %q", got)
	}
	if got := cfg.SessionRoot("codex", "~/d"); got != filepath.Join(home, "d") {
		t.Fatalf("fallback root = %q", got)
	}
	if !cfg.Excluded(filepath.Join(home, "private", "x")) {
		t.Fatal("exclude_dirs must still apply")
	}
}

func TestSessionDirMustBeAString(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[collect]\nclaude_dir = 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "claude_dir") {
		t.Fatalf("err = %v", err)
	}
}

func TestMissingDefaultFileMeansDefaults(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Machine == "" || len(cfg.Collect.Dirs) != 0 {
		t.Fatalf("cfg = %+v", cfg)
	}
}
