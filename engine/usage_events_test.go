package engine

import (
	"strconv"
	"testing"
)

// Claude puts one API call's usage on every assistant message: input tokens without
// the cached ones, cache reads, cache creations (writes), and output.
func TestClaudeSessionUsage(t *testing.T) {
	var meta SessionMeta
	line := `{"type":"assistant","timestamp":"2026-11-05T01:50:00Z","message":{` +
		`"model":"claude-sonnet-4.6","stop_reason":"end_turn",` +
		`"content":[{"type":"text","text":"done"}],` +
		`"usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":3000,"cache_creation_input_tokens":500}}}`
	events, _ := (claudeSessions{}).ParseLine([]byte(line), &meta)
	if len(events) != 1 {
		t.Fatalf("events = %+v", events)
	}
	u := events[0].Usage
	if u == nil {
		t.Fatal("no usage on the assistant event")
	}
	want := TokenUsage{Model: "claude-sonnet-4.6", Input: 100, Output: 20, CacheRead: 3000, CacheWrite: 500}
	if *u != want {
		t.Fatalf("usage = %+v, want %+v", *u, want)
	}

	// A message without usage (a local command, an interrupted empty reply) leaves none.
	line = `{"type":"assistant","timestamp":"2026-11-05T01:51:00Z","message":{"model":"claude-sonnet-4.6","content":[{"type":"text","text":"hi"}]}}`
	events, _ = (claudeSessions{}).ParseLine([]byte(line), &meta)
	if len(events) != 1 || events[0].Usage != nil {
		t.Fatalf("events = %+v", events)
	}
}

// Codex reports usage in token_count events. Last snapshots describe one model call
// each and arrive twice per call; the second arrival must not double-count.
func TestCodexSessionUsageLastSnapshots(t *testing.T) {
	var meta SessionMeta
	meta.Model = "gpt-5.1-codex"
	row := func(input, cached, output int64) string {
		return `{"type":"event_msg","timestamp":"2026-11-05T01:50:00Z","payload":{"type":"token_count","info":{` +
			`"last_token_usage":{"input_tokens":` + strconv.FormatInt(input, 10) + `,"cached_input_tokens":` + strconv.FormatInt(cached, 10) +
			`,"output_tokens":` + strconv.FormatInt(output, 10) + `,"total_tokens":0}}}}`
	}
	one, _ := (codexSessions{}).ParseLine([]byte(row(3103, 2048, 114)), &meta)
	if len(one) != 1 || one[0].Type != TypeUsage {
		t.Fatalf("events = %+v", one)
	}
	want := TokenUsage{Model: "gpt-5.1-codex", Input: 3103 - 2048, Output: 114, CacheRead: 2048}
	if *one[0].Usage != want {
		t.Fatalf("usage = %+v, want %+v", *one[0].Usage, want)
	}
	// The same call is reported again; nothing new may come out.
	if again, _ := (codexSessions{}).ParseLine([]byte(row(3103, 2048, 114)), &meta); len(again) != 0 {
		t.Fatalf("duplicate snapshot produced %+v", again)
	}
	// The next call's snapshot records just that call. Codex's input_tokens includes
	// the cached tokens, so the cached part moves to CacheRead.
	two, _ := (codexSessions{}).ParseLine([]byte(row(3306, 3200, 52)), &meta)
	want = TokenUsage{Model: "gpt-5.1-codex", Input: 3306 - 3200, Output: 52, CacheRead: 3200}
	if len(two) != 1 || *two[0].Usage != want {
		t.Fatalf("usage = %+v, want %+v", two, want)
	}
}

// Codex also reports cumulative totals; only the growth since the last snapshot is a
// new turn's usage.
func TestCodexSessionUsageTotalSnapshots(t *testing.T) {
	var meta SessionMeta
	meta.Model = "gpt-5.1-codex"
	row := func(total, cached, output int64) string {
		return `{"type":"event_msg","timestamp":"2026-11-05T01:50:00Z","payload":{"type":"token_count","info":{` +
			`"total_token_usage":{"input_tokens":` + strconv.FormatInt(total, 10) + `,"cached_input_tokens":` + strconv.FormatInt(cached, 10) +
			`,"output_tokens":` + strconv.FormatInt(output, 10) + `,"total_tokens":0}}}}`
	}
	first, _ := (codexSessions{}).ParseLine([]byte(row(3103, 2048, 114)), &meta)
	if len(first) != 1 || first[0].Usage == nil {
		t.Fatalf("events = %+v", first)
	}
	if again, _ := (codexSessions{}).ParseLine([]byte(row(3103, 2048, 114)), &meta); len(again) != 0 {
		t.Fatalf("duplicate total produced %+v", again)
	}
	grown, _ := (codexSessions{}).ParseLine([]byte(row(6429, 5248, 166)), &meta)
	// The uncached input grows by (6429-5248) - (3103-2048): the cached part of the
	// growth moves to CacheRead.
	want := TokenUsage{Model: "gpt-5.1-codex", Input: 126, Output: 52, CacheRead: 3200}
	if len(grown) != 1 || *grown[0].Usage != want {
		t.Fatalf("usage = %+v, want %+v", grown, want)
	}
}
