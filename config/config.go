// Package config loads the machine's oneagent configuration.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/AllenXu93/oneAgent/engine"
)

// Config is ~/.config/oneagent/config.toml. A missing file means all defaults.
type Config struct {
	// Machine names this machine in the database. Defaults to the hostname.
	Machine string `toml:"machine"`
	// Bin gives the binary to run for an engine ID, such as claude = "/opt/claude/bin/claude".
	// ONEAGENT_BIN_<ENGINE> overrides an entry. The engine package uses this for
	// Start, Detect, the clis package and managed sessions, so no caller passes a path.
	Bin      map[string]string `toml:"bin"`
	Database struct {
		URL string `toml:"url"`
	} `toml:"database"`
	Collect struct {
		// Enabled is for hosts that embed collection and leave it off by default.
		// Running `oneagent daemon` is already an explicit choice to collect.
		Enabled     bool     `toml:"enabled"`
		ExcludeDirs []string `toml:"exclude_dirs"`
		// Dirs overrides where a CLI keeps its sessions, by engine ID. In the file each
		// is a key named <engine>_dir.
		Dirs map[string]string `toml:"-"`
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
	if err = loadSessionDirs(path, &cfg); err != nil && (explicit || !errors.Is(err, os.ErrNotExist)) {
		return cfg, err
	}
	if url := os.Getenv("ONEAGENT_DATABASE_URL"); url != "" {
		cfg.Database.URL = url
	}
	if name := os.Getenv("ONEAGENT_MACHINE"); name != "" {
		cfg.Machine = name
	}
	// The engine resolves binaries, so the file's [bin] table is handed to it once
	// here. ONEAGENT_BIN_<ENGINE> is read by the engine itself, per process.
	engine.SetBinOverrides(cfg.Bin)
	if cfg.Machine == "" {
		if cfg.Machine, err = os.Hostname(); err != nil {
			return cfg, err
		}
	}
	for i, dir := range cfg.Collect.ExcludeDirs {
		cfg.Collect.ExcludeDirs[i] = expand(dir, home)
	}
	return cfg, nil
}

// loadSessionDirs reads the <engine>_dir keys. They are found by name so that a new CLI
// needs no change here.
func loadSessionDirs(path string, cfg *Config) error {
	var file struct {
		Collect map[string]any `toml:"collect"`
	}
	if _, err := toml.DecodeFile(path, &file); err != nil {
		return err
	}
	for key, value := range file.Collect {
		id, ok := strings.CutSuffix(key, "_dir")
		if !ok {
			continue
		}
		dir, ok := value.(string)
		if !ok {
			return fmt.Errorf("%s: collect.%s must be a string", path, key)
		}
		if cfg.Collect.Dirs == nil {
			cfg.Collect.Dirs = map[string]string{}
		}
		cfg.Collect.Dirs[id] = dir
	}
	return nil
}

// SessionRoot is where a CLI keeps its sessions: the configured directory, or fallback,
// the driver's own default.
func (c Config) SessionRoot(engineID, fallback string) string {
	root := c.Collect.Dirs[engineID]
	if root == "" {
		root = fallback
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return root
	}
	return expand(root, home)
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
