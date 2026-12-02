package source

import (
	"context"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/daemonapi"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/turnresult"
)

func TestDraftSnapshotAndFinalReplaceTheSameBlock(t *testing.T) {
	window := mergeWindowEvent(nil, engine.Event{Type: engine.TypeAssistantDelta, StreamID: "reply", Text: "hel"})
	window = mergeWindowEvent(window, engine.Event{Type: engine.TypeAssistantDelta, StreamID: "reply", Text: "hell", DeltaSnapshot: true})
	window = mergeWindowEvent(window, engine.Event{Type: engine.TypeAssistantDelta, StreamID: "reply", Text: "o"})
	if len(window) != 1 || window[0].Text != "hello" {
		t.Fatalf("draft: %+v", window)
	}
	window = mergeWindowEvent(window, engine.Event{Type: engine.TypeAssistant, StreamID: "reply", Text: "hello!"})
	window = mergeWindowEvent(window, engine.Event{Type: engine.TypeAssistantDelta, StreamID: "reply", Text: "late"})
	if len(window) != 1 || window[0].Type != engine.TypeAssistant || window[0].Text != "hello!" {
		t.Fatalf("final: %+v", window)
	}
}

type conversationWindowStub struct{ daemonAPI }

func (conversationWindowStub) Follow(_ context.Context, _ daemonapi.ConversationFollow, send func(daemonapi.ConversationUpdate) error) error {
	for _, page := range []daemonapi.ConversationUpdate{
		{Transcript: store.Transcript{HasEarlier: true, Events: []engine.Event{{Type: engine.TypeUser, Text: "recent"}}}},
		{Transcript: store.Transcript{Events: []engine.Event{{Type: engine.TypeAssistantDelta, StreamID: "answer", Text: "live"}}}},
		{Reset: true, Transcript: store.Transcript{Events: []engine.Event{{Type: engine.TypeUser, Text: "oldest"}}}},
	} {
		if err := send(page); err != nil {
			return err
		}
	}
	return nil
}

func TestLiveEventsKeepTheHistoryBoundaryUntilReset(t *testing.T) {
	s := &Sessions{conversations: conversationWindowStub{}}
	var got []bool
	if err := s.FollowWindow(context.Background(), "thread", 200, func(window ConversationWindow) {
		got = append(got, window.HasEarlier)
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || !got[0] || !got[1] || got[2] {
		t.Fatalf("history boundary through live delta and reset: %v", got)
	}
}

// liveWindowStub follows one turn to its end: a delta frame while it runs, a
// terminal frame, and a final read that holds the complete message.
type liveWindowStub struct {
	daemonAPI
	reads int
}

func (s *liveWindowStub) ReadWindow(context.Context, string, int, bool) (store.Transcript, error) {
	s.reads++
	if s.reads == 1 {
		return store.Transcript{
			Status: "in_progress",
			Events: []engine.Event{{Time: time.Now(), Turn: 1, TurnID: "t1", Type: engine.TypeUser, Text: "go"}},
		}, nil
	}
	return store.Transcript{
		Status: "completed",
		Events: []engine.Event{
			{Time: time.Now(), Turn: 1, TurnID: "t1", Type: engine.TypeUser, Text: "go"},
			{Time: time.Now(), Turn: 1, TurnID: "t1", Type: engine.TypeAssistant, Text: "finished"},
		},
	}, nil
}

func (liveWindowStub) Follow(_ context.Context, _ daemonapi.ConversationFollow, send func(daemonapi.ConversationUpdate) error) error {
	pages := []daemonapi.ConversationUpdate{
		{Transcript: store.Transcript{Status: "in_progress", Events: []engine.Event{
			{Time: time.Now(), TurnID: "t1", Type: engine.TypeAssistantDelta, StreamID: "a", Text: "wor"},
		}}},
		{Transcript: store.Transcript{Events: []engine.Event{
			{Time: time.Now(), TurnID: "t1", Type: engine.TypeAssistantDelta, StreamID: "a", Text: "k"},
		}}},
		{Transcript: store.Transcript{Status: "completed"}},
	}
	for _, page := range pages {
		if err := send(page); err != nil {
			return err
		}
	}
	return nil
}

// TestDeltaFramesExtendTheWindowAndTheEndReadsItAgain: a frame of deltas only
// does not rebuild the transcript, and the end of the turn does one final read
// so the finished message is on screen even when the daemon stops pushing.
func TestDeltaFramesExtendTheWindowAndTheEndReadsItAgain(t *testing.T) {
	stub := &liveWindowStub{}
	s := &Sessions{conversations: stub}
	var got []ConversationWindow
	if err := s.FollowWindow(context.Background(), "thread", 200, func(window ConversationWindow) {
		got = append(got, window)
	}); err != nil {
		t.Fatal(err)
	}
	// The initial cached frame, the first frame that syncs the window, a
	// frame of nothing but deltas, the terminal frame, the final read.
	if len(got) != 5 {
		t.Fatalf("frames = %d, want 5: %+v", len(got), got)
	}
	if got[2].Events != nil || len(got[2].Delta) != 1 || got[2].Delta[0].Text != "k" {
		t.Fatalf("delta frame rebuilt the window: %+v", got[2])
	}
	last := got[len(got)-1]
	if len(last.Events) != 2 || last.Events[1].Text != "finished" || last.Status != "completed" {
		t.Fatalf("final read = %+v, want the finished message", last)
	}
	if stub.reads != 2 {
		t.Fatalf("window reads = %d, want the cached read and the final one", stub.reads)
	}
}

type resultWindowStub struct{ daemonAPI }

func (resultWindowStub) Follow(_ context.Context, _ daemonapi.ConversationFollow, send func(daemonapi.ConversationUpdate) error) error {
	for _, page := range []daemonapi.ConversationUpdate{
		{Results: []turnresult.Update{{TurnID: "turn_before_history"}}},
		{Transcript: store.Transcript{Session: "thread", HasEarlier: true, Events: []engine.Event{{Type: engine.TypeUser, Text: "recent"}}}},
		{Results: []turnresult.Update{{TurnID: "turn_after_history"}}},
		{Transcript: store.Transcript{Session: "thread", Events: []engine.Event{{Type: engine.TypeAssistant, Text: "answer"}}}},
	} {
		if err := send(page); err != nil {
			return err
		}
	}
	return nil
}

func TestResultOnlyFramesDoNotReplaceTheHistoryWindow(t *testing.T) {
	s := &Sessions{conversations: resultWindowStub{}}
	var got []ConversationWindow
	if err := s.FollowWindow(context.Background(), "thread", 200, func(window ConversationWindow) {
		got = append(got, window)
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || len(got[0].Results) != 1 || got[0].Events != nil ||
		len(got[2].Results) != 1 || got[2].Events != nil || !got[3].HasEarlier || len(got[3].Events) != 2 {
		t.Fatalf("result-only frame disturbed loaded messages: %+v", got)
	}
}
