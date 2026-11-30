//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/journalwatch"
)

const DaemonArg = "__oneagent_daemon"

// spawnDaemon starts this program again as a daemon for the state directory. It is
// detached, since the window that asked for it may close before the daemon does.
func spawnDaemon(root, configPath, logPath string) error {
	// The owner of the state directory may have removed it while the read that
	// asked for this daemon was in flight, as a test does when it ends. A
	// daemon started then would recreate the directory and outlive everyone
	// waiting for it, so there is nothing to start for.
	if _, err := os.Stat(root); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	if configPath != "" {
		if configPath, err = filepath.Abs(configPath); err != nil {
			return err
		}
	}
	cmd := exec.Command(exe, DaemonArg, "--state-dir", root, "--config", configPath)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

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
