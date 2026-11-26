//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// A conversation merge writes the transcript, not the session row, so its
// notice wakes followers without making the list feed rebuild.
func TestReconcileNoticeLeavesTheListAlone(t *testing.T) {
	bus := newBus()
	s := &Conversations{bus: bus}
	cursor, wake, stop := bus.Subscribe()
	defer stop()

	s.notifyConversation(session.Conversation{
		ID:  "run-1",
		Ref: store.Ref{Engine: "codex", NativeID: "n1"},
	})
	select {
	case <-wake:
	case <-time.After(time.Second):
		t.Fatal("the merge did not publish")
	}
	changes := bus.ChangesSince(cursor)
	if changes.List {
		t.Fatalf("a merge dirtied the list: %+v", changes)
	}
	if !busNames(changes.Keys, "run-1", "codex:n1") {
		t.Fatalf("keys = %v", changes.Keys)
	}
}

// A follower is woken by the bus and reports the terminal state. This is the
// path that replaced the 75 ms / 500 ms polling, so it must not wait for the
// one-minute fallback.
func TestConversationFollowWakesOnBusAndReportsTerminalState(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	manager, err := session.NewManager(session.Options{StateDir: root})
	if err != nil {
		t.Fatal(err)
	}
	db, err := local.Open(root, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const id = "aaaaaaaaaaaaaaaaaaaaaaaa"
	dir := filepath.Join(root, id)
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Second)
	writeSession := func(status string) {
		t.Helper()
		run := session.Session{
			ID: id, Machine: "test", Origin: "managed", Engine: "codex",
			Status: status, Phase: session.PhaseStarting, Created: at, Updated: at,
		}
		if status == session.StatusCompleted {
			run.Phase = ""
			run.Updated = time.Now().UTC()
		}
		raw, err := json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, "metadata.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeSession(session.StatusInProgress)

	bus := newBus()
	service := newConversations(manager, db)
	service.bus = bus

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := make(chan ConversationUpdate, 8)
	done := make(chan error, 1)
	go func() {
		done <- service.Follow(ctx, ConversationFollow{
			ConversationRead: ConversationRead{ID: id, Raw: true},
			UntilIdle:        true,
		}, func(u ConversationUpdate) error {
			updates <- u
			return nil
		})
	}()

	select {
	case u := <-updates:
		if u.Done || u.Status != session.StatusInProgress {
			t.Fatalf("first update = %+v", u)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("follow did not send its first update")
	}

	// Cross the merge throttle so the bus notice is not folded into the first
	// reconcile, then change the state and wake the follower.
	time.Sleep(reconcileEvery + 100*time.Millisecond)
	writeSession(session.StatusCompleted)
	bus.PublishConversations(id)

	deadline := time.After(5 * time.Second)
	for {
		select {
		case u := <-updates:
			if u.Done {
				if u.Status != session.StatusCompleted {
					t.Fatalf("done update = %+v", u)
				}
				return
			}
		case err := <-done:
			t.Fatalf("follow ended before the terminal update: %v", err)
		case <-deadline:
			t.Fatal("the terminal state did not arrive through the bus")
		}
	}
}
