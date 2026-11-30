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
)

const DaemonArg = "__oneagent_daemon"

// spawnDaemon starts this program again as a daemon for the state directory. It is
// detached, since the window that asked for it may close before the daemon does.
func spawnDaemon(root, configPath, logPath string) error {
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
	// The directory's identity, not just its presence, says whether the caller still
	// owns it. A collector or a held CLI can recreate the path after its owner removed
	// it, and a daemon that only checks existence would then outlive the state it serves.
	start, _ := os.Stat(opts.StateDir)
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				now, err := os.Stat(opts.StateDir)
				if errors.Is(err, os.ErrNotExist) || err == nil && start != nil && !os.SameFile(start, now) {
					cancel()
					return
				}
			}
		}
	}()
	return Run(ctx, opts)
}
