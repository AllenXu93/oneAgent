package engine

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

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

// Preferred returns drivers in the order a host should try them when it has no
// preference of its own: by Capabilities.Priority, lower first, then by ID. A driver
// that sets no priority sorts after the ranked ones, so a host-added driver does not
// displace a built-in by accident.
//
// A driver's capabilities are expected to be constants, so comparing them here is
// cheap; a driver that computes them should cache the result.
func Preferred() []Driver {
	drivers := All()
	slices.SortStableFunc(drivers, func(a, b Driver) int {
		pa, pb := a.Capabilities().Priority, b.Capabilities().Priority
		switch {
		case pa == 0 && pb != 0:
			return 1
		case pa != 0 && pb == 0:
			return -1
		case pa != pb:
			return cmp.Compare(pa, pb)
		}
		return strings.Compare(a.ID(), b.ID())
	})
	return drivers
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

// Binary finds a driver's executable. An explicit override wins, then the path
// configured for this engine, then the driver's default command.
func Binary(d Driver, override string) (string, error) {
	bin := override
	if bin == "" {
		bin = ConfiguredBin(d.ID())
	}
	if bin == "" {
		bin = d.Command()
	}
	path, err := exec.LookPath(bin)
	// Installers move standard binaries. Never substitute a caller's explicit
	// choice, an environment override, or a custom wrapper.
	if err != nil && override == "" && os.Getenv("ONEAGENT_BIN_"+envKey(d.ID())) == "" &&
		filepath.Base(bin) == d.Command() && (errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound)) {
		if bin != d.Command() {
			path, err = exec.LookPath(d.Command())
		}
		if err != nil && d.ID() == "codex" {
			for _, candidate := range bundledCodexPaths() {
				if resolved, lookupErr := exec.LookPath(candidate); lookupErr == nil {
					return resolved, nil
				}
			}
		}
	}
	if err != nil {
		return "", fmt.Errorf("cannot find the %s CLI (set [bin].%s in the oneagent config or ONEAGENT_BIN_%s): %w", d.ID(), d.ID(), envKey(d.ID()), err)
	}
	return filepath.Abs(path)
}

// Detection is an installed CLI. Version is empty when the CLI would not say.
type Detection struct {
	Path    string
	Version string
}

// DetectParams says which binary to detect and how to ask it, the same way a turn
// would run it.
type DetectParams struct {
	// Override is a binary path or name. Empty uses the driver's default command.
	Override string
	// Env is the environment the probe runs with. Empty means AgentEnv, so a host's
	// own service credentials are not handed to the CLI.
	Env []string
}

// Detect finds a driver's CLI and asks for its version. It reads the version the same
// way a turn does, so the answer and the driver's compatibility checks agree.
func Detect(d Driver, p DetectParams) (Detection, error) {
	path, err := Binary(d, p.Override)
	if err != nil {
		return Detection{}, err
	}
	env := p.Env
	if env == nil {
		env = AgentEnv()
	}
	return Detection{Path: path, Version: probeVersion(path, env)}, nil
}
