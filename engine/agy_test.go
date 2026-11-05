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

func TestAgyParserCommandExitCode(t *testing.T) {
	for _, tc := range []struct {
		output string
		failed bool
	}{
		{"Command exited with code 1.\n\nCommand output:\nboom", true},
		{"Command exited with code 0.\n\nCommand output:\nok", false},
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
