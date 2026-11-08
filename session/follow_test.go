//go:build darwin || linux

package session

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// collectFollow reads until the channel closes, failing after timeout.
func collectFollow(t *testing.T, ch <-chan FollowItem, timeout time.Duration) []FollowItem {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var items []FollowItem
	for {
		select {
		case item, ok := <-ch:
			if !ok {
				return items
			}
			items = append(items, item)
		case <-timer.C:
			t.Fatalf("follow did not close; read %d items", len(items))
		}
	}
}

// collectN reads n items, failing after timeout.
func collectN(t *testing.T, ch <-chan FollowItem, n int, timeout time.Duration) []FollowItem {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	items := make([]FollowItem, 0, n)
	for len(items) < n {
		select {
		case item, ok := <-ch:
			if !ok {
				t.Fatalf("follow closed after %d of %d items", len(items), n)
			}
			items = append(items, item)
		case <-timer.C:
			t.Fatalf("follow sent %d of %d items", len(items), n)
		}
	}
	return items
}

// Follow replays what Read already has, then continues with what is written later.
func TestFollowReplaysThenContinues(t *testing.T) {
	h := newHarness(t)
	started := h.run("first")
	h.waitFor(started.ID, StatusCompleted)
	read, err := h.manager.Read(context.Background(), ReadParams{ID: started.ID, Raw: true})
	if err != nil {
		t.Fatal(err)
	}

	if _, err = h.send(started.ID, "second"); err != nil {
		t.Fatal(err)
	}
	h.waitForText(started.ID, "echo second")
	h.waitFor(started.ID, StatusCompleted)
	want, err := h.manager.Read(context.Background(), ReadParams{ID: started.ID, Raw: true, After: read.Next})
	if err != nil {
		t.Fatal(err)
	}
	if len(want.Events) == 0 {
		t.Fatal("no events to replay")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := h.manager.Follow(ctx, FollowParams{ID: started.ID, After: read.Next})
	if err != nil {
		t.Fatal(err)
	}
	got := collectN(t, ch, len(want.Events), 5*time.Second)
	for i := range want.Events {
		if !reflect.DeepEqual(got[i].Event, want.Events[i]) {
			t.Fatalf("replayed %d = %+v, want %+v", i, got[i].Event, want.Events[i])
		}
	}
	if last := got[len(got)-1].Cursor; last != want.Next {
		t.Fatalf("cursor after replay = %d, want %d", last, want.Next)
	}

	// The channel keeps following: a new turn arrives without another Follow.
	if _, err = h.send(started.ID, "third"); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case item, ok := <-ch:
			if !ok {
				t.Fatal("follow closed while the session was still running")
			}
			if item.Event.Type == engine.TypeAssistant && item.Event.Text == "echo third" {
				return
			}
		case <-deadline:
			t.Fatal("follow did not deliver the third turn")
		}
	}
}

// A turn ID narrows the subscription and closes it once the turn is over; the result
// is then readable from Turn.
func TestFollowClosesAfterItsTurn(t *testing.T) {
	h := newHarness(t)
	started := h.run("first")
	h.waitFor(started.ID, StatusCompleted)
	ch, err := h.manager.Follow(context.Background(), FollowParams{ID: started.ID, TurnID: started.TurnID})
	if err != nil {
		t.Fatal(err)
	}
	items := collectFollow(t, ch, 5*time.Second)
	if len(items) == 0 {
		t.Fatal("no events")
	}
	found := false
	for _, item := range items {
		if item.Event.TurnID != started.TurnID {
			t.Fatalf("event from another turn: %+v", item.Event)
		}
		if item.Event.Type == engine.TypeAssistant && item.Event.Text == "echo first" {
			found = true
		}
	}
	if !found {
		t.Fatal("the turn's assistant event was not followed")
	}
	result, err := h.manager.Turn(context.Background(), started.ID, started.TurnID)
	if err != nil || result.Status != StatusCompleted {
		t.Fatalf("turn = %+v, %v", result, err)
	}
}

// Deltas reach a follower before the complete event that replaces them, with the same
// StreamID, and they do not move the cursor.
func TestFollowStreamsDeltas(t *testing.T) {
	h := newHarness(t)
	started := h.run("deltas")
	ch, err := h.manager.Follow(context.Background(), FollowParams{
		ID: started.ID, TurnID: started.TurnID, Deltas: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	items := collectFollow(t, ch, 10*time.Second)

	assistant := -1
	for i, item := range items {
		if item.Event.Type == engine.TypeAssistant && item.Event.Text == "hello" {
			assistant = i
		}
	}
	if assistant < 0 {
		t.Fatalf("no complete assistant event: %+v", items)
	}
	var deltas []FollowItem
	for _, item := range items[:assistant] {
		if item.Event.Type == engine.TypeAssistantDelta {
			deltas = append(deltas, item)
		}
	}
	if len(deltas) != 2 || deltas[0].Event.Text != "hel" || deltas[1].Event.Text != "lo" {
		t.Fatalf("deltas = %+v items = %+v", deltas, items)
	}
	if deltas[0].Event.StreamID != "claude:msg-1:0" || deltas[0].Event.StreamID != items[assistant].Event.StreamID {
		t.Fatalf("stream IDs: delta %q, complete %q", deltas[0].Event.StreamID, items[assistant].Event.StreamID)
	}
	if deltas[0].Cursor != deltas[1].Cursor || deltas[0].Cursor > items[assistant].Cursor {
		t.Fatalf("delta cursors %d, %d; complete %d", deltas[0].Cursor, deltas[1].Cursor, items[assistant].Cursor)
	}
	var userCursor int64 = -1
	for _, item := range items[:assistant] {
		if item.Event.Type == engine.TypeUser {
			userCursor = item.Cursor
		}
	}
	if userCursor != deltas[0].Cursor {
		t.Fatalf("deltas advanced the cursor to %d, want %d", deltas[0].Cursor, userCursor)
	}
}

// A follower keeps reading while a killed worker is replaced: persisted events arrive
// once each, from the takeover worker's replay.
func TestFollowSurvivesTakeover(t *testing.T) {
	h := newHarness(t)
	started := h.run("slow")
	ch, err := h.manager.Follow(context.Background(), FollowParams{ID: started.ID, TurnID: started.TurnID})
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var items []FollowItem
	done := make(chan struct{})
	partOne := make(chan struct{})
	go func() {
		defer close(done)
		seen := false
		for item := range ch {
			mu.Lock()
			items = append(items, item)
			mu.Unlock()
			if !seen && item.Event.Type == engine.TypeAssistant && item.Event.Text == "part one" {
				seen = true
				close(partOne)
			}
		}
	}()

	select {
	case <-partOne:
	case <-time.After(10 * time.Second):
		t.Fatal("the first part never arrived")
	}
	session, err := h.manager.Get(context.Background(), started.ID)
	if err != nil || session.WorkerPID == 0 {
		t.Fatalf("session = %+v, %v", session, err)
	}
	if err = syscall.Kill(session.WorkerPID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	// Nothing else touches the session: Follow itself must take it over.
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		session, _ := h.manager.Get(context.Background(), started.ID)
		result, terr := h.manager.Turn(context.Background(), started.ID, started.TurnID)
		log, _ := os.ReadFile(filepath.Join(h.state, started.ID, "worker.log"))
		t.Fatalf("follow did not close after the takeover: session=%+v turn=%+v err=%v log=%s", session, result, terr, log)
	}

	mu.Lock()
	defer mu.Unlock()
	parts := map[string]int{}
	lastSeq := 0
	for _, item := range items {
		if item.Event.Type != engine.TypeAssistant {
			continue
		}
		parts[item.Event.Text]++
		if item.Event.Seq <= lastSeq {
			t.Fatalf("seq %d after %d: %+v", item.Event.Seq, lastSeq, item.Event)
		}
		lastSeq = item.Event.Seq
	}
	if parts["part one"] != 1 || parts["part two"] != 1 {
		t.Fatalf("parts = %+v", parts)
	}
	result, err := h.manager.Turn(context.Background(), started.ID, started.TurnID)
	if err != nil || result.Status != StatusCompleted || result.Output != "ok" {
		t.Fatalf("turn = %+v, %v", result, err)
	}
}

// A transcript that cannot be read ends the subscription with the reason, not as a
// turn that finished.
func TestFollowReportsATranscriptError(t *testing.T) {
	h := newHarness(t)
	started := h.run("first")
	h.waitFor(started.ID, StatusCompleted)
	path := filepath.Join(h.state, started.ID, "events.jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("not json\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	ch, err := h.manager.Follow(context.Background(), FollowParams{ID: started.ID})
	if err != nil {
		t.Fatal(err)
	}
	items := collectFollow(t, ch, 5*time.Second)
	if len(items) == 0 || items[len(items)-1].Err == nil {
		t.Fatalf("items = %+v", items)
	}
	for _, item := range items[:len(items)-1] {
		if item.Err != nil {
			t.Fatalf("error before the last item: %+v", item)
		}
	}
}

// A delta that is published after a tool call must not overtake the tool call: the
// transcript is read to its end before any delta goes out.
func TestFollowKeepsDeltasAfterEarlierEvents(t *testing.T) {
	h := newHarness(t)
	started := h.run("deltas-after-tool")
	ch, err := h.manager.Follow(context.Background(), FollowParams{
		ID: started.ID, TurnID: started.TurnID, Deltas: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	items := collectFollow(t, ch, 10*time.Second)
	tool, delta := -1, -1
	for i, item := range items {
		switch {
		case item.Event.Type == engine.TypeToolUse && item.Event.Tool == "Bash":
			tool = i
		case item.Event.Type == engine.TypeAssistantDelta && item.Event.Text == "after":
			delta = i
		}
	}
	if tool < 0 || delta < 0 {
		t.Fatalf("tool %d, delta %d: %+v", tool, delta, items)
	}
	if tool > delta {
		t.Fatalf("the tool call at %d came after the delta at %d", tool, delta)
	}
}
