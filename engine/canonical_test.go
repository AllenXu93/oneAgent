package engine

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestCanonicalizeAssignsTurnsAndToolFields(t *testing.T) {
	input, _ := json.Marshal(map[string]any{
		"file_path":  "pricing/pricing.go",
		"old_string": "old",
		"new_string": "new",
	})
	events := Canonicalize([]Event{
		{Type: TypeNotice, Text: "model: x"},
		{Type: TypeUser, Text: "first"},
		{Type: TypeAssistant, Text: "one"},
		{Type: TypeToolUse, Tool: "Edit", Input: input},
		{Type: TypeToolResult, Tool: "Edit", Output: "ok"},
		{Type: TypeUser, Text: "second"},
		{Type: TypeAssistant, Text: "two"},
	})

	if len(events) != 7 {
		t.Fatalf("events = %d", len(events))
	}
	if events[0].TurnID != "c1" || events[1].TurnID != "c1" || events[5].TurnID != "c2" {
		t.Fatalf("turn ids = %q %q %q, want c1 c1 c2", events[0].TurnID, events[1].TurnID, events[5].TurnID)
	}
	if events[6].TurnID != "c2" || events[0].Turn != 1 || events[6].Turn != 2 {
		t.Fatalf("turn numbers = %d %d, want 1 2", events[0].Turn, events[6].Turn)
	}

	call := events[3]
	if call.Kind != ToolKindEdit || call.Summary != "pricing/pricing.go" {
		t.Fatalf("tool = %q %q, want edit and the path", call.Kind, call.Summary)
	}
	if call.Path != "pricing/pricing.go" || call.OldText != "old" || call.NewText != "new" {
		t.Fatalf("tool fields = %+v", call)
	}
	if call.CallID == "" {
		t.Fatal("a tool without a call id must get one")
	}
	if result := events[4]; result.CallID != call.CallID {
		t.Fatalf("result call id = %q, want %q", result.CallID, call.CallID)
	}
}

func TestCanonicalizeKeepsRecordedTurns(t *testing.T) {
	events := Canonicalize([]Event{
		{Turn: 7, TurnID: "turn-7", Type: TypeUser, Text: "hi"},
		{Turn: 7, TurnID: "turn-7", Type: TypeAssistant, Text: "hello"},
		{Turn: 8, TurnID: "turn-8", Type: TypeUser, Text: "again"},
	})
	if events[0].TurnID != "turn-7" || events[1].TurnID != "turn-7" || events[2].TurnID != "turn-8" {
		t.Fatalf("turn ids = %q %q %q", events[0].TurnID, events[1].TurnID, events[2].TurnID)
	}
	if events[0].Turn != 7 || events[2].Turn != 8 {
		t.Fatalf("turn numbers = %d %d", events[0].Turn, events[2].Turn)
	}
}

// A managed run merged into a native transcript numbers its own turns from 1.
// Adopting that number would rewind the native counter, so the prompts after
// the managed turn would reuse c2, c3 ... and a view keyed by turn id would
// fold a turn from days earlier into the same turn.
func TestCanonicalizeDoesNotRewindTurnsAcrossSources(t *testing.T) {
	events := Canonicalize([]Event{
		{Type: TypeUser, Text: "native one"},
		{Type: TypeAssistant, Text: "a"},
		{Type: TypeUser, Text: "native two"},
		{Type: TypeAssistant, Text: "b"},
		{Type: TypeUser, Text: "native three"},
		{Turn: 1, TurnID: "turn-managed", Type: TypeUser, Text: "managed"},
		{Turn: 1, TurnID: "turn-managed", Type: TypeError, Text: "failed"},
		{Type: TypeUser, Text: "native four"},
		{Type: TypeAssistant, Text: "c"},
	})
	want := []string{
		"c1", "c1", "c2", "c2", "c3", "turn-managed", "turn-managed", "c4", "c4",
	}
	for i, id := range want {
		if events[i].TurnID != id {
			t.Fatalf("event %d turn id = %q, want %q", i, events[i].TurnID, id)
		}
	}
	if events[7].Turn != 4 {
		t.Fatalf("native four turn = %d, want 4", events[7].Turn)
	}
}

func TestCanonicalizeIsDeterministic(t *testing.T) {
	input, _ := json.Marshal(map[string]any{"command": "go test ./..."})
	events := []Event{
		{Type: TypeUser, Text: "run"},
		{Type: TypeToolUse, Tool: "Bash", Input: input},
	}
	first, second := Canonicalize(events), Canonicalize(events)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("canonical events differ:\n%+v\n%+v", first, second)
	}
	if first[1].CallID != "c1:tool:1" || first[1].Command != "go test ./..." {
		t.Fatalf("tool = %+v, want a stable call id and command", first[1])
	}
}

// A CLI that names neither the call nor the tool writes one result per call, in
// the order the calls were made, so each result belongs to the oldest call.
func TestCanonicalizePairsUnnamedResultsInCallOrder(t *testing.T) {
	events := Canonicalize([]Event{
		{TurnID: "t", Type: TypeUser, Text: "read both"},
		{TurnID: "t", Type: TypeToolUse, Tool: "Read", Input: json.RawMessage(`{"path":"a"}`)},
		{TurnID: "t", Type: TypeToolUse, Tool: "Read", Input: json.RawMessage(`{"path":"b"}`)},
		{TurnID: "t", Type: TypeToolResult, Output: "contents a"},
		{TurnID: "t", Type: TypeToolResult, Output: "contents b"},
	})
	if events[3].CallID != events[1].CallID || events[4].CallID != events[2].CallID {
		t.Fatalf("results paired with the wrong calls: %q %q, want %q %q",
			events[3].CallID, events[4].CallID, events[1].CallID, events[2].CallID)
	}
	if events[3].Tool != "Read" || events[4].Tool != "Read" {
		t.Fatalf("results did not take the call's tool: %+v", events[3:])
	}
}

func TestCanonicalizePairsParallelResultsByName(t *testing.T) {
	events := Canonicalize([]Event{
		{TurnID: "t", Type: TypeToolUse, Tool: "Read", Input: json.RawMessage(`{"path":"a"}`)},
		{TurnID: "t", Type: TypeToolUse, Tool: "Bash", Input: json.RawMessage(`{"command":"ls"}`)},
		{TurnID: "t", Type: TypeToolResult, Tool: "Bash", Output: "ok"},
		{TurnID: "t", Type: TypeToolResult, Tool: "Read", Output: "contents"},
	})
	if events[2].CallID != events[1].CallID {
		t.Fatalf("bash result = %q, want %q", events[2].CallID, events[1].CallID)
	}
	if events[3].CallID != events[0].CallID {
		t.Fatalf("read result = %q, want %q", events[3].CallID, events[0].CallID)
	}
}
