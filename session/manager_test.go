//go:build darwin || linux

package session

import (
	"path/filepath"
	"testing"
)

// A list runs on every daemon wake, and a finished session's metadata rarely
// changes. The parsed record stays cached until the file's stat moves.
func TestFinishedSessionMetadataIsCachedUntilTheFileChanges(t *testing.T) {
	m, err := NewManager(Options{StateDir: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	finished := Session{Machine: "m", Origin: originManaged, Engine: "claude", CWD: "/work", NativeID: "n1", Title: "first", Status: StatusCompleted}
	if err = createSession(m.root, &finished); err != nil {
		t.Fatal(err)
	}
	if list, err := m.list(); err != nil || len(list) != 1 || list[0].Title != "first" {
		t.Fatalf("list: %+v, %v", list, err)
	}
	if cached, ok := m.cachedSession(finished.ID); !ok || cached.Title != "first" {
		t.Fatalf("finished session was not cached: %+v, %v", cached, ok)
	}
	finished.Title = "second title"
	if err = writeSession(m.root, finished); err != nil {
		t.Fatal(err)
	}
	if cached, ok := m.cachedSession(finished.ID); ok {
		t.Fatalf("stale metadata served: %+v", cached)
	}
	if list, err := m.list(); err != nil || len(list) != 1 || list[0].Title != "second title" {
		t.Fatalf("list after change: %+v, %v", list, err)
	}
}

// An active session is checked on every list so a dead worker is recovered;
// caching one would hide that.
func TestActiveSessionIsNotCached(t *testing.T) {
	m, err := NewManager(Options{StateDir: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	m.rememberSession(Session{ID: "abc", Status: StatusInProgress})
	m.metaMu.Lock()
	_, cached := m.metaCache["abc"]
	m.metaMu.Unlock()
	if cached {
		t.Fatal("an active session was cached")
	}
}
