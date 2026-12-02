package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const testCodexTurn = "019a0000-0000-7000-8000-000000000001"

func TestCodexForkPointValidation(t *testing.T) {
	point := CodexForkPoint(testCodexTurn)
	if id, ok := ParseCodexForkPoint(point); !ok || id != testCodexTurn {
		t.Fatalf("point = %q, %q %v", point, id, ok)
	}
	for _, value := range []string{"", "turn:1", testCodexTurn, "codex-turn:turn-1", "codex-turn:" + testCodexTurn + "/extra"} {
		if _, ok := ParseCodexForkPoint(value); ok {
			t.Fatalf("accepted %q", value)
		}
	}
}

func TestCodexForkAdoptionRecoversIDBeforeItWasSaved(t *testing.T) {
	h := newHarness(t, codexDriver{}, "hold")
	req := h.request(true)
	req.Resume, req.Fork, req.ForkAt = "source", true, CodexForkPoint(testCodexTurn)
	seen := make(chan struct{})
	first := &outcome{}
	turn, err := h.driver.Start(context.Background(), req, first.sink(func() {
		select {
		case <-seen:
		default:
			close(seen)
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	<-seen
	first.mu.Lock()
	procs := slices.Clone(first.procs)
	first.mu.Unlock()
	if len(procs) != 1 {
		t.Fatalf("procs = %+v", procs)
	}
	// Only Proc reached durable metadata; Resume is still the fork source.
	req.Adopt = &procs[0]
	second := &outcome{}
	adopted, err := h.driver.Start(context.Background(), req, second.sink(nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	result := waitResult(t, adopted)
	waitResult(t, turn)
	if result.Err != nil || result.NativeID != fakeForkID || result.Output != fakeReply || !second.hasText(fakeProcess) {
		t.Fatalf("adopted = %+v events=%+v", result, second.events)
	}
	if !slices.Contains(second.natives, fakeForkID) || slices.Contains(second.natives, "source") {
		t.Fatalf("native IDs = %v", second.natives)
	}
}

func TestCodexForkAdoptionWaitsForValidatedReply(t *testing.T) {
	var natives []string
	tt := &codexTurn{adopting: true, forkSource: "source", started: make(chan struct{}), done: make(chan struct{}), sink: Sink{NativeID: func(id string) { natives = append(natives, id) }}.withDefaults()}
	started := func(thread string) codexNotification {
		params, _ := json.Marshal(map[string]any{"threadId": thread, "turn": map[string]any{"id": testCodexTurn}})
		return codexNotification{method: "turn/started", params: params}
	}
	tt.notify(started("source"))
	tt.notify(started("child-noise"))
	tt.adoptForkReply(rpcIncoming{callID: 42, result: json.RawMessage(`{"thread":{"id":"child-noise"}}`)})
	if tt.threadID != "" || tt.ready || tt.result(Request{Fork: true, Resume: "source"}, nil).NativeID != "" {
		t.Fatal("guessed identity from unrelated traffic")
	}
	// The original thread/fork reply can arrive after the new worker attached.
	tt.adoptForkReply(rpcIncoming{callID: codexForkRequestID, result: json.RawMessage(`{"thread":{"id":"new-fork"}}`)})
	tt.notify(started("source"))
	if tt.ready {
		t.Fatal("accepted source turn after fork reply")
	}
	tt.notify(started("new-fork"))
	if !tt.ready || tt.threadID != "new-fork" || len(natives) != 1 || natives[0] != "new-fork" {
		t.Fatalf("fork not adopted: %+v %v", tt, natives)
	}
	for _, id := range []string{"", "source", " SOURCE "} {
		bad := &codexTurn{adopting: true, forkSource: "source", started: make(chan struct{}), done: make(chan struct{}), sink: Sink{}.withDefaults()}
		result, _ := json.Marshal(map[string]any{"thread": map[string]any{"id": id}})
		bad.adoptForkReply(rpcIncoming{callID: codexForkRequestID, result: result})
		got := bad.result(Request{Fork: true, Resume: "source"}, nil)
		if got.Err == nil || got.NativeID != "" {
			t.Fatalf("unsafe reply %q: %+v", id, got)
		}
	}
}

func TestCodexForkUsesInclusiveNativeBoundary(t *testing.T) {
	h := newHarness(t, codexDriver{}, "ok")
	req := h.request(false)
	req.Resume, req.Fork, req.ForkAt = "source", true, CodexForkPoint(testCodexTurn)
	o := h.run(req)
	if o.result.Err != nil || o.result.NativeID != fakeForkID {
		t.Fatalf("result = %+v", o.result)
	}
	log := h.logged()
	for _, want := range []string{`"method":"thread/fork"`, `"excludeTurns":true`, `"lastTurnId":"` + testCodexTurn + `"`, `"threadId":"source"`, `"threadId":"` + fakeForkID + `"`} {
		if !strings.Contains(log, want) {
			t.Fatalf("missing %s in %s", want, log)
		}
	}
	if strings.Contains(log, `"thread/resume"`) {
		t.Fatalf("resumed source: %s", log)
	}
}

func TestCodexForkFailureNeverStartsOrResumesSource(t *testing.T) {
	for _, mode := range []string{"fork-empty", "fork-source", "fork-reject"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t, codexDriver{}, mode)
			req := h.request(false)
			req.Resume, req.Fork, req.ForkAt = "source", true, CodexForkPoint(testCodexTurn)
			o := h.run(req)
			if o.result.Err == nil || len(o.natives) != 0 {
				t.Fatalf("unsafe result = %+v natives=%v", o.result, o.natives)
			}
			if log := h.logged(); strings.Contains(log, `"thread/resume"`) || strings.Contains(log, `"turn/start"`) {
				t.Fatalf("started after failed fork: %s", log)
			}
		})
	}
}

func TestCodexForkRejectsOldCLIAndForeignBoundary(t *testing.T) {
	for _, value := range []string{"0.169.0", "unknown"} {
		t.Run(value, func(t *testing.T) {
			h := newHarness(t, codexDriver{}, "ok")
			req := h.request(false)
			bin := filepath.Join(t.TempDir(), "codex")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'codex "+value+"'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			req.Bin, req.Resume, req.Fork, req.ForkAt = bin, "source", true, CodexForkPoint(testCodexTurn)
			if o := h.run(req); o.result.Err == nil || !strings.Contains(o.result.Err.Error(), "0.170.0") {
				t.Fatalf("result = %+v", o.result)
			}
		})
	}
	h := newHarness(t, codexDriver{}, "ok")
	req := h.request(false)
	req.Resume, req.Fork, req.ForkAt = "source", true, "claude-message"
	if o := h.run(req); o.result.Err == nil || h.logged() != "" {
		t.Fatalf("foreign point accepted: %+v %s", o.result, h.logged())
	}
}

func TestCodexOnlyFinalRepliesCarryNativeForkPoint(t *testing.T) {
	var events []Event
	tt := &codexTurn{threadID: "thread", turnID: testCodexTurn, sink: Sink{Event: func(e Event) { events = append(events, e) }}}
	meta := SessionMeta{}
	parser := codexSessions{}
	parser.ParseLine([]byte(`{"type":"turn_context","payload":{"turn_id":"`+testCodexTurn+`"}}`), &meta)
	for _, phase := range []string{"commentary", "", "final_answer"} {
		params, _ := json.Marshal(map[string]any{"threadId": "thread", "turnId": testCodexTurn, "item": map[string]any{"type": "agentMessage", "phase": phase, "text": "reply"}})
		tt.handle(codexNotification{method: "item/completed", params: params})
		row, _ := json.Marshal(map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "assistant", "phase": phase, "content": "reply"}})
		parsed, _ := parser.ParseLine(row, &meta)
		want := ""
		if phase == "final_answer" {
			want = CodexForkPoint(testCodexTurn)
		}
		if events[len(events)-1].NativeMessageID != want || len(parsed) != 1 || parsed[0].NativeMessageID != want {
			t.Fatalf("phase %s: live=%+v native=%+v", phase, events, parsed)
		}
	}
}

func TestCodexNoToolsForkProbeDoesNotForkSource(t *testing.T) {
	codexVerified.Clear()
	h := newHarness(t, codexDriver{}, "ok")
	req := h.request(false)
	req.Resume, req.Fork, req.ForkAt, req.NoTools = "source", true, CodexForkPoint(testCodexTurn), true
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	log := h.logged()
	if strings.Count(log, `"method":"thread/fork"`) != 1 || strings.Count(log, `"lastTurnId"`) != 1 {
		t.Fatalf("probe inherited fork: %s", log)
	}
}

func TestCodexNativeTurnSurvivesCollectionCheckpoint(t *testing.T) {
	parser := codexSessions{}
	meta := SessionMeta{}
	parser.ParseLine([]byte(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"`+testCodexTurn+`"}}`), &meta)
	data, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	var restored SessionMeta
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	events, _ := parser.ParseLine([]byte(`{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":"done"}}`), &restored)
	if len(events) != 1 || events[0].NativeMessageID != CodexForkPoint(testCodexTurn) {
		t.Fatalf("checkpoint lost boundary: %+v", events)
	}
	// A new context with no reliable ID must not inherit the previous turn.
	parser.ParseLine([]byte(`{"type":"turn_context","payload":{"model":"test"}}`), &restored)
	events, _ = parser.ParseLine([]byte(`{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":"unknown turn"}}`), &restored)
	if events[0].NativeMessageID != "" {
		t.Fatalf("inherited stale boundary: %+v", events)
	}
}

func TestCodexForkPointPreservesOpenTurnUntilNativeCompletion(t *testing.T) {
	parser := codexSessions{}
	meta := SessionMeta{}
	parser.ParseLine([]byte(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"`+testCodexTurn+`"}}`), &meta)
	events, _ := parser.ParseLine([]byte(`{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":"done"}}`), &meta)
	if len(events) != 1 || events[0].NativeMessageID != CodexForkPoint(testCodexTurn) || meta.State != StateOpen || meta.CodexOpenTurnID != testCodexTurn {
		t.Fatalf("final reply lost native lifecycle or fork point: %+v %+v", events, meta)
	}
	parser.ParseLine([]byte(`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"`+testCodexTurn+`"}}`), &meta)
	if meta.State != StateDone || meta.CodexOpenTurnID != "" || meta.CodexTurnID != testCodexTurn {
		t.Fatalf("native completion lost lifecycle or historical turn ID: %+v", meta)
	}
}
