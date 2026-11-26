//go:build darwin || linux

package daemon

import (
	"strconv"
	"testing"
	"time"
)

func TestBusMergesAKeyToItsLatestRevision(t *testing.T) {
	b := newBus()
	cursor, wake, stop := b.Subscribe()
	defer stop()

	b.PublishConversation("a")
	b.PublishConversation("a")
	b.PublishConversation("b")

	select {
	case <-wake:
	case <-time.After(time.Second):
		t.Fatal("publish did not wake the subscriber")
	}
	changes := b.ChangesSince(cursor)
	if changes.Overflow || changes.List {
		t.Fatalf("unexpected changes: %+v", changes)
	}
	if len(changes.Keys) != 2 {
		t.Fatalf("keys = %v, want a and b once each", changes.Keys)
	}
	seen := map[string]bool{}
	for _, key := range changes.Keys {
		seen[key] = true
	}
	if !seen["a"] || !seen["b"] {
		t.Fatalf("keys = %v", changes.Keys)
	}
	if next := b.ChangesSince(changes.Next); len(next.Keys) != 0 || next.List || next.Overflow {
		t.Fatalf("changes after the cursor = %+v", next)
	}
}

func TestBusSlowSubscriberIsWokenWithoutBlockingThePublisher(t *testing.T) {
	b := newBus()
	_, wake, stop := b.Subscribe()
	defer stop()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 10_000; i++ {
			b.PublishConversation("hot")
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("publishing blocked on a slow subscriber")
	}
	// The channel holds one wake; the subscriber still sees the latest state.
	select {
	case <-wake:
	default:
		t.Fatal("no wake pending")
	}
	select {
	case <-wake:
		t.Fatal("more than one wake was queued")
	default:
	}
}

func TestBusOverflowAsksForFullAlignment(t *testing.T) {
	b := newBus()
	cursor, wake, stop := b.Subscribe()
	defer stop()

	for i := 0; i <= busDirtyLimit; i++ {
		b.PublishConversation(strconv.Itoa(i))
	}
	select {
	case <-wake:
	case <-time.After(time.Second):
		t.Fatal("overflow did not wake the subscriber")
	}
	changes := b.ChangesSince(cursor)
	if !changes.Overflow {
		t.Fatalf("changes = %+v, want overflow", changes)
	}
	if len(changes.Keys) != 0 {
		t.Fatalf("overflow kept %d keys", len(changes.Keys))
	}
	next := b.ChangesSince(changes.Next)
	if next.Overflow {
		t.Fatalf("overflow repeated after the cursor advanced: %+v", next)
	}
}

func TestBusMarksTheListSubscription(t *testing.T) {
	b := newBus()
	cursor, _, stop := b.Subscribe()
	defer stop()

	b.PublishList()
	changes := b.ChangesSince(cursor)
	if !changes.List || changes.Overflow {
		t.Fatalf("changes = %+v, want a list change", changes)
	}
	if len(changes.Keys) != 0 {
		t.Fatalf("list publish named keys: %v", changes.Keys)
	}

	b.PublishConversations("x")
	changes = b.ChangesSince(changes.Next)
	if !changes.List || len(changes.Keys) != 1 || changes.Keys[0] != "x" {
		t.Fatalf("conversation publish = %+v", changes)
	}
}

func TestBusSubscriberStartsAtTheCurrentRevision(t *testing.T) {
	b := newBus()
	b.PublishConversation("old")
	cursor, _, stop := b.Subscribe()
	defer stop()
	if changes := b.ChangesSince(cursor); len(changes.Keys) != 0 || changes.List {
		t.Fatalf("a new subscriber saw history: %+v", changes)
	}
	b.PublishConversation("new")
	if changes := b.ChangesSince(cursor); len(changes.Keys) != 1 || changes.Keys[0] != "new" {
		t.Fatalf("changes = %+v", changes)
	}
}

func TestNilBusPublishesSafely(t *testing.T) {
	var b *Bus
	b.PublishConversation("a")
	b.PublishList()
	b.PublishConversations("a")
}
