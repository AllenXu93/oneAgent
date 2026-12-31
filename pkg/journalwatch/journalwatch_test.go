//go:build darwin || linux

package journalwatch

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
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

// A library does not print: failures go to the writer a host installs, and
// disappear when no host does.
func TestSetLogReceivesWatchFailures(t *testing.T) {
	var log bytes.Buffer
	SetLog(&log)
	t.Cleanup(func() { SetLog(nil) })
	missing := filepath.Join(t.TempDir(), "missing")
	wake, cancel := Shared().Subscribe(missing, nil)
	defer cancel()
	if wake != nil {
		t.Fatal("a missing directory was watched")
	}
	if !strings.Contains(log.String(), "journal watch:") {
		t.Fatalf("failure was not logged: %q", log.String())
	}
}

func TestCancelClosesSubscription(t *testing.T) {
	wake, cancel := Shared().Subscribe(t.TempDir(), nil)
	if wake == nil {
		t.Fatal("directory was not watched")
	}
	cancel()
	cancel()
	select {
	case _, open := <-wake:
		if open {
			t.Fatal("cancelled subscription is still open")
		}
	case <-time.After(time.Second):
		t.Fatal("a journal forwarder would wait forever after cancellation")
	}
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
