package clis

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// An install lock is a file created with O_EXCL, so it works the same on every OS
// without syscall.Flock (which does not exist on Windows). The holder refreshes the
// file's modification time while it works, so a lock is stale only when its process
// stopped refreshing it: a crashed installer leaves a lock that is broken after
// lockStale, while a slow but living install keeps its lock.
//
// The file holds a random token, so a holder only releases the lock it created. A
// stale lock is broken by renaming it away, which is an atomic claim: when several
// waiters see the same stale lock, one rename succeeds and the others see ENOENT and
// leave the winner's new lock alone. The renamed file is then checked to be the inode
// that was examined, so a lock replaced between the stat and the rename is put back
// rather than deleted. A lock left empty by a process that died between creating and
// writing the token is stale like any other and can be recovered.
const (
	lockPoll      = 100 * time.Millisecond
	lockStale     = 2 * time.Minute
	lockWait      = 15 * time.Minute
	lockHeartbeat = 30 * time.Second
)

// lock serializes installs and upgrades of one CLI across processes. The returned
// function releases it and must be called.
func lock(ctx context.Context, id string) (func(), error) {
	path, err := lockPath(id)
	if err != nil {
		return nil, err
	}
	token, err := newLockToken()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			if _, err = f.WriteString(token + "\n"); err == nil {
				err = f.Close()
			}
			if err != nil {
				_ = os.Remove(path)
				return nil, fmt.Errorf("lock %s: %w", path, err)
			}
			return hold(path, token), nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		if breakStale(path) {
			continue
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for another installer of %s: %w", id, ctx.Err())
		case <-time.After(lockPoll):
		}
	}
}

// hold starts refreshing the lock and returns its release function.
func hold(path, token string) func() {
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(lockHeartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case now := <-ticker.C:
				// Do not refresh a lock that is no longer ours.
				if readLockToken(path) == token {
					_ = os.Chtimes(path, now, now)
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			<-done
			// Only remove the lock if it is still the one this holder created.
			if readLockToken(path) == token {
				_ = os.Remove(path)
			}
		})
	}
}

// breakStale removes the lock when its holder stopped refreshing it, and reports
// whether it removed a lock. The rename is the claim: of several waiters that see the
// same stale file, only one can move it, and the rest never touch the replacement.
func breakStale(path string) bool {
	info, err := os.Stat(path)
	if err != nil || time.Since(info.ModTime()) <= lockStale {
		return false
	}
	claimed, err := claimStale(path)
	if err != nil {
		return false
	}
	moved, err := os.Stat(claimed)
	if err != nil || !os.SameFile(info, moved) {
		// The lock changed hands between the stat and the rename. Put that holder's
		// file back; os.Link does not overwrite a lock created in the meantime.
		restoreLock(claimed, path)
		return false
	}
	_ = os.Remove(claimed)
	return true
}

// claimStale renames the lock to a private name, atomically taking it out of the way.
func claimStale(path string) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".stale-*")
	if err != nil {
		return "", err
	}
	name := f.Name()
	_ = f.Close()
	// Windows refuses to rename onto an existing name, so free the placeholder first.
	_ = os.Remove(name)
	if err := os.Rename(path, name); err != nil {
		return "", err
	}
	return name, nil
}

// restoreLock puts a claimed fresh lock back without overwriting a newer one.
func restoreLock(claimed, path string) {
	if err := os.Link(claimed, path); err == nil {
		_ = os.Remove(claimed)
	}
}

func newLockToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// readLockToken returns the token in a lock file, or "" when it cannot be read.
func readLockToken(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// lockPath is under the user's cache directory when there is one, so two users do not
// share a lock they cannot remove from each other. Two different users installing the
// same package at the same time therefore do not wait for each other.
func lockPath(id string) (string, error) {
	base, err := userCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	dir := filepath.Join(base, "oneagent", "locks")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return filepath.Join(dir, safeName(id)+".install.lock"), nil
}

// userCacheDir is a variable so tests can point it at a temporary directory.
var userCacheDir = os.UserCacheDir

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
