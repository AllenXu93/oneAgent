package clis

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// An install lock is a file created with O_EXCL, so it works the same on every OS
// without syscall.Flock (which does not exist on Windows). A lock left behind by a
// crashed installer is broken once it is old enough to be surely abandoned.
const (
	lockPoll  = 100 * time.Millisecond
	lockStale = 30 * time.Minute
	lockWait  = 15 * time.Minute
)

// lock serializes installs and upgrades of one CLI across processes. The returned
// function releases it and must be called.
func lock(ctx context.Context, id string) (func(), error) {
	path, err := lockPath(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
			_ = f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		if staleLock(path) {
			_ = os.Remove(path)
			continue
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for another installer of %s: %w", id, ctx.Err())
		case <-time.After(lockPoll):
		}
	}
}

// lockPath is under the user's cache directory when there is one, so two users do not
// share a lock they cannot remove from each other.
func lockPath(id string) (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	dir := filepath.Join(base, "oneagent", "locks")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return filepath.Join(dir, safeName(id)+".install.lock"), nil
}

// staleLock reports whether the lock is older than lockStale. The PID in it is not
// consulted: checking it portably is another OS-specific path, and an install that runs
// for half an hour has failed anyway.
func staleLock(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return time.Since(info.ModTime()) > lockStale
}

// safeName keeps an engine ID usable as a file name. Engine IDs are already simple, but
// a host may register its own.
func safeName(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}
