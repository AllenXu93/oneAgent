//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/daemonctl"
	"github.com/AllenXu93/oneAgent/pkg/journalwatch"
)

// DaemonArg makes this binary run as a daemon. It is kept here for the hosts
// and entry points that already import daemon; daemonctl owns the value.
const DaemonArg = daemonctl.DaemonArg

// RunChild runs an automatically started daemon until its context ends or its
// state directory is removed.
func RunChild(ctx context.Context, opts Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if opts.StateDir != "" {
		go watchStateDir(ctx, cancel, opts.StateDir)
	}
	return Run(ctx, opts)
}

// watchStateDir cancels ctx when the state directory this daemon serves is
// removed or replaced. The directory's identity, not just its presence, says
// whether the caller still owns it: a collector or a held CLI can recreate the
// path after its owner removed it, and a daemon that only checked existence
// would then outlive the state it serves. The parent's notices are the wake; a
// one-minute tick catches a missed event.
func watchStateDir(ctx context.Context, cancel func(), stateDir string) {
	start, statErr := os.Stat(stateDir)
	gone := func() bool {
		now, err := os.Stat(stateDir)
		if errors.Is(err, os.ErrNotExist) {
			return true
		}
		// A daemon is started only for a directory that exists, so no record of
		// one means the owner removed it before this daemon looked. Whatever
		// is at the path now, including a directory this daemon just created,
		// is not the one it was asked to serve.
		if statErr != nil {
			return true
		}
		return err == nil && !os.SameFile(start, now)
	}
	wake, stop := journalwatch.Shared().Subscribe(filepath.Dir(stateDir), func(e journalwatch.Event) bool {
		return filepath.Clean(e.Name) == filepath.Clean(stateDir)
	})
	defer stop()
	fallback := time.NewTicker(time.Minute)
	defer fallback.Stop()
	for {
		// Check before blocking: a daemon that started into a removed directory
		// has nothing to serve and no event coming.
		if gone() {
			cancel()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-fallback.C:
		}
	}
}
