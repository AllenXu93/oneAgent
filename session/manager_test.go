//go:build darwin || linux

package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/AllenXu93/oneAgent/store"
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
	if cached, _, ok := m.cachedSession(finished.ID); !ok || cached.Title != "first" {
		t.Fatalf("finished session was not cached: %+v, %v", cached, ok)
	}
	finished.Title = "second title"
	if err = writeSession(m.root, finished); err != nil {
		t.Fatal(err)
	}
	if cached, _, ok := m.cachedSession(finished.ID); ok {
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
	info, err := os.Stat(m.root)
	if err != nil {
		t.Fatal(err)
	}
	m.rememberSession(Session{ID: "abc", Status: StatusInProgress}, info)
	m.metaMu.Lock()
	_, cached := m.metaCache["abc"]
	m.metaMu.Unlock()
	if cached {
		t.Fatal("an active session was cached")
	}
}

func TestConversationRunsReusesUnrelatedMetadataUntilReplacement(t *testing.T) {
	m, err := NewManager(Options{StateDir: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	s := Session{Machine: "m", Origin: originManaged, Engine: "codex", NativeID: "before", CWD: "/work", Status: StatusCompleted}
	if err := createSession(m.root, &s); err != nil {
		t.Fatal(err)
	}
	ref := store.Ref{Engine: "codex", NativeID: "new-id"}
	if got, err := m.conversationRuns(ref); err != nil || len(got) != 0 {
		t.Fatalf("initial runs=%d err=%v", len(got), err)
	}
	if _, _, ok := m.cachedSession(s.ID); !ok {
		t.Error("conversation lookup did not cache unrelated finished run")
	}
	if _, err := m.list(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(m.root, s.ID, "metadata.json")
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	s.NativeID = ref.NativeID
	if err := writeSession(m.root, s); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if got, err := m.conversationRuns(ref); err != nil || len(got) != 1 || got[0].ID != s.ID {
		t.Fatalf("replaced run not found: %v %v", got, err)
	}
	if got, err := m.list(); err != nil || len(got) != 1 || got[0].NativeID != ref.NativeID {
		t.Fatalf("list kept replaced metadata: %v %v", got, err)
	}
}

func TestReclaimableWorkerLogReusesHeader(t *testing.T) {
	m, err := NewManager(Options{StateDir: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	s := Session{Machine: "m", Origin: originManaged, Engine: "codex", NativeID: "finished", CWD: "/work", Status: StatusCompleted}
	if err := createSession(m.root, &s); err != nil {
		t.Fatal(err)
	}
	if _, err := m.list(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(m.root, s.ID)
	path := filepath.Join(dir, "events.jsonl")
	marker := archiveMarker + "10}\n"
	if err := os.WriteFile(path, []byte(marker), 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.ReclaimableWorkerLog(s.ID); ok {
		t.Fatal("marker is not an event")
	}
	// A warm check only needs the directory and log stat, not an open and header read.
	base := testing.AllocsPerRun(10, func() { _, _ = sessionDir(m.root, s.ID); _, _ = os.Stat(filepath.Join(dir, "events.jsonl")) })
	warm := testing.AllocsPerRun(10, func() { m.ReclaimableWorkerLog(s.ID) })
	if warm > base+1 {
		t.Errorf("unchanged empty log: %.0f allocations vs stat %.0f", warm, base)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	replacement := path + ".new"
	if err := os.WriteFile(replacement, make([]byte, len(marker)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(replacement, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	before, ok := m.ReclaimableWorkerLog(s.ID)
	if !ok {
		t.Fatal("missed replacement")
	}
	if err := os.WriteFile(filepath.Join(dir, "turns.jsonl"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if after, ok := m.ReclaimableWorkerLog(s.ID); !ok || after.ResultsModified == before.ResultsModified {
		t.Fatal("missed finalizer change")
	}
}
