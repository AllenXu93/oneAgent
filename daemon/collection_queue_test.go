//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestCollectedBatchKeepsCheckpointsUntilCommit(t *testing.T) {
	m := newMachine(t, nil, "test")
	d := m.d
	d.collection, d.bus = newCollectionQueue(), newBus()
	ctx := t.Context()
	at := time.Now().UTC()
	step := func(offset int64, text string) local.Step {
		return local.Step{
			Path: "/native", Offset: offset, Size: offset, Updated: at, ModTime: at, Complete: true,
			Meta:   engine.SessionMeta{CWD: "/work", State: engine.StateRunning},
			Events: []store.Event{{Offset: offset, Event: engine.Event{Type: engine.TypeUser, Text: text, Time: at}}},
		}
	}
	cursor, _, stop := d.bus.Subscribe()
	defer stop()
	for i := range 10 {
		key := local.Key{Engine: "agy", NativeID: fmt.Sprintf("session-%d", i)}
		if err := d.commitNative(ctx, key, local.Progress{}, step(10, "first")); err != nil {
			t.Fatal(err)
		}
		if got, ok := d.collection.progress(key); !ok || got.Offset != 10 {
			t.Fatalf("in-memory checkpoint for %v = %+v, %v", key, got, ok)
		}
		if got, _, err := d.db.ProgressOf(ctx, key); err != nil || got.Offset != 0 {
			t.Fatalf("disk checkpoint before flush = %+v, %v", got, err)
		}
	}
	batch := d.collection.batch(at)
	if len(batch) != 10 {
		t.Fatalf("first transaction contains %d sessions, want 10", len(batch))
	}
	key := batch[0].Key
	if err := d.commitNative(ctx, key, local.Progress{}, step(20, "second")); err != nil {
		t.Fatal(err)
	}
	rollback, cancel := context.WithCancel(ctx)
	cancel()
	if err := d.flushCollected(rollback); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled write = %v", err)
	}
	if len(d.collection.batch(at.Add(6*time.Minute))) != 11 || d.bus.ChangesSince(cursor).List {
		t.Fatal("failed write acknowledged pending steps")
	}
	// A new step arriving during this transaction must survive its acknowledgement.
	if err := d.db.CommitBatch(ctx, batch); err != nil {
		t.Fatal(err)
	}
	d.collection.committed(len(batch))
	if got, _, err := d.db.ProgressOf(ctx, key); err != nil || got.Offset != 10 {
		t.Fatalf("first persisted checkpoint = %+v, %v", got, err)
	}
	if got := d.collection.batch(at); len(got) != 1 || got[0].Step.Offset != 20 {
		t.Fatalf("next transaction = %+v", got)
	}
	if err := d.flushCollected(ctx); err != nil {
		t.Fatal(err)
	}
	ref := store.Ref{Engine: key.Engine, NativeID: key.NativeID}
	if events, _, err := d.db.CollectedEvents(ctx, ref); err != nil || len(events) != 2 || events[1].Event.Text != "second" {
		t.Fatalf("persisted events = %+v, %v", events, err)
	}
	d.collection.batch(at.Add(6 * time.Minute))
	if _, ok := d.collection.progress(key); ok {
		t.Fatal("inactive session remained in memory after expiry")
	}
}

func TestActiveConversationCachesCanonicalPagesAndSummary(t *testing.T) {
	m := newMachine(t, nil, "test")
	service := newConversations(m.d.sessions, m.d.db)
	service.cache = &conversationCache{pages: make(map[conversationPageKey]cachedConversationPage)}
	ctx := t.Context()
	ref := store.Ref{Engine: "agy", NativeID: "summary"}
	id := "agy:summary"
	at := time.Now().UTC()
	events := []local.ConversationEvent{
		{Sources: []string{"user"}, Event: engine.Event{Type: engine.TypeUser, Text: "hello", Time: at}},
		{Sources: []string{"reply"}, Event: engine.Event{Type: engine.TypeAssistant, Text: "first reply", Time: at.Add(time.Second)}},
	}
	if _, err := service.db.PublishConversation(ctx, id, ref, local.CollectedPosition{}, events); err != nil {
		t.Fatal(err)
	}
	p := ConversationRead{ID: id, Published: true, View: session.ViewSummary}
	first, err := service.Read(ctx, p)
	if err != nil || len(first.Turns) != 1 || first.Turns[0].Reply != "first reply" {
		t.Fatalf("first summary = %+v, %v", first, err)
	}
	window, err := service.Read(ctx, ConversationRead{ID: id, Published: true, Raw: true, Tail: 2})
	if err != nil || len(window.Events) != 2 {
		t.Fatalf("window = %+v, %v", window, err)
	}
	journal, err := service.db.ConversationVersion(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	version := conversationPageVersion{journal: journal}
	summaryKey := conversationPageKey{id: id, tail: summaryWindow, summary: true}
	windowKey := conversationPageKey{id: id, tail: 2}
	if cached, ok := service.cache.get(summaryKey, version); !ok || !reflect.DeepEqual(first, cached) {
		t.Fatalf("cached summary = %+v, %v", cached, ok)
	}
	if cached, ok := service.cache.get(windowKey, version); !ok || !reflect.DeepEqual(window, cached) {
		t.Fatalf("cached window = %+v, %v", cached, ok)
	}
	events[1].Event.Text = "updated reply"
	if _, err := service.db.PublishConversation(ctx, id, ref, local.CollectedPosition{}, events); err != nil {
		t.Fatal(err)
	}
	// An embedded publisher uses SQLite directly, without this daemon's bus.
	current, err := service.Read(ctx, p)
	if err != nil || len(current.Turns) != 1 || current.Turns[0].Key != first.Turns[0].Key ||
		current.Turns[0].Reply != "updated reply" {
		t.Fatalf("updated summary = %+v, %v", current, err)
	}
	if cached, err := service.Read(ctx, ConversationRead{ID: id, Published: true, Raw: true, Tail: 2}); err != nil ||
		len(cached.Events) != 2 || cached.Events[1].Text != "updated reply" {
		t.Fatalf("updated window = %+v, %v", cached, err)
	}
	events = append(events, local.ConversationEvent{
		Sources: []string{"next"}, Event: engine.Event{Type: engine.TypeUser, Text: "next", Time: at.Add(2 * time.Second)},
	})
	if _, err := service.db.PublishConversation(ctx, id, ref, local.CollectedPosition{}, events); err != nil {
		t.Fatal(err)
	}
	next, err := service.Read(ctx, p)
	if err != nil || len(next.Turns) != 2 || next.Next <= current.Next || next.Turns[0].Key != current.Turns[0].Key {
		t.Fatalf("appended summary = %+v, %v", next, err)
	}
	service.cache.expire(at.Add(6 * time.Minute))
	if len(service.cache.pages) != 0 {
		t.Fatal("expired pages were retained")
	}
}

func TestCollectedRewriteWaitsForQueuedCheckpoint(t *testing.T) {
	d := newMachine(t, nil, "test").d
	d.collection, d.bus = newCollectionQueue(), newBus()
	ctx := t.Context()
	key := local.Key{Engine: "agy", NativeID: "replaced"}
	step := local.Step{
		Path: "/before", Offset: 50, Complete: true,
		Meta: engine.SessionMeta{CWD: "/work"},
	}
	if err := d.commitNative(ctx, key, local.Progress{}, step); err != nil {
		t.Fatal(err)
	}
	drained := make(chan error, 1)
	go func() { drained <- d.collection.drain(ctx, key) }()
	select {
	case <-d.collection.wake:
	case <-time.After(time.Second):
		t.Fatal("rewrite did not request a flush")
	}
	if err := d.flushCollected(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-drained:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("rewrite did not resume after the flush")
	}
	if _, ok := d.collection.progress(key); ok {
		t.Fatal("rewrite would reuse the old checkpoint")
	}
}
