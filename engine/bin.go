package engine

import (
	"maps"
	"os"
	"path/filepath"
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
