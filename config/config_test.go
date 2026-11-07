package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBinTableIsRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[bin]\nclaude = \"/opt/claude/bin/claude\"\npi = \"~/bin/pi\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bin["claude"] != "/opt/claude/bin/claude" || cfg.Bin["pi"] != "~/bin/pi" {
		t.Fatalf("cfg.Bin = %+v", cfg.Bin)
	}
}

// A relative [bin] value would depend on the process's working directory.
func TestBinTableRefusesRelativePaths(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[bin]\nclaude = \"./bin/claude\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "[bin].claude") {
		t.Fatalf("relative path: %v", err)
	}
	// A bare command name is fine: PATH resolves it.
	if err := os.WriteFile(path, []byte("[bin]\nclaude = \"claude\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatal(err)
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
