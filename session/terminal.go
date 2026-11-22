//go:build darwin || linux

package session

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// AcquireTerminal makes the remote interactive CLI and managed turns exclusive
// across the daemon and CLI processes that share the same state directory.
func (m *Manager) AcquireTerminal(engine, native string) (*os.File, error) {
	lock, err := m.lockNativeTerminal(engine, native, unix.LOCK_EX)
	if err != nil {
		return nil, err
	}
	if err := m.refuseLiveResume(engine, native, true); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

func (m *Manager) lockNativeTerminal(engine, native string, mode int) (*os.File, error) {
	dir := filepath.Join(m.root, "terminal-locks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("%x", sha256.Sum256([]byte(engine+"\x00"+native)))
	lock, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(lock.Fd()), mode|unix.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fail(ErrBusy, "native session %s is already being controlled; close its terminal or wait for the other action", native)
		}
		return nil, err
	}
	return lock, nil
}
