package engine

import (
	"encoding/json"
	"strings"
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
	// The step lines do not repeat the conversation ID; it must be kept from init.
	if !strings.Contains(complete.StreamID, "c1") {
		t.Fatalf("the conversation ID should name the stream: %q", complete.StreamID)
	}
}

// Claude splits one API message into one assistant line per content block, all sharing
// the message ID. The block index therefore has to be counted across those lines, not
// read from each line's (always zero) array position.
func TestClaudeDeltasShareEachBlockStream(t *testing.T) {
	p := claudeParser{deltas: true}
	feed := func(line string) []Event {
		events, _ := p.Feed([]byte(line))
		return events
	}
	feed(`{"type":"system","subtype":"init","session_id":"s"}`)
	feed(`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_1","content":[]}}}`)
	thinking := feed(`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hm"}}}`)
	text := feed(`{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"he"}}}`)
	// Two assistant lines for msg_1, each holding the one block it reports.
	thinkingDone := feed(`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"thinking","thinking":"hm"}]}}`)
	textDone := feed(`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"text","text":"hello"}]}}`)
	if len(text) != 1 || len(thinking) != 1 || len(thinkingDone) != 1 || len(textDone) != 1 {
		t.Fatalf("events = %+v / %+v / %+v / %+v", thinking, text, thinkingDone, textDone)
	}
	if thinking[0].StreamID == "" || thinking[0].StreamID != thinkingDone[0].StreamID {
		t.Fatalf("thinking stream: %q, complete %q", thinking[0].StreamID, thinkingDone[0].StreamID)
	}
	if text[0].StreamID == "" || text[0].StreamID != textDone[0].StreamID {
		t.Fatalf("text stream: %q, complete %q", text[0].StreamID, textDone[0].StreamID)
	}
	if thinking[0].StreamID == text[0].StreamID {
		t.Fatalf("thinking and text share %q", thinking[0].StreamID)
	}
	if !strings.Contains(thinking[0].StreamID, "msg_1") {
		t.Fatalf("the message ID should name the stream: %q", thinking[0].StreamID)
	}

	// A later message without partials must not borrow msg_1's StreamIDs.
	feed(`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_2","content":[]}}}`)
	next := feed(`{"type":"assistant","message":{"id":"msg_2","content":[{"type":"text","text":"again"}]}}`)
	if len(next) != 1 || next[0].StreamID == "" || next[0].StreamID == text[0].StreamID {
		t.Fatalf("next = %+v", next)
	}
}

// A subagent's partials are interleaved with the main message's; they must not reset
// the main stream.
func TestClaudeSkipsSubagentPartials(t *testing.T) {
	p := claudeParser{deltas: true}
	feed := func(line string) []Event {
		events, _ := p.Feed([]byte(line))
		return events
	}
	feed(`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_main","content":[]}}}`)
	main := feed(`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"he"}}}`)
	feed(`{"type":"stream_event","parent_tool_use_id":"tool_1","event":{"type":"message_start","message":{"id":"msg_sub","content":[]}}}`)
	sub := feed(`{"type":"stream_event","parent_tool_use_id":"tool_1","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"sub"}}}`)
	feed(`{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"llo"}}}`)
	done := feed(`{"type":"assistant","message":{"id":"msg_main","content":[{"type":"text","text":"hello"}]}}`)
	if len(sub) != 0 {
		t.Fatalf("subagent delta reached the sink: %+v", sub)
	}
	if len(main) != 1 || len(done) != 1 || main[0].StreamID != done[0].StreamID {
		t.Fatalf("main stream: %+v complete %+v", main, done)
	}
}

// One pi message can carry both thinking and text. They are two streams and must not
// share an ID, or replacing the complete thinking event would drop the text.
func TestPiDeltasShareTheMessageStream(t *testing.T) {
	var got []Event
	turn := &piTurn{
		sink:   Sink{Event: func(e Event) { got = append(got, e) }},
		deltas: true, done: make(chan struct{}), native: "s1",
	}
	// Pi names a message by its millisecond timestamp, not an ID. One message can hold
	// two thinking blocks; each is its own stream, or replacing one would lose the other.
	turn.handle([]byte(`{"type":"message_start","message":{"role":"assistant","timestamp":1794060351972}}`))
	turn.handle([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"hm"}}`))
	turn.handle([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":1,"delta":"second"}}`))
	turn.handle([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":2,"delta":"he"}}`))
	turn.handle([]byte(`{"type":"message_end","message":{"role":"assistant","timestamp":1794060351972,"content":[{"type":"thinking","thinking":"hm"},{"type":"thinking","thinking":"second"},{"type":"text","text":"hello"}]}}`))
	if len(got) != 6 {
		t.Fatalf("events = %+v", got)
	}
	done := got[3:]
	if got[0].Type != TypeThinkingDelta || got[1].Type != TypeThinkingDelta || got[2].Type != TypeAssistantDelta {
		t.Fatalf("deltas = %+v", got[:3])
	}
	if done[0].Type != TypeThinking || done[1].Type != TypeThinking || done[2].Type != TypeAssistant {
		t.Fatalf("complete = %+v", done)
	}
	for i := range 2 {
		if got[i].StreamID == "" || got[i].StreamID != done[i].StreamID {
			t.Fatalf("thinking %d stream: %q, complete %q", i, got[i].StreamID, done[i].StreamID)
		}
	}
	if got[0].StreamID == got[1].StreamID {
		t.Fatalf("two thinking blocks share %q", got[0].StreamID)
	}
	if got[2].StreamID == "" || got[2].StreamID != done[2].StreamID {
		t.Fatalf("text stream: %q, complete %q", got[2].StreamID, done[2].StreamID)
	}
	for _, id := range []string{got[0].StreamID, got[2].StreamID} {
		if !strings.Contains(id, "1794060351972") {
			t.Fatalf("the message timestamp should name the stream: %q", id)
		}
	}

	// After message_end, a message that never started must not borrow the old ID.
	var later []Event
	turn.sink = Sink{Event: func(e Event) { later = append(later, e) }}
	turn.handle([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"x"}}`))
	if len(later) != 1 || later[0].StreamID != "" {
		t.Fatalf("after the message = %+v", later)
	}

	// A user or tool message does not take a stream number.
	var ignored []Event
	turn.sink = Sink{Event: func(e Event) { ignored = append(ignored, e) }}
	turn.handle([]byte(`{"type":"message_start","message":{"role":"user","content":"hi"}}`))
	turn.handle([]byte(`{"type":"message_end","message":{"role":"user","content":"hi"}}`))
	if len(ignored) != 0 {
		t.Fatalf("user message = %+v", ignored)
	}

	// Without Deltas the complete message is the only event, with no StreamID.
	var plain []Event
	turn = &piTurn{sink: Sink{Event: func(e Event) { plain = append(plain, e) }}, done: make(chan struct{})}
	turn.handle([]byte(`{"type":"message_start","message":{"id":"m2","role":"assistant"}}`))
	turn.handle([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"he"}}`))
	turn.handle([]byte(`{"type":"message_end","message":{"id":"m2","role":"assistant","content":[{"type":"text","text":"hello"}]}}`))
	if len(plain) != 1 || plain[0].Type != TypeAssistant || plain[0].StreamID != "" {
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
	// The raw reasoning text is not forwarded: item/completed reports the summary.
	turn.notify(note("item/reasoning/textDelta", `{"threadId":"t1","turnId":"u1","itemId":"i2","delta":"raw"}`))
	turn.notify(note("item/completed", `{"threadId":"t1","turnId":"u1","item":{"id":"i2","type":"reasoning","summary":["hm"]}}`))
	turn.notify(note("item/completed", `{"threadId":"t1","turnId":"u1","item":{"id":"i1","type":"agentMessage","text":"hello"}}`))
	if len(got) != 4 {
		t.Fatalf("events = %+v", got)
	}
	if got[0].Type != TypeAssistantDelta || got[1].Type != TypeThinkingDelta || got[2].Type != TypeThinking || got[3].Type != TypeAssistant {
		t.Fatalf("events = %+v", got)
	}
	if got[0].StreamID == "" || got[0].StreamID != got[3].StreamID {
		t.Fatalf("stream IDs = %q / %q", got[0].StreamID, got[3].StreamID)
	}
	if got[1].StreamID == "" || got[1].StreamID != got[2].StreamID || got[1].StreamID == got[0].StreamID {
		t.Fatalf("thinking stream IDs = %q / %q", got[1].StreamID, got[2].StreamID)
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

// Names that mean different things in different CLIs are mapped by the driver, not by
// the common table.
func TestDriverToolKinds(t *testing.T) {
	cases := []struct {
		d    Driver
		tool string
		kind string
	}{
		{claudeDriver{}, "Bash", ToolKindShell},
		{claudeDriver{}, "WebFetch", ToolKindWeb},
		{claudeDriver{}, "mcp__server__do", ToolKindOther},
		{codexDriver{}, "commandExecution", ToolKindShell},
		{codexDriver{}, "fileChange", ToolKindEdit},
		{piDriver{}, "find", ToolKindSearch},
		{piDriver{}, "ls", ToolKindOther},
		{agyDriver{}, "run", ToolKindShell},
		{agyDriver{}, "run_command", ToolKindShell},
		{agyDriver{}, "read_file", ToolKindRead},
		{agyDriver{}, "edit", ToolKindEdit},
		// The common table deliberately does not guess these.
		{agyDriver{}, "create", ToolKindOther},
	}
	for _, c := range cases {
		if got := toolUseFor(c.d, c.tool, "id", json.RawMessage(`{"command":"x"}`)).Kind; got != c.kind {
			t.Errorf("%s/%s = %q, want %q", c.d.ID(), c.tool, got, c.kind)
		}
	}
}

// Agy's tool names are mapped by its own driver, so a shell step gets the shell kind
// even though the common table leaves "run" alone.
func TestAgyToolUseGetsItsKind(t *testing.T) {
	a := agyParser{started: map[int]bool{}}
	events, _ := a.Feed([]byte(`{"event":"step_update","step_update":{"step_index":1,"step_type":"tool","tool_name":"run_command","state":"RUNNING","tool_info":{"parameters":{"command":"ls -la"}}}}`))
	if len(events) != 1 || events[0].Type != TypeToolUse {
		t.Fatalf("events = %+v", events)
	}
	if events[0].Tool != "run_command" || events[0].Kind != ToolKindShell {
		t.Fatalf("tool_use = %+v", events[0])
	}
}

// A command item keeps the tool name Codex's own rollout transcript uses, so a live
// tool_use and a collected one agree; the kind comes from the driver's mapping.
func TestCodexCommandUsesTheRolloutToolName(t *testing.T) {
	var got []Event
	ct := &codexTurn{sink: Sink{Event: func(e Event) { got = append(got, e) }}, threadID: "t1", started: make(chan struct{}), done: make(chan struct{})}
	ct.setTurn("u1")
	ct.notify(codexNotification{method: "item/started", params: json.RawMessage(`{"threadId":"t1","turnId":"u1","item":{"id":"i1","type":"commandExecution","command":"ls -la"}}`)})
	ct.notify(codexNotification{method: "item/completed", params: json.RawMessage(`{"threadId":"t1","turnId":"u1","item":{"id":"i1","type":"commandExecution","status":"completed","aggregatedOutput":"ok"}}`)})
	if len(got) != 2 {
		t.Fatalf("events = %+v", got)
	}
	use := got[0]
	if use.Type != TypeToolUse || use.Tool != "shell" || use.Summary != "ls -la" || use.Kind != ToolKindShell {
		t.Fatalf("tool_use = %+v", use)
	}
	if result := got[1]; result.Type != TypeToolResult || result.Tool != "shell" || result.CallID != "i1" {
		t.Fatalf("tool_result = %+v", result)
	}
}

// A tool_result is correlated to its call by CallID; it carries no Kind, so the field
// means the same thing whichever CLI produced the transcript.
func TestToolResultsCarryNoKind(t *testing.T) {
	var got []Event
	turn := &piTurn{sink: Sink{Event: func(e Event) { got = append(got, e) }}, done: make(chan struct{})}
	turn.handle([]byte(`{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":"ok"}`))
	if len(got) != 1 || got[0].Type != TypeToolResult || got[0].Kind != "" || got[0].CallID != "c1" {
		t.Fatalf("pi = %+v", got)
	}

	var codexEvents []Event
	ct := &codexTurn{sink: Sink{Event: func(e Event) { codexEvents = append(codexEvents, e) }}, threadID: "t1", started: make(chan struct{}), done: make(chan struct{})}
	ct.setTurn("u1")
	ct.notify(codexNotification{method: "item/completed", params: json.RawMessage(`{"threadId":"t1","turnId":"u1","item":{"id":"i1","type":"commandExecution","status":"completed","aggregatedOutput":"ok"}}`)})
	if len(codexEvents) != 1 || codexEvents[0].Type != TypeToolResult || codexEvents[0].Kind != "" {
		t.Fatalf("codex = %+v", codexEvents)
	}

	p := claudeParser{}
	events, _ := p.Feed([]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c1","content":"ok"}]}}`))
	if len(events) != 1 || events[0].Type != TypeToolResult || events[0].Kind != "" {
		t.Fatalf("claude = %+v", events)
	}

	a := agyParser{started: map[int]bool{}}
	events, _ = a.Feed([]byte(`{"event":"step_update","step_update":{"step_index":1,"step_type":"tool","tool_name":"run","state":"DONE","tool_info":{"output":"ok"}}}`))
	for _, event := range events {
		if event.Type == TypeToolResult && (event.Kind != "" || event.CallID == "") {
			t.Fatalf("agy = %+v", event)
		}
	}
}

// start with deltas returns the live delta events, while the joined message still
// reaches the transcript and has no single Raw line to point at.
func TestAgyStartReportsDeltas(t *testing.T) {
	for _, mode := range []string{"ok", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t, agyDriver{}, mode)
			req := h.request(false)
			req.Deltas = true
			o := h.run(req)
			if o.result.Err != nil {
				t.Fatal(o.result.Err)
			}
			var delta, complete *Event
			for i := range o.events {
				if o.events[i].Text != fakeProcess {
					continue
				}
				switch o.events[i].Type {
				case TypeAssistantDelta:
					delta = &o.events[i]
				case TypeAssistant:
					complete = &o.events[i]
				}
			}
			if delta == nil || complete == nil || complete.StreamID != delta.StreamID || len(complete.Raw) != 0 {
				t.Fatalf("complete = %+v, delta = %+v", complete, delta)
			}
		})
	}
}
