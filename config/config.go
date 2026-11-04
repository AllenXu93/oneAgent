// Package config loads the machine's oneagent configuration.
package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config is ~/.config/oneagent/config.toml. A missing file means all defaults.
type Config struct {
	// Machine names this machine in the database. Defaults to the hostname.
	Machine  string `toml:"machine"`
	Database struct {
		URL string `toml:"url"`
	} `toml:"database"`
	Collect struct {
		// Enabled is for hosts that embed collection and leave it off by default.
		// Running `oneagent daemon` is already an explicit choice to collect.
		Enabled     bool     `toml:"enabled"`
		ExcludeDirs []string `toml:"exclude_dirs"`
		ClaudeDir   string   `toml:"claude_dir"`
		CodexDir    string   `toml:"codex_dir"`
		AgyDir      string   `toml:"agy_dir"`
	} `toml:"collect"`
	Remote struct {
		// AcceptCommands lets anyone with database access start agents here.
		AcceptCommands bool `toml:"accept_commands"`
	} `toml:"remote"`
}

// Load reads path, or the default location when path is empty.
func Load(path string) (Config, error) {
	var cfg Config
	home, err := os.UserHomeDir()
	if err != nil {
		return cfg, err
	}
	explicit := path != ""
	if !explicit {
		base := os.Getenv("XDG_CONFIG_HOME")
		if base == "" {
			base = filepath.Join(home, ".config")
		}
		path = filepath.Join(base, "oneagent", "config.toml")
	}
	if _, err = toml.DecodeFile(path, &cfg); err != nil && (explicit || !errors.Is(err, os.ErrNotExist)) {
		return cfg, err
	}
	if url := os.Getenv("ONEAGENT_DATABASE_URL"); url != "" {
		cfg.Database.URL = url
	}
	if name := os.Getenv("ONEAGENT_MACHINE"); name != "" {
		cfg.Machine = name
	}
	if cfg.Machine == "" {
		if cfg.Machine, err = os.Hostname(); err != nil {
			return cfg, err
		}
	}
	if cfg.Collect.ClaudeDir == "" {
		cfg.Collect.ClaudeDir = firstNonEmpty(os.Getenv("CLAUDE_CONFIG_DIR"), filepath.Join(home, ".claude"))
	}
	if cfg.Collect.CodexDir == "" {
		cfg.Collect.CodexDir = firstNonEmpty(os.Getenv("CODEX_HOME"), filepath.Join(home, ".codex"))
	}
	if cfg.Collect.AgyDir == "" {
		cfg.Collect.AgyDir = filepath.Join(home, ".gemini", "antigravity-cli")
	}
	cfg.Collect.ClaudeDir = expand(cfg.Collect.ClaudeDir, home)
	cfg.Collect.CodexDir = expand(cfg.Collect.CodexDir, home)
	cfg.Collect.AgyDir = expand(cfg.Collect.AgyDir, home)
	for i, dir := range cfg.Collect.ExcludeDirs {
		cfg.Collect.ExcludeDirs[i] = expand(dir, home)
	}
	return cfg, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func expand(path, home string) string {
	if path == "~" {
		return home
	}
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(home, path[2:])
	}
	return path
}

// Excluded reports whether cwd is one of the excluded directories or inside one.
// Symlinks are resolved on both sides when the paths still exist.
func (c Config) Excluded(cwd string) bool {
	cwd = realpath(cwd)
	for _, dir := range c.Collect.ExcludeDirs {
		dir = realpath(dir)
		if cwd == dir || strings.HasPrefix(cwd, strings.TrimSuffix(dir, "/")+"/") {
			return true
		}
	}
	return false
}

func realpath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}
