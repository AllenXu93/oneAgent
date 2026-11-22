package source

import (
	"context"
	"testing"

	"github.com/AllenXu93/oneAgent/daemon"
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

func (conversationWindowStub) Follow(_ context.Context, _ daemon.ConversationFollow, send func(daemon.ConversationUpdate) error) error {
	for _, page := range []daemon.ConversationUpdate{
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

type resultWindowStub struct{ daemonAPI }

func (resultWindowStub) Follow(_ context.Context, _ daemon.ConversationFollow, send func(daemon.ConversationUpdate) error) error {
	for _, page := range []daemon.ConversationUpdate{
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
