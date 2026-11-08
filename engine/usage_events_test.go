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

// A file that reports per-call usage first and cumulative totals later must count
// each call once. The total includes the calls already recorded, so growing it
// against the latest call (rather than their sum) would count the earlier calls
// twice.
func TestCodexSessionUsageLastThenTotal(t *testing.T) {
	var meta SessionMeta
	meta.Model = "gpt-5.1-codex"
	total := func(input, cached, output int64) string {
		return codexUsageLine(`"total_token_usage"`, input, cached, output)
	}
	last := func(input, cached, output int64) string {
		return codexUsageLine(`"last_token_usage"`, input, cached, output)
	}
	sum := func(events []Event) (u TokenUsage) {
		for _, e := range events {
			if e.Usage != nil {
				u.Input += e.Usage.Input
				u.Output += e.Usage.Output
				u.CacheRead += e.Usage.CacheRead
			}
		}
		return u
	}
	// Two calls, then the total that covers both.
	first, _ := (codexSessions{}).ParseLine([]byte(last(1000, 0, 100)), &meta)
	second, _ := (codexSessions{}).ParseLine([]byte(last(1500, 0, 100)), &meta)
	third, _ := (codexSessions{}).ParseLine([]byte(total(2500, 0, 200)), &meta)
	got := sum(append(append(first, second...), third...))
	if want := (TokenUsage{Input: 2500, Output: 200}); got != want {
		t.Fatalf("sum = %+v, want %+v (the total counted calls twice)", got, want)
	}
	// A later total adds only its growth.
	more, _ := (codexSessions{}).ParseLine([]byte(total(3000, 0, 250)), &meta)
	if len(more) != 1 || more[0].Usage.Input != 500 || more[0].Usage.Output != 50 {
		t.Fatalf("growth = %+v", more)
	}
}

// The other order: totals first, a per-call snapshot, then a total that includes
// that call. The call is recorded once, not again in the total.
func TestCodexSessionUsageTotalThenLast(t *testing.T) {
	var meta SessionMeta
	meta.Model = "gpt-5.1-codex"
	total := func(input, cached, output int64) string {
		return codexUsageLine(`"total_token_usage"`, input, cached, output)
	}
	last := func(input, cached, output int64) string {
		return codexUsageLine(`"last_token_usage"`, input, cached, output)
	}
	first, _ := (codexSessions{}).ParseLine([]byte(total(1000, 0, 100)), &meta)
	second, _ := (codexSessions{}).ParseLine([]byte(last(500, 0, 50)), &meta)
	third, _ := (codexSessions{}).ParseLine([]byte(total(1500, 0, 150)), &meta)
	got := TokenUsage{}
	for _, events := range [][]Event{first, second, third} {
		for _, e := range events {
			got.Input += e.Usage.Input
			got.Output += e.Usage.Output
		}
	}
	if want := (TokenUsage{Input: 1500, Output: 150}); got != want {
		t.Fatalf("sum = %+v, want %+v (the total counted the per-call snapshot twice)", got, want)
	}
}

// A forked rollout starts its cumulative total at the parent's count. The
// parent's own file recorded those calls, so the first total is a baseline and
// only the growth after it is this file's usage.
func TestCodexSessionUsageForkSkipsInheritedTotal(t *testing.T) {
	var meta SessionMeta
	meta.Model = "gpt-6-sol"
	head := `{"type":"session_meta","timestamp":"2026-11-05T01:49:00Z","payload":{` +
		`"id":"child","forked_from_id":"parent","cwd":"/tmp/work"}}`
	if events, _ := (codexSessions{}).ParseLine([]byte(head), &meta); len(events) != 0 || !meta.Forked {
		t.Fatalf("session_meta = %+v, forked=%v", events, meta.Forked)
	}
	first, _ := (codexSessions{}).ParseLine([]byte(codexUsageLine(`"total_token_usage"`, 300_000, 296_000, 700)), &meta)
	if len(first) != 0 {
		t.Fatalf("inherited total recorded %+v", first)
	}
	grown, _ := (codexSessions{}).ParseLine([]byte(codexUsageLine(`"total_token_usage"`, 310_000, 300_000, 900)), &meta)
	want := TokenUsage{Model: "gpt-6-sol", Input: 6_000, Output: 200, CacheRead: 4_000}
	if len(grown) != 1 || grown[0].Usage == nil || *grown[0].Usage != want {
		t.Fatalf("growth = %+v, want %+v", grown, want)
	}
}

// codexUsageLine builds one token_count line carrying only the named snapshot.
func codexUsageLine(field string, input, cached, output int64) string {
	n := func(v int64) string { return strconv.FormatInt(v, 10) }
	return `{"type":"event_msg","timestamp":"2026-11-05T01:50:00Z","payload":{"type":"token_count","info":{` +
		field + `:{"input_tokens":` + n(input) + `,"cached_input_tokens":` + n(cached) +
		`,"output_tokens":` + n(output) + `,"total_tokens":0}}}}`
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
