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
// The file holds a random token. Releasing or breaking a lock first checks that the
// token is still the one read, so a process that lost the lock to a stale breaker
// cannot remove the new holder's lock. The check and the removal are not one atomic
// operation, so a lost lock can still be removed in a narrow window; the token keeps
// the common cases, including an old holder releasing a lock someone else now owns,
// from happening.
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

// breakStale removes the lock when its holder stopped refreshing it. The token read
// before the decision is checked again before removing, so a lock that changed hands
// in between is not removed. It reports whether it removed a lock.
func breakStale(path string) bool {
	info, err := os.Stat(path)
	if err != nil || time.Since(info.ModTime()) <= lockStale {
		return false
	}
	token := readLockToken(path)
	if token == "" || readLockToken(path) != token {
		return false
	}
	return os.Remove(path) == nil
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
