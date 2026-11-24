package engine

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestGrokInterjectsRunningTurn(t *testing.T) {
	for _, mode := range []string{"steer", "steer-rejected"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t, grokDriver{}, mode)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			defer os.WriteFile(h.gate, nil, 0600)
			ready := make(chan struct{}, 1)
			turn, err := h.driver.Start(ctx, h.request(false), Sink{Event: func(e Event) {
				if e.Type == TypeToolUse {
					ready <- struct{}{}
				}
			}})
			if err != nil {
				t.Fatal(err)
			}
			if turn.Steer == nil {
				t.Fatal("Grok cannot interject into its running turn")
			}
			select {
			case <-ready:
			case <-ctx.Done():
				t.Fatal("Grok did not start its tool")
			}
			const message = "change course"
			err = turn.Steer(ctx, message)
			if (err == nil) != (mode == "steer") {
				t.Fatalf("interject: %v", err)
			}
			if err := os.WriteFile(h.gate, nil, 0600); err != nil {
				t.Fatal(err)
			}
			result := waitResult(t, turn)
			want := fakeReply
			if mode == "steer" {
				want = message
			}
			if result.Err != nil || result.Output != want {
				t.Fatalf("result = %+v, want %q", result, want)
			}
			if err := turn.Steer(ctx, "too late"); err == nil {
				t.Fatal("interject accepted after the turn completed")
			}
		})
	}
}

func TestGrokModelsTable(t *testing.T) {
	catalog := parseGrokModels([]byte(`
You are logged in with grok.com.

Default model: magpie/grok/grok-4.7

Available models:
  - grok-4.7
  - grok-4.6
  * magpie/grok/grok-4.7 (default)
  - magpie/grok/grok-4.6
Available models are not a row
`))
	if catalog.Source != "cli" || catalog.Default != "grok-4.7" {
		t.Fatalf("catalog = %+v", catalog)
	}
	var ids []string
	for _, model := range catalog.Models {
		ids = append(ids, model.ID)
	}
	if strings.Join(ids, ",") != "grok-4.7,grok-4.6" {
		t.Fatalf("models = %q", ids)
	}
	onlyGateway := parseGrokModels([]byte("  * magpie/grok/grok-4.7 (default)\n"))
	if onlyGateway.Default != grokDirectModel || len(onlyGateway.Models) != 1 || onlyGateway.Models[0].ID != grokDirectModel {
		t.Fatalf("gateway-only catalog = %+v", onlyGateway)
	}
}

func TestGrokNewSessionSkipsGatewayDefault(t *testing.T) {
	d, err := Lookup("grok")
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, d, "ok")
	req := h.request(false)
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	log := h.logged()
	if !strings.Contains(log, `"--model" "grok-4.7"`) || strings.Contains(log, "magpie/") {
		t.Fatalf("new session model:\n%s", log)
	}
	h = newHarness(t, d, "ok")
	req = h.request(false)
	req.Resume = "old-session"
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	if strings.Contains(h.logged(), "--model") {
		t.Fatalf("resume should keep the session model:\n%s", h.logged())
	}
}

func TestGrokOffEffortIsNone(t *testing.T) {
	d, err := Lookup("grok")
	if err != nil {
		t.Fatal(err)
	}
	got, err := MapEffort(d, "off")
	if err != nil || got != "off" {
		t.Fatalf("off -> %q, %v", got, err)
	}
	h := newHarness(t, d, "ok")
	req := h.request(true)
	req.Effort = "off"
	req.SystemPrompt = "be brief"
	req.WorkspaceRules = "run tests"
	req.Resume = "old-session"
	req.Fork = true
	req.Model = "grok-4.7"
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	log := h.logged()
	for _, want := range []string{
		`"--sandbox" "workspace" "agent"`, `"--model" "grok-4.7" "stdio"`,
		`"reasoningEffort":"none"`, `"systemPromptOverride":"be brief"`, `"rules":"run tests"`,
		`"method":"_x.ai/session/fork"`, `"sourceSessionId":"old-session"`,
		`"method":"session/resume"`, `"sessionId":"forked-session"`,
		`"method":"session/prompt"`, `"text":"hello"`,
	} {
		if !strings.Contains(log, want) {
			t.Fatalf("log missing %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, `"-p"`) {
		t.Fatalf("a managed turn should not put the prompt on the command line:\n%s", log)
	}
}

func TestGrokStreamingTurn(t *testing.T) {
	p := &grokParser{}
	var types []string
	feed := func(line string) {
		t.Helper()
		events, id := p.Feed([]byte(line))
		if id != "" && id != "s1" {
			t.Fatalf("id = %q", id)
		}
		for _, event := range events {
			types = append(types, event.Type+":"+event.Text+":"+event.Tool)
		}
	}
	feed(`{"type":"thought","data":"look"}`)
	feed(`{"type":"text","data":"work"}`)
	feed(`{"type":"text","data":"ing"}`)
	feed(`{"type":"tool_call","toolCallId":"c1","toolName":"read_file","rawInput":{"path":"a.go"}}`)
	feed(`{"type":"tool_call_update","toolCallId":"c1","status":"completed","rawOutput":{"content":"package a"}}`)
	feed(`{"type":"text","data":"done"}`)
	feed(`{"type":"usage","messageId":"response","usage":{"input_tokens":3,"output_tokens":4}}`)
	feed(`{"type":"end","stopReason":"end_turn","sessionId":"s1","model":"grok-4.7","usage":{"input_tokens":3,"output_tokens":4}}`)
	result := p.Finish(nil)
	if result.Err != nil || result.Output != "done" || result.Model != "grok-4.7" {
		t.Fatalf("result = %+v", result)
	}
	got := strings.Join(types, " ")
	want := "thinking:look: assistant:working: tool_use::read_file tool_result::read_file assistant:done: usage::"
	if got != want {
		t.Fatalf("events = %q", got)
	}
}

func TestGrokUsageUsesResponseOrRequestIDs(t *testing.T) {
	p := &grokParser{}
	p.Feed([]byte(`{"type":"usage","messageId":"response-1","usage":{"input_tokens":120000,"output_tokens":4}}`))
	p.Feed([]byte(`{"type":"usage","messageId":"response-2","usage":{"input_tokens":100000,"output_tokens":5}}`))
	events, id := p.Feed([]byte(`{"type":"end","sessionId":"session","requestId":"request-1","usage":{"input_tokens":220000,"output_tokens":9},"modelUsage":{"grok-4.7":{}}}`))
	if id != "session" || len(events) != 2 || events[0].UsageID != "response-1" ||
		events[1].UsageID != "response-2" || events[1].Usage.Model != "grok-4.7" {
		t.Fatalf("session = %q, usage = %+v", id, events)
	}

	resumed := &grokParser{}
	resumed.Feed([]byte(`{"type":"usage","messageId":"response-3","usage":{"input_tokens":10}}`))
	events, id = resumed.Feed([]byte(`{"type":"end","sessionId":"session","requestId":"request-2","model":"grok-4.7","usage":{"input_tokens":23}}`))
	if id != "session" || len(events) != 1 || events[0].UsageID != "request-2" || events[0].Usage.Input != 23 {
		t.Fatalf("session = %q, usage = %+v", id, events)
	}
}

func TestGrokSessionTranscript(t *testing.T) {
	d, _ := Lookup("grok")
	files := d.Sessions()
	var meta SessionMeta
	lines := []string{
		`{"type":"system","content":"instructions"}`,
		`{"type":"user","synthetic_reason":"context","content":[{"type":"text","text":"hidden"}]}`,
		`{"type":"user","content":[{"type":"text","text":"hello"}]}`,
		`{"type":"reasoning","summary":[{"type":"summary_text","text":"think"}]}`,
		`{"type":"assistant","content":"hi","model_id":"grok-4.7","reasoning_effort":"high","tool_calls":[{"id":"c1","name":"read_file","arguments":"{\"path\":\"a.go\"}"}]}`,
		`{"type":"tool_result","tool_call_id":"c1","content":"package a"}`,
		`{"type":"assistant","content":"done","model_id":"grok-4.7"}`,
	}
	var types []string
	for _, line := range lines {
		events, _ := files.ParseLine([]byte(line), &meta)
		for _, event := range events {
			types = append(types, event.Type)
		}
	}
	if got := strings.Join(types, " "); got != "user thinking assistant tool_use tool_result assistant" {
		t.Fatalf("types = %q", got)
	}
	if meta.Title != "hello" || meta.Model != "grok-4.7" || meta.Effort != "high" || meta.State != StateDone {
		t.Fatalf("meta = %+v", meta)
	}
}

func TestGrokRejectedSession(t *testing.T) {
	p := &grokParser{}
	p.Feed([]byte(`{"type":"error","message":"No conversation found with session ID: missing"}`))
	result := p.Finish(nil)
	if result.Err == nil || !strings.Contains(result.Err.Error(), "No conversation") {
		t.Fatal(result.Err)
	}
	if ok := grokRejected(result.Err.Error()); !ok {
		t.Fatal("rejection was not recognized")
	}
}
