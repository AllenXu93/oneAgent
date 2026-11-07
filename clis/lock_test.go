package clis

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A process can die after creating the lock file but before writing its token. That
// empty lock is stale like any other, and must not block installs until it is removed
// by hand.
func TestEmptyStaleLockIsBroken(t *testing.T) {
	tempCache(t)
	path, err := lockPath("toolstale")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * lockStale)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}

	unlock, err := lock(context.Background(), "toolstale")
	if err != nil {
		t.Fatal(err)
	}
	if readLockToken(path) == "" {
		t.Fatal("the new lock has no token")
	}
	unlock()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("lock left behind: %v", err)
	}
}

// Breaking a stale lock must not remove one a new holder created in the meantime.
func TestBreakingAStaleLockLeavesFreshLocksAlone(t *testing.T) {
	tempCache(t)
	path, err := lockPath("toolfresh")
	if err != nil {
		t.Fatal(err)
	}
	writeLock := func(token string, mtime time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(token+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	writeLock("holder", time.Now())
	if breakStale(path) {
		t.Fatal("a fresh lock was broken")
	}
	if token := readLockToken(path); token != "holder" {
		t.Fatalf("fresh lock token = %q", token)
	}

	old := time.Now().Add(-2 * lockStale)
	writeLock("stale", old)
	if !breakStale(path) {
		t.Fatal("the stale lock was not broken")
	}

	writeLock("next", time.Now())
	if breakStale(path) {
		t.Fatal("the new holder's lock was broken")
	}
	if token := readLockToken(path); token != "next" {
		t.Fatalf("new lock token = %q", token)
	}
	// A stale claim is removed with its file, not left next to the lock.
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("lock directory = %v", entries)
	}
}
