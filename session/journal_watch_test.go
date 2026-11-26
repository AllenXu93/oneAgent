//go:build darwin || linux

package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A journal append wakes the follower well before the one-second fallback, and
// an unrelated file in the session directory does not.
func TestWatchSessionDirWakesOnJournalAppend(t *testing.T) {
	dir := t.TempDir()
	wake, stop := watchSessionDir(dir)
	defer stop()
	if wake == nil {
		t.Fatal("the session directory could not be watched")
	}

	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
		t.Fatal("a metadata write woke the journal follower")
	case <-time.After(150 * time.Millisecond):
	}

	journal := filepath.Join(dir, "events.jsonl")
	f, err := os.OpenFile(journal, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("{\"type\":\"user\",\"text\":\"hi\"}\n"); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("the journal append did not wake the follower before the fallback")
	}
}
