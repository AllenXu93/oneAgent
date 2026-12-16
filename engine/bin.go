package engine

import (
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// binOverrides is where a configured binary lives, by engine ID. The config file's
// [bin] table sets it once at startup; the environment can override it per process.
var (
	binMu        sync.RWMutex
	binOverrides map[string]string
)

// SetBinOverrides replaces the configured binary paths, by engine ID. A nil map clears
// them. It is how oneagent's config file reaches Binary, Detect, Start and the clis
// package, so no caller has to pass a path.
func SetBinOverrides(bins map[string]string) {
	binMu.Lock()
	defer binMu.Unlock()
	binOverrides = maps.Clone(bins)
}

// ConfiguredBin is the path configured for an engine ID, or "" when none is.
// ONEAGENT_BIN_<ENGINE> wins over the config file, with the ID uppercased and dashes
// turned into underscores, such as ONEAGENT_BIN_CLAUDE.
func ConfiguredBin(id string) string {
	if path := os.Getenv("ONEAGENT_BIN_" + envKey(id)); path != "" {
		return expandBin(path)
	}
	binMu.RLock()
	path := binOverrides[id]
	binMu.RUnlock()
	return expandBin(path)
}

// envKey turns an engine ID into the middle of its environment variable name.
func envKey(id string) string {
	return strings.ToUpper(strings.ReplaceAll(id, "-", "_"))
}

// expandBin expands a leading ~ in a configured path. A configured bin may be a bare
// command name too, which LookPath resolves.
func expandBin(path string) string {
	if path == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if path == "~" {
		return home
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		return filepath.Join(home, path[2:])
	}
	return path
}

// App bundles install their own CLI without necessarily adding it to PATH.
// Resolve on every probe so upgrades, removal and reinstalls are visible.
func bundledCodexPaths() []string {
	if runtime.GOOS != "darwin" {
		return nil
	}
	var roots []string
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		roots = append(roots, filepath.Join(home, "Applications"))
	}
	roots = append(roots, "/Applications")
	var paths []string
	for _, root := range roots {
		for _, name := range []string{"ChatGPT.app", "Codex.app"} {
			resources := filepath.Join(root, name, "Contents", "Resources")
			paths = append(paths,
				filepath.Join(resources, "codex-cli", "CodexCLI.app", "Contents", "MacOS", "codex"),
				filepath.Join(resources, "codex"))
		}
	}
	return paths
}
