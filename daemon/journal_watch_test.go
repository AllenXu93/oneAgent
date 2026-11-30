//go:build darwin || linux

package daemon

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/internal/testwait"
	"github.com/AllenXu93/oneAgent/session"
)

const journalTestID = "bbbbbbbbbbbbbbbbbbbbbbbb"

func startJournalWatch(t *testing.T, bus *Bus, root string) *journalWatch {
	t.Helper()
	jw := newJournalWatch(bus, root, io.Discard)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go jw.run(ctx)
	for i := 0; i < 200; i++ {
		jw.mu.Lock()
		ready := jw.events != nil
		jw.mu.Unlock()
		if ready {
			return jw
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the journal watcher did not start")
	return nil
}

func writeJournal(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("{\"type\":\"user\"}\n"); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
}

// A journal append in an active session directory publishes both the run and
// the native conversation key, but does not dirty the list: the transcript
// grew, the row did not change.
func TestJournalWatchPublishesBusNotice(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, journalTestID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(journal, nil, 0600); err != nil {
		t.Fatal(err)
	}

	bus := newBus()
	jw := startJournalWatch(t, bus, root)
	jw.setActive([]session.Session{{
		ID: journalTestID, Engine: "codex", NativeID: "thread", Status: session.StatusInProgress,
	}})

	cursor, wake, stop := bus.Subscribe()
	defer stop()
	writeJournal(t, journal)

	select {
	case <-wake:
	case <-time.After(testwait.Budget(2 * time.Second)):
		t.Fatal("the journal append did not publish")
	}
	changes := bus.ChangesSince(cursor)
	if changes.List {
		t.Fatalf("a journal append dirtied the list: %+v", changes)
	}
	if !busNames(changes.Keys, journalTestID, "codex:thread") {
		t.Fatalf("keys = %v", changes.Keys)
	}
}

// A session directory created by something other than this daemon (a CLI run)
// marks the list, so its row does not wait for the one-minute fallback.
func TestJournalWatchPublishesListForNewSessionDir(t *testing.T) {
	root := t.TempDir()
	bus := newBus()
	startJournalWatch(t, bus, root)

	cursor, wake, stop := bus.Subscribe()
	defer stop()
	if err := os.Mkdir(filepath.Join(root, "cccccccccccccccccccccccc"), 0700); err != nil {
		t.Fatal(err)
	}

	select {
	case <-wake:
	case <-time.After(testwait.Budget(2 * time.Second)):
		t.Fatal("a new session directory did not mark the list")
	}
	changes := bus.ChangesSince(cursor)
	if !changes.List {
		t.Fatalf("changes = %+v, want a list change", changes)
	}
}

// Writes closer together than the debounce must still publish: the max wait
// bounds the batch, so a long turn cannot postpone every notice to the
// one-minute fallback.
func TestJournalWatchPublishesDuringContinuousWrites(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, journalTestID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(journal, nil, 0600); err != nil {
		t.Fatal(err)
	}

	bus := newBus()
	jw := startJournalWatch(t, bus, root)
	jw.setActive([]session.Session{{
		ID: journalTestID, Engine: "codex", Status: session.StatusInProgress,
	}})
	_, wake, stop := bus.Subscribe()
	defer stop()

	writing := make(chan struct{})
	defer close(writing)
	go func() {
		f, err := os.OpenFile(journal, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return
		}
		defer f.Close()
		for {
			select {
			case <-writing:
				return
			default:
			}
			if _, err = f.WriteString("{\"type\":\"user\"}\n"); err != nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	// The debounce is 25 ms and the max wait 250 ms; 600 ms leaves room for
	// scheduling without letting the writes stop first.
	select {
	case <-wake:
	case <-time.After(600 * time.Millisecond):
		t.Fatal("continuous writes never published before the max wait")
	}
}
