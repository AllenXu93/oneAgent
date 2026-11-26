//go:build darwin || linux

package journalwatch

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// One directory can have several readers — the daemon's journal watcher and a
// desktop follow — and each must be woken, while only one watch is added.
func TestSharedWatcherFansOutToEverySubscriber(t *testing.T) {
	dir := t.TempDir()
	journal := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(journal, nil, 0600); err != nil {
		t.Fatal(err)
	}
	first, cancelFirst := Shared().Subscribe(dir, func(e Event) bool {
		return filepath.Base(e.Name) == "events.jsonl"
	})
	defer cancelFirst()
	second, cancelSecond := Shared().Subscribe(dir, nil)
	defer cancelSecond()

	appendFile(t, journal)
	expect := func(name string, wake <-chan Event) {
		t.Helper()
		select {
		case <-wake:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s was not woken by the journal write", name)
		}
	}
	expect("the first subscriber", first)
	expect("the second subscriber", second)

	// Cancelling one reader keeps the other subscribed.
	cancelFirst()
	appendFile(t, journal)
	expect("the remaining subscriber", second)
}

func appendFile(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("{}\n"); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
}
