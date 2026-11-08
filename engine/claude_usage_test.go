package engine

import (
	"encoding/json"
	"testing"
)

// Claude writes one assistant line per content block and repeats the API call's
// usage on each. The same message must not count several times.
func TestClaudeUsageCountsEachMessageOnce(t *testing.T) {
	var p claudeParser
	line := func(id string, content string) []byte {
		return []byte(`{"type":"assistant","session_id":"s","message":{"id":"` + id +
			`","model":"claude-sonnet-4.6","usage":{"input_tokens":10,"output_tokens":5,` +
			`"cache_read_input_tokens":100,"cache_creation_input_tokens":3},"content":` + content + `}}`)
	}
	usages := func(line []byte) []*TokenUsage {
		events, _ := p.Feed(line)
		var found []*TokenUsage
		for _, event := range events {
			if event.Usage != nil {
				found = append(found, event.Usage)
			}
		}
		return found
	}

	first := usages(line("m1", `[{"type":"thinking","thinking":"hm"}]`))
	if len(first) != 1 || first[0].Input != 10 || first[0].CacheRead != 100 || first[0].CacheWrite != 3 {
		t.Fatalf("first block usages = %+v", first)
	}
	if repeated := usages(line("m1", `[{"type":"text","text":"hi"}]`)); len(repeated) != 0 {
		t.Fatalf("the same message counted again: %+v", repeated)
	}
	second := usages(line("m2", `[{"type":"text","text":"next"}]`))
	if len(second) != 1 || second[0].Input != 10 {
		t.Fatalf("second message usages = %+v", second)
	}
	// Older output without a message ID cannot be deduplicated, and must not lose
	// usage rather than guess.
	if got := usages(line("", `[{"type":"text","text":"a"}]`)); len(got) != 1 {
		t.Fatalf("empty id usages = %+v", got)
	}
	if got := usages(line("", `[{"type":"text","text":"b"}]`)); len(got) != 1 {
		t.Fatalf("empty id usages = %+v", got)
	}
}

// The transcript parser has the same repeat, and the memory of the last message
// survives the meta being stored and reloaded for an incremental read.
func TestClaudeTranscriptUsageCountsEachMessageOnce(t *testing.T) {
	var meta SessionMeta
	line := func(id string, content string) []byte {
		return []byte(`{"type":"assistant","timestamp":"2026-11-08T01:00:00Z","message":{"id":"` + id +
			`","model":"claude-sonnet-4.6","usage":{"input_tokens":10,"output_tokens":5,` +
			`"cache_read_input_tokens":100,"cache_creation_input_tokens":3},"content":` + content + `}}`)
	}
	usages := func(line []byte) []*TokenUsage {
		events, _ := (claudeSessions{}).ParseLine(line, &meta)
		var found []*TokenUsage
		for _, event := range events {
			if event.Usage != nil {
				found = append(found, event.Usage)
			}
		}
		return found
	}

	first := usages(line("m1", `[{"type":"thinking","thinking":"hm"}]`))
	if len(first) != 1 || first[0].Input != 10 || first[0].CacheRead != 100 {
		t.Fatalf("first block usages = %+v", first)
	}
	// A read that resumes mid-message reloads meta from the session file.
	stored, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	meta = SessionMeta{}
	if err = json.Unmarshal(stored, &meta); err != nil {
		t.Fatal(err)
	}
	if repeated := usages(line("m1", `[{"type":"text","text":"hi"}]`)); len(repeated) != 0 {
		t.Fatalf("the same message counted again: %+v", repeated)
	}
	second := usages(line("m2", `[{"type":"text","text":"next"}]`))
	if len(second) != 1 || second[0].Input != 10 {
		t.Fatalf("second message usages = %+v", second)
	}
}

// Claude marks every line of a subagent's transcript as a sidechain. In a
// session's own file those lines are another agent's work; in the agent's file
// they are the content.
func TestClaudeSubagentTranscriptIsContent(t *testing.T) {
	line := []byte(`{"type":"assistant","isSidechain":true,"timestamp":"2026-11-08T01:00:00Z",` +
		`"message":{"id":"m1","model":"claude-sonnet-4.6","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":100},"content":[{"type":"text","text":"report"}]}}`)
	var parent SessionMeta
	if events, _ := (claudeSessions{}).ParseLine(line, &parent); len(events) != 0 {
		t.Fatalf("a session's file took a sidechain line: %+v", events)
	}
	var agent SessionMeta
	agent.Subagent = true
	events, _ := (claudeSessions{}).ParseLine(line, &agent)
	if len(events) != 1 || events[0].Text != "report" || events[0].Usage == nil ||
		events[0].Usage.Input != 10 || events[0].UsageID != "m1" {
		t.Fatalf("subagent events = %+v", events)
	}
}
