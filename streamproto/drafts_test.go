package streamproto

import (
	"reflect"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
)

func TestDraftPatches(t *testing.T) {
	var sent, received DraftState
	events := []engine.Event{
		{Type: engine.TypeThinkingDelta, StreamID: "a", Text: "准备"},
		{Type: engine.TypeAssistantDelta, StreamID: "b", Text: "回答"},
	}
	step := func(snapshot bool) {
		t.Helper()
		frame, next := sent.Encode(Message{Type: TypeDrafts, Events: events})
		if snapshot != (frame.DraftBase == 0) {
			t.Fatalf("snapshot=%v, frame=%+v", snapshot, frame)
		}
		if !snapshot && (len(frame.Events) != 0 || frame.Appends[0] != "" || frame.Appends[1] != "中文🌲") {
			t.Fatalf("sent more than the suffix: %+v", frame)
		}
		decoded, err := received.Apply(frame)
		if err != nil || !reflect.DeepEqual(decoded.Events, events) {
			t.Fatalf("restored %+v, err=%v", decoded.Events, err)
		}
		sent, received = next, decoded
	}
	step(true)
	initial := received.Events
	for i := 1; i <= draftCheckpoint; i++ {
		events[1].Text += "中文🌲"
		step(i == draftCheckpoint)
	}
	if initial[1].Text != "回答" {
		t.Fatal("previous snapshot mutated")
	}
	events[1].Text = "改写"
	step(true)
	events[1].TurnID = "another"
	step(true)
	events[1].StreamID = "c"
	step(true)
	events = nil
	step(true)
}

func TestDraftRejectsGapsAndOverflow(t *testing.T) {
	state := DraftState{seq: 7, Events: []engine.Event{{Type: engine.TypeAssistantDelta, StreamID: "a", Text: "a"}}}
	for _, frame := range []Message{
		{DraftBase: 6, DraftSeq: 7, Appends: []string{"b"}},
		{DraftBase: 7, DraftSeq: 9, Appends: []string{"b"}},
		{DraftBase: 7, DraftSeq: 8, Appends: []string{"a", "b"}},
		{DraftBase: 7, DraftSeq: 8, Appends: []string{strings.Repeat("b", MaxDraftText)}},
		{DraftSeq: 1, Events: []engine.Event{{Type: engine.TypeUser, StreamID: "a"}}},
	} {
		if _, err := state.Apply(frame); err == nil {
			t.Fatalf("invalid frame accepted: base=%d", frame.DraftBase)
		}
	}
}
