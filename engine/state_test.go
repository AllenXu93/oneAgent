package engine

import "testing"

// stateAfter feeds lines to a driver's session reader and returns the state after each.
func stateAfter(t *testing.T, id string, lines []string) []string {
	t.Helper()
	d, err := Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	var meta SessionMeta
	states := make([]string, len(lines))
	for i, line := range lines {
		d.Sessions().ParseLine([]byte(line), &meta)
		states[i] = meta.State
	}
	return states
}

func TestSessionStates(t *testing.T) {
	cases := map[string]struct {
		lines []string
		want  []string
	}{
		"claude": {
			lines: []string{
				`{"type":"user","message":{"content":"fix it"}}`,
				`{"type":"assistant","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"t","name":"Bash","input":{}}]}}`,
				`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t","content":"ok"}]}}`,
				`{"type":"assistant","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"q","name":"AskUserQuestion","input":{}}]}}`,
				`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"q","content":"A"}]}}`,
				`{"type":"assistant","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}`,
				`{"type":"system","subtype":"turn_duration"}`,
				`{"type":"user","message":{"content":"again"}}`,
				`{"type":"assistant","isSidechain":true,"message":{"stop_reason":"end_turn","content":[{"type":"text","text":"sub"}]}}`,
				`{"type":"assistant","isApiErrorMessage":true,"message":{"stop_reason":"stop_sequence","content":[{"type":"text","text":"API Error"}]}}`,
				`{"type":"user","message":{"content":"[Request interrupted by user]"}}`,
			},
			want: []string{"open", "open", "open", "asking", "open", "done", "done", "open", "open", "failed", "done"},
		},
		"codex": {
			lines: []string{
				`{"type":"event_msg","payload":{"type":"task_started"}}`,
				`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"text":"hi"}]}}`,
				`{"type":"response_item","payload":{"type":"function_call","name":"shell","call_id":"c","arguments":"{}"}}`,
				`{"type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":"x"}}`,
				`{"type":"response_item","payload":{"type":"function_call","name":"request_user_input","call_id":"d","arguments":"{}"}}`,
				`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"text":"ok"}]}}`,
				`{"type":"event_msg","payload":{"type":"task_complete"}}`,
				`{"type":"event_msg","payload":{"type":"error"}}`,
			},
			want: []string{"open", "open", "open", "open", "asking", "done", "done", "failed"},
		},
		"pi": {
			lines: []string{
				`{"type":"message","message":{"role":"user","content":"hi"}}`,
				`{"type":"message","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"toolCall","id":"t","name":"bash","arguments":{}}]}}`,
				`{"type":"message","message":{"role":"toolResult","toolCallId":"t","content":"x"}}`,
				`{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"ok"}]}}`,
				`{"type":"message","message":{"role":"assistant","stopReason":"error","errorMessage":"429","content":[]}}`,
			},
			want: []string{"open", "open", "open", "done", "failed"},
		},
		"agy": {
			lines: []string{
				`{"source":"USER_EXPLICIT","content":"hi"}`,
				`{"source":"MODEL","thinking":"hm"}`,
				`{"source":"MODEL","content":"looking","tool_calls":[{"name":"view","args":{}}]}`,
				`{"source":"SYSTEM","type":"VIEW_FILE","content":"body"}`,
				`{"source":"MODEL","content":"done"}`,
			},
			want: []string{"open", "open", "open", "open", "done"},
		},
	}
	for id, c := range cases {
		t.Run(id, func(t *testing.T) {
			got := stateAfter(t, id, c.lines)
			for i := range c.want {
				if got[i] != c.want[i] {
					t.Fatalf("after line %d (%s): state %q, want %q\nall: %q", i, c.lines[i], got[i], c.want[i], got)
				}
			}
		})
	}
}

// A local command answers without a model, so nothing is still running after it.
func TestClaudeLocalCommandEndsTheTurn(t *testing.T) {
	var meta SessionMeta
	files := claudeSessions{}
	files.ParseLine([]byte(`{"type":"user","message":{"content":"<command-name>/usage</command-name>"}}`), &meta)
	files.ParseLine([]byte(`{"type":"system","subtype":"local_command","content":"<local-command-stdout>x</local-command-stdout>"}`), &meta)
	if meta.State != StateDone {
		t.Fatalf("State = %q", meta.State)
	}
}
