package engine

import (
	"encoding/json"
	"testing"
)

// The delta and complete events of one message must share a StreamID, so a host can
// replace what it is typing with the whole message.
func TestAgyDeltasShareTheStreamID(t *testing.T) {
	p := agyParser{started: map[int]bool{}, deltas: true}
	lines := []string{
		`{"event":"init","init":{"conversation_id":"c1"}}`,
		`{"event":"step_update","step_update":{"step_index":3,"step_type":"agent_response","text_delta":"he"}}`,
		`{"event":"step_update","step_update":{"step_index":3,"step_type":"agent_response","text_delta":"llo"}}`,
		`{"event":"step_update","step_update":{"step_index":4,"step_type":"tool","tool_name":"run","state":"RUNNING"}}`,
	}
	var all []Event
	for _, line := range lines {
		events, _ := p.Feed([]byte(line))
		all = append(all, events...)
	}
	if len(all) != 4 || all[0].Type != TypeAssistantDelta || all[1].Type != TypeAssistantDelta {
		t.Fatalf("events = %+v", all)
	}
	complete := all[2]
	if complete.Type != TypeAssistant || complete.Text != "hello" || !complete.synthetic {
		t.Fatalf("complete = %+v", complete)
	}
	if complete.StreamID != all[0].StreamID || all[1].StreamID != all[0].StreamID || complete.StreamID == "" {
		t.Fatalf("stream IDs: delta %q/%q complete %q", all[0].StreamID, all[1].StreamID, complete.StreamID)
	}
}

func TestClaudeDeltasShareEachBlockStream(t *testing.T) {
	p := claudeParser{deltas: true}
	feed := func(line string) []Event {
		events, _ := p.Feed([]byte(line))
		return events
	}
	feed(`{"type":"stream_event","session_id":"s","event":{"type":"message_start"}}`)
	text := feed(`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"he"}}}`)
	thinking := feed(`{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"hm"}}}`)
	complete := feed(`{"type":"assistant","message":{"content":[{"type":"text","text":"hello"},{"type":"thinking","thinking":"hm"}]}}`)
	if len(text) != 1 || len(thinking) != 1 || len(complete) != 2 {
		t.Fatalf("events = %+v / %+v / %+v", text, thinking, complete)
	}
	if text[0].StreamID == "" || text[0].StreamID != complete[0].StreamID {
		t.Fatalf("text stream: %q, complete %q", text[0].StreamID, complete[0].StreamID)
	}
	if thinking[0].StreamID == text[0].StreamID || thinking[0].StreamID != complete[1].StreamID {
		t.Fatalf("thinking stream: %q, complete %q", thinking[0].StreamID, complete[1].StreamID)
	}

	// The next message has no partials, so it must not borrow the last StreamID.
	next := feed(`{"type":"assistant","message":{"content":[{"type":"text","text":"again"}]}}`)
	if len(next) != 1 || next[0].StreamID != "" {
		t.Fatalf("next = %+v", next)
	}
}

func TestPiDeltasShareTheMessageStream(t *testing.T) {
	var got []Event
	turn := &piTurn{
		sink:   Sink{Event: func(e Event) { got = append(got, e) }},
		deltas: true, done: make(chan struct{}),
	}
	turn.handle([]byte(`{"type":"message_start"}`))
	turn.handle([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"he"}}`))
	turn.handle([]byte(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"hello"}]}}`))
	if len(got) != 2 || got[0].Type != TypeAssistantDelta || got[1].Type != TypeAssistant {
		t.Fatalf("events = %+v", got)
	}
	if got[0].StreamID == "" || got[0].StreamID != got[1].StreamID {
		t.Fatalf("stream IDs = %q / %q", got[0].StreamID, got[1].StreamID)
	}

	// Without Deltas the complete message is the only event.
	var plain []Event
	turn = &piTurn{sink: Sink{Event: func(e Event) { plain = append(plain, e) }}, done: make(chan struct{})}
	turn.handle([]byte(`{"type":"message_start"}`))
	turn.handle([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"he"}}`))
	turn.handle([]byte(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"hello"}]}}`))
	if len(plain) != 1 || plain[0].Type != TypeAssistant {
		t.Fatalf("events without deltas = %+v", plain)
	}
}

func TestCodexDeltasShareTheItemStream(t *testing.T) {
	var got []Event
	turn := &codexTurn{
		sink:     Sink{Event: func(e Event) { got = append(got, e) }},
		threadID: "t1", deltas: true, started: make(chan struct{}), done: make(chan struct{}),
	}
	note := func(method, params string) codexNotification {
		return codexNotification{method: method, params: json.RawMessage(params)}
	}
	turn.setTurn("u1")
	turn.notify(note("item/agentMessage/delta", `{"threadId":"t1","turnId":"u1","itemId":"i1","delta":"he"}`))
	turn.notify(note("item/reasoning/summaryTextDelta", `{"threadId":"t1","turnId":"u1","itemId":"i2","delta":"hm"}`))
	turn.notify(note("item/completed", `{"threadId":"t1","turnId":"u1","item":{"id":"i1","type":"agentMessage","text":"hello"}}`))
	if len(got) != 3 {
		t.Fatalf("events = %+v", got)
	}
	if got[0].Type != TypeAssistantDelta || got[1].Type != TypeThinkingDelta || got[2].Type != TypeAssistant {
		t.Fatalf("events = %+v", got)
	}
	if got[0].StreamID == "" || got[0].StreamID != got[2].StreamID {
		t.Fatalf("stream IDs = %q / %q", got[0].StreamID, got[2].StreamID)
	}

	// A turn that did not ask for deltas reports only the completed item.
	var plain []Event
	turn = &codexTurn{
		sink:     Sink{Event: func(e Event) { plain = append(plain, e) }},
		threadID: "t1", started: make(chan struct{}), done: make(chan struct{}),
	}
	turn.setTurn("u1")
	turn.notify(note("item/agentMessage/delta", `{"threadId":"t1","turnId":"u1","itemId":"i1","delta":"he"}`))
	turn.notify(note("item/completed", `{"threadId":"t1","turnId":"u1","item":{"id":"i1","type":"agentMessage","text":"hello"}}`))
	if len(plain) != 1 || plain[0].Type != TypeAssistant {
		t.Fatalf("events without deltas = %+v", plain)
	}
}

// A live tool_use carries what Trim would add to the transcript.
func TestToolUseHasKindAndSummary(t *testing.T) {
	cases := []struct{ tool, kind, summary string }{
		{"Bash", ToolKindShell, "git status"},
		{"shell", ToolKindShell, "git status"},
		{"Read", ToolKindRead, "/etc/hosts"},
		{"Grep", ToolKindSearch, "needle ."},
		{"mcp__thing__do", ToolKindOther, "mcp__thing__do git status"},
	}
	for _, c := range cases {
		event := ToolUse(c.tool, "call-1", json.RawMessage(`{"command":"git status","file_path":"/etc/hosts","pattern":"needle","path":".","x":"x"}`))
		if event.Kind != c.kind || event.Summary != c.summary || event.Type != TypeToolUse {
			t.Fatalf("%s = %+v", c.tool, event)
		}
	}
}

// start with deltas returns the live delta events, while the joined message still
// reaches the transcript and has no single Raw line to point at.
func TestAgyStartReportsDeltas(t *testing.T) {
	h := newHarness(t, agyDriver{}, "ok")
	req := h.request(false)
	req.Deltas = true
	o := h.run(req)
	if o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	var delta *Event
	var complete *Event
	for i := range o.events {
		switch o.events[i].Type {
		case TypeAssistantDelta:
			delta = &o.events[i]
		case TypeAssistant:
			complete = &o.events[i]
		}
	}
	if delta == nil || delta.Text != fakeProcess || complete == nil || complete.Text != fakeProcess {
		t.Fatalf("events = %+v", o.events)
	}
	if complete.StreamID != delta.StreamID || len(complete.Raw) != 0 {
		t.Fatalf("complete = %+v, delta = %+v", complete, delta)
	}
}
