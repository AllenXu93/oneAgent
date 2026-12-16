package engine

import (
	"strings"
	"testing"
)

func feedAgy(t *testing.T, lines ...string) (*agyParser, []Event) {
	t.Helper()
	p := &agyParser{started: map[int]bool{}}
	var all []Event
	for _, line := range lines {
		events, _ := p.Feed([]byte(line))
		all = append(all, events...)
	}
	return p, all
}

// agy reports a tool's own output, and a failed command's text comes with it. The same
// step may report DONE more than once.
func TestAgyParserKeepsToolOutputOnce(t *testing.T) {
	_, events := feedAgy(t,
		`{"event":"step_update","step_update":{"step_index":2,"step_type":"tool","tool_name":"run_command","state":"ACTIVE"}}`,
		`{"event":"step_update","step_update":{"step_index":2,"step_type":"tool","tool_name":"run_command","state":"DONE","tool_info":{"output":"Command exited with code 1.\nls: /no/such/path: No such file or directory"}}}`,
		`{"event":"step_update","step_update":{"step_index":2,"step_type":"tool","tool_name":"run_command","state":"DONE","tool_info":{"output":"repeated"}}}`,
	)
	var results, uses []Event
	for _, event := range events {
		switch event.Type {
		case TypeToolResult:
			results = append(results, event)
		case TypeToolUse:
			uses = append(uses, event)
		}
	}
	if len(uses) != 1 || len(results) != 1 {
		t.Fatalf("uses = %+v, results = %+v", uses, results)
	}
	// agy sends no error field for a non-zero exit; its output is the failure's word.
	if results[0].Tool != "run_command" || !strings.Contains(results[0].Output, "No such file") || !results[0].IsError {
		t.Fatalf("result = %+v", results[0])
	}
}

// Some agy builds prefix a step's output with their own timestamps. The event
// carries only what the tool returned, so the exit code still reads as a failure.
func TestAgyParserStripsToolTimestamps(t *testing.T) {
	_, events := feedAgy(t,
		`{"event":"step_update","step_update":{"step_index":1,"step_type":"tool","tool_name":"run_command","state":"DONE","tool_info":{"output":"Created At: 2026-11-16T21:37:16+08:00\nCompleted At: 2026-11-16T21:37:16+08:00\nCreated At: 2026-11-16T21:37:17+08:00\nCompleted At: 2026-11-16T21:37:17+08:00\nCommand exited with code 1.\nboom"}}}`,
	)
	if len(events) != 2 || events[1].Type != TypeToolResult {
		t.Fatalf("events = %+v", events)
	}
	if events[1].Output != "Command exited with code 1.\nboom" || !events[1].IsError {
		t.Fatalf("result = %+v", events[1])
	}
}

func TestAgyParserCommandExitCode(t *testing.T) {
	for _, tc := range []struct {
		output string
		failed bool
	}{
		{"Command exited with code 1.\n\nCommand output:\nboom", true},
		{"Command exited with code 0.\n\nCommand output:\nok", false},
		{"The command exited with code 2.\nOutput:\nboom", true},
		{"The command exited with code 0.\nOutput:\nok", false},
		{"plain output", false},
	} {
		if got := agyCommandFailed(tc.output); got != tc.failed {
			t.Errorf("agyCommandFailed(%q) = %v", tc.output, got)
		}
	}
}

// A tool's error field, when agy sends one, marks the result and keeps its words.
func TestAgyParserMarksToolError(t *testing.T) {
	_, events := feedAgy(t,
		`{"event":"step_update","step_update":{"step_index":1,"step_type":"tool","tool_name":"edit","state":"DONE","tool_info":{"error":"permission denied"}}}`,
	)
	if len(events) != 2 || events[1].Type != TypeToolResult {
		t.Fatalf("events = %+v", events)
	}
	if !events[1].IsError || events[1].Output != "permission denied" {
		t.Fatalf("result = %+v", events[1])
	}
}

// Agy has no branch flag in print mode; its /fork is interactive-only. A
// branch copies the saved transcript through the selected reply, or through
// the reply before a selected prompt.
func TestAgyPlanForkCopiesThroughTheSavedReply(t *testing.T) {
	lookup := func(m ForkMessage) ForkLookup {
		return func() (ForkMessage, error) { return m, nil }
	}
	plan, err := PlanFork(agyDriver{}, ForkTarget{Kind: ForkAfter, ID: "reply"}, nil)
	if err != nil || plan.CopyThrough != "reply" {
		t.Fatalf("after reply: %+v %v", plan, err)
	}
	plan, err = PlanFork(agyDriver{}, ForkTarget{Kind: ForkBefore, ID: "prompt"},
		lookup(ForkMessage{Role: TypeUser, MessageID: "prompt", PreviousReply: "reply"}))
	if err != nil || plan.CopyThrough != "reply" {
		t.Fatalf("before prompt: %+v %v", plan, err)
	}
	plan, err = PlanFork(agyDriver{}, ForkTarget{Kind: ForkBefore, ID: "first"},
		lookup(ForkMessage{Role: TypeUser, MessageID: "first"}))
	if err != nil || !plan.Fresh || plan.CopyThrough != "" {
		t.Fatalf("first prompt: %+v %v", plan, err)
	}
	if plan, err = PlanFork(agyDriver{}, ForkTarget{Kind: ForkEnd}, nil); err != nil || plan != (ForkPlan{}) {
		t.Fatalf("Agy tip should be a native fork: %+v %v", plan, err)
	}
	if _, err = PlanFork(agyDriver{}, ForkTarget{Kind: ForkBefore, ID: "reply"},
		lookup(ForkMessage{Role: TypeAssistant, MessageID: "reply"})); err == nil {
		t.Fatal("agy branched before an assistant message")
	}
}

// The name can arrive after the step's first update; the call waits for it.
func TestAgyParserWaitsForLateToolName(t *testing.T) {
	_, events := feedAgy(t,
		`{"event":"step_update","step_update":{"step_index":5,"step_type":"tool","state":"ACTIVE","tool_info":{"parameters":{"path":"a"}}}}`,
		`{"event":"step_update","step_update":{"step_index":5,"step_type":"tool","tool_name":"read_file","state":"DONE","tool_info":{"output":"file body"}}}`,
	)
	if len(events) != 2 || events[0].Type != TypeToolUse || events[0].Tool != "read_file" {
		t.Fatalf("events = %+v", events)
	}
	if string(events[0].Input) != `{"path":"a"}` {
		t.Fatalf("input = %s", events[0].Input)
	}
	if events[1].Type != TypeToolResult || events[1].Tool != "read_file" || events[1].Output != "file body" {
		t.Fatalf("result = %+v", events[1])
	}
}

func TestAgyParserResultStatuses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result string
		failed bool
	}{
		{"success", `{"event":"result","result":{"status":"SUCCESS","response":"ok"}}`, false},
		{"completed", `{"event":"result","result":{"status":"COMPLETED","response":"ok"}}`, false},
		{"empty", `{"event":"result","result":{"status":"","response":"ok"}}`, false},
		{"error", `{"event":"result","result":{"status":"ERROR","error":"bad"}}`, true},
		{"error without status", `{"event":"result","result":{"status":"","error":"bad"}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := feedAgy(t, tc.result)
			err := p.Finish(nil).Err
			if tc.failed && err == nil {
				t.Fatal("want failure")
			}
			if !tc.failed && err != nil {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// agy names the model it resolved in its init event; the turn records it even when
// oneagent did not ask for a model, and even when the turn fails.
func TestAgyParserKeepsTheReportedModel(t *testing.T) {
	const init = `{"event":"init","init":{"conversation_id":"c1","model":"gemini-3.8-flash-medium"}}`
	for _, tc := range []struct {
		name, result string
	}{
		{"success", `{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"ok"}}`},
		{"failure", `{"event":"result","result":{"conversation_id":"c1","status":"ERROR","error":"bad"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, events := feedAgy(t, init, tc.result)
			if got := p.Finish(nil).Model; got != "gemini-3.8-flash-medium" {
				t.Fatalf("model = %q", got)
			}
			if tc.name == "success" && (events[0].Type != TypeAssistant || events[0].Text != "ok") {
				t.Fatalf("events = %+v", events)
			}
		})
	}
}

// An agent_response step reports its tokens when it finishes; the transcript gets one
// usage event per step, named with the model agy ran.
func TestAgyParserEmitsStepUsageOnce(t *testing.T) {
	line := `{"event":"step_update","step_update":{"conversation_id":"c1","step_index":7,"step_type":"agent_response","state":"DONE","text_delta":"done","usage":{"input_tokens":900,"output_tokens":20,"thinking_tokens":3,"cache_read_tokens":100,"total_tokens":920}}}`
	_, events := feedAgy(t,
		`{"event":"init","init":{"conversation_id":"c1","model":"gemini-3.8-flash-medium"}}`,
		line, line,
	)
	var usage []Event
	for _, event := range events {
		if event.Type == TypeUsage {
			usage = append(usage, event)
		}
	}
	if len(usage) != 1 || usage[0].Usage == nil {
		t.Fatalf("usage = %+v", usage)
	}
	got := usage[0].Usage
	if got.Model != "gemini-3.8-flash-medium" || got.Input != 900 || got.Output != 20 || got.CacheRead != 100 {
		t.Fatalf("usage = %+v", got)
	}
	if usage[0].UsageID == "" {
		t.Fatal("usage event has no ID")
	}
}
