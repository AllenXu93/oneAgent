package engine

import (
	"bytes"
	"testing"
)

func TestContextSnapshotCodexUsesLastCall(t *testing.T) {
	var meta SessionMeta
	events, _ := (codexSessions{}).ParseLine([]byte(`{"type":"event_msg","payload":{"type":"token_count","info":{"model":"m","model_context_window":272000,"total_token_usage":{"input_tokens":200000,"output_tokens":5000},"last_token_usage":{"input_tokens":10000,"cached_input_tokens":8000,"output_tokens":200}}}}`), &meta)
	if len(events) != 1 || events[0].Usage == nil || events[0].Usage.Input != 200000 {
		t.Fatalf("billing usage changed: %+v", events)
	}
	s, ok := events[0].ContextSnapshot()
	if !ok || s.Tokens != 10200 || s.Window != 272000 || s.Model != "m" {
		t.Fatalf("wrong context %+v", s)
	}
}

func TestContextSnapshotClaude(t *testing.T) {
	var parser claudeParser
	parser.Feed([]byte(`{"type":"system","subtype":"init","mcp_servers":[{"name":"docs","status":"connected","url":"private"}]}`))
	parser.Feed([]byte(`{"type":"assistant","message":{"id":"a","model":"m","usage":{"input_tokens":2,"cache_read_input_tokens":100,"cache_creation_input_tokens":8,"output_tokens":3},"content":[{"type":"text","text":"done"}]}}`))
	parser.Feed([]byte(`{"type":"assistant","parent_tool_use_id":"sub","message":{"model":"other","usage":{"input_tokens":9000}}}`))
	events, _ := parser.Feed([]byte(`{"type":"result","subtype":"success","modelUsage":{"m":{"contextWindow":200000}}}`))
	for _, e := range events {
		if s, ok := e.ContextSnapshot(); ok {
			if e.Usage != nil || s.Tokens != 113 || s.Window != 200000 || len(s.Servers) != 1 || s.Servers[0].Name != "docs" || bytes.Contains(e.Input, []byte("private")) {
				t.Fatalf("unexpected sample %s", e.Input)
			}
			return
		}
	}
	t.Fatal("missing Claude snapshot")
}

func TestContextSnapshotPi(t *testing.T) {
	turn := piTurn{windowModel: "m", window: 128000}
	var got ContextSnapshot
	turn.message([]byte(`{"role":"assistant","model":"m","usage":{"input":10,"cacheRead":90,"output":20,"totalTokens":120}}`), func(e Event) {
		if s, ok := e.ContextSnapshot(); ok {
			got = s
		}
	})
	if got.Tokens != 120 || got.Window != 128000 {
		t.Fatalf("wrong Pi context %+v", got)
	}
}

func TestContextSnapshotLiveCodex(t *testing.T) {
	var events []Event
	turn := codexTurn{threadID: "main", turnID: "turn", sink: Sink{Event: func(e Event) { events = append(events, e) }}}
	for _, id := range []string{"child", "main"} {
		turn.handle(codexNotification{method: "thread/tokenUsage/updated", params: []byte(`{"threadId":"` + id + `","turnId":"turn","tokenUsage":{"last":{"inputTokens":900,"outputTokens":10,"totalTokens":910},"modelContextWindow":5000}}`)})
	}
	turn.handle(codexNotification{method: "item/started", params: []byte(`{"threadId":"main","turnId":"turn","item":{"type":"mcpToolCall","id":"tool","tool":"lookup","server":"docs"}}`)})
	if len(events) != 2 || events[1].Tool != "mcp__docs__lookup" {
		t.Fatalf("unexpected events %+v", events)
	}
	if s, ok := events[0].ContextSnapshot(); !ok || s.Tokens != 910 || s.Window != 5000 || events[0].Usage != nil {
		t.Fatalf("incorrect live usage %+v", events[0])
	}
}

func TestContextSnapshotAgyACP(t *testing.T) {
	var events []Event
	turn := agyACPTurn{
		active: agyFirstPrompt,
		state:  agyACPState{Session: "s1", Model: "gemini-4-neon", Key: "k1"},
		sink:   Sink{Event: func(e Event) { events = append(events, e) }},
	}
	turn.notify("session/update", []byte(`{"sessionId":"s1","update":{"sessionUpdate":"usage_update","used":183733,"size":512000}}`), nil)
	if len(events) != 1 {
		t.Fatalf("events = %+v, want 1 snapshot", events)
	}
	s, ok := events[0].ContextSnapshot()
	if !ok || s.Tokens != 183733 || s.Window != 512000 || s.Model != "gemini-4-neon" || events[0].Usage != nil {
		t.Fatalf("bad agy live snapshot %+v %+v", s, events[0])
	}
	// promptResult keeps billing usage intact while attaching the measured context occupancy.
	turn.promptResult(turn.state, rpcIncoming{
		callID: agyFirstPrompt,
		result: []byte(`{"stopReason":"end_turn","usage":{"inputTokens":900000,"outputTokens":2000,"cachedReadTokens":100000}}`),
	})
	if len(events) != 2 || events[1].Usage == nil || events[1].Usage.Input != 900000 {
		t.Fatalf("billing usage broken: %+v", events)
	}
	endSnap, ok := events[1].ContextSnapshot()
	if !ok || endSnap.Tokens != 183733 || endSnap.Window != 512000 || endSnap.Model != "gemini-4-neon" {
		t.Fatalf("end snapshot = %+v (ok=%v)", endSnap, ok)
	}
}

func TestAgyPromptWithoutWindowUpdateDoesNotReusePreviousGauge(t *testing.T) {
	var events []Event
	turn := agyACPTurn{
		active: agyFirstPrompt,
		state:  agyACPState{Session: "s1", Model: "gemini-4-neon", Key: "k1"},
		sink:   Sink{Event: func(e Event) { events = append(events, e) }},
	}
	turn.notify("session/update", []byte(`{"sessionId":"s1","update":{"sessionUpdate":"usage_update","used":20000,"size":512000}}`), nil)
	turn.active++
	turn.promptResult(turn.state, rpcIncoming{
		callID: turn.active,
		result: []byte(`{"stopReason":"end_turn","usage":{"inputTokens":50000}}`),
	})
	e := events[len(events)-1]
	if sample, ok := e.ContextSnapshot(); ok || e.Usage == nil || e.Usage.Input != 50000 {
		t.Fatalf("new prompt inherited the old gauge: %+v, usage %+v", sample, e.Usage)
	}
}
