//go:build darwin || linux

// Package daemonctl owns the local daemon's process lifetime: the state
// directory lock that keeps one daemon per directory, the argument that makes a
// host's own binary run as that daemon, and the detached start of one. Clients
// and the daemon share it so the two cannot disagree about either.
package daemonctl

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// DaemonArg makes a host's own binary run as the daemon for a state directory.
const DaemonArg = "__oneagent_daemon"

// ErrLocked says another daemon or sync holds the state directory.
var ErrLocked = errors.New("a daemon is already running in this state directory")

// Lock takes the state directory's daemon lock. The returned file holds it
// until closed.
func Lock(root string) (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(root, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, ErrLocked
	}
	return lock, nil
}

// Spawn starts this program again as a daemon for the state directory. It is
// detached, since the window that asked for it may close before the daemon does.
func Spawn(root, configPath, logPath string) error {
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
