package engine

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const versionWait = 5 * time.Second

var (
	registryMu sync.RWMutex
	registry   = map[string]Driver{}
)

// Register adds a driver. A host can register its own. Each built-in registers itself
// from its own file, so adding a CLI touches nothing else. It panics on a repeated ID.
func Register(d Driver) {
	registryMu.Lock()
	defer registryMu.Unlock()
	if _, taken := registry[d.ID()]; taken {
		panic("engine: driver registered twice: " + d.ID())
	}
	registry[d.ID()] = d
}

// IDs returns the registered driver IDs in sorted order.
func IDs() []string {
	registryMu.RLock()
	defer registryMu.RUnlock()
	ids := make([]string, 0, len(registry))
	for id := range registry {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// Lookup returns the driver for a CLI name.
func Lookup(id string) (Driver, error) {
	registryMu.RLock()
	d, ok := registry[id]
	registryMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unsupported engine: %s (choose one of %s)", id, strings.Join(IDs(), ", "))
	}
	return d, nil
}

// All returns the registered drivers sorted by ID.
func All() []Driver {
	ids := IDs()
	drivers := make([]Driver, 0, len(ids))
	registryMu.RLock()
	defer registryMu.RUnlock()
	for _, id := range ids {
		drivers = append(drivers, registry[id])
	}
	return drivers
}

// Binary finds a driver's executable: override when set, otherwise its default command.
func Binary(d Driver, override string) (string, error) {
	bin := override
	if bin == "" {
		bin = d.Command()
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return "", fmt.Errorf("cannot find the %s CLI (set --bin to point at one): %w", d.ID(), err)
	}
	return filepath.Abs(path)
}

// Detection is an installed CLI. Version is empty when the CLI would not say.
type Detection struct {
	Path    string
	Version string
}

// Detect finds a driver's CLI and asks for its version.
func Detect(d Driver, override string) (Detection, error) {
	path, err := Binary(d, override)
	if err != nil {
		return Detection{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), versionWait)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return Detection{Path: path}, nil
	}
	version, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return Detection{Path: path, Version: strings.TrimSpace(version)}, nil
}
