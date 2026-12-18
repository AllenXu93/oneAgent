package engine

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestCodexTranscriptInventoryDelta(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", root)
	dir := filepath.Join(root, "sessions", "2026", "12", "16")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "rollout-thread.jsonl")
	write := func(line string) {
		t.Helper()
		f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(line); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"type":"world_state","payload":{"full":true,"state":{"host_skills":{"usage":{"tokens":700},"entries":{"a":{"shown":true},"b":{"shown":false}}},"tools":{"mcp__docs":"description","system":"lookup"}}}}
{"timestamp":"2026-12-16T12:00:00Z","type":"event_msg","payload":{"type":"token_count","info":{"model_context_window":100000,"total_token_usage":{"input_tokens":900000},"last_token_usage":{"input_tokens":20000,"cached_input_tokens":12000,"output_tokens":150}}}}
`)
	var r TranscriptContext
	first := r.Refresh(context.Background(), "codex", "thread")
	if first.Sample.Tokens != 20150 || first.Sample.Window != 100000 || first.At.IsZero() || first.SkillTokens != 700 || !first.SkillMeasured || !slices.Equal(first.Skills, []string{"a"}) || !slices.Equal(first.MCP, []string{"mcp__docs"}) {
		t.Fatalf("bad snapshot %+v", first)
	}
	write(`{"type":"world_state","payload":{"state":{"host_skills":{"entries":{"a":null,"c":{"shown":true}},"usage":{"tokens":120}},"tools":{"mcp__docs":null}}}}`)
	partial := r.Refresh(context.Background(), "codex", "thread")
	if partial.SkillTokens != 700 {
		t.Fatal("read unfinished line")
	}
	write("\n")
	next := r.Refresh(context.Background(), "codex", "thread")
	if next.SkillTokens != 120 || !slices.Equal(next.Skills, []string{"c"}) || len(next.MCP) != 0 || next.Sample.Tokens != 20150 || first.Skills[0] != "a" {
		t.Fatalf("bad delta %+v", next)
	}
}

func TestClaudeTranscriptInventory(t *testing.T) {
	var r TranscriptContext
	for _, line := range []string{
		`{"type":"attachment","attachment":{"type":"model","identity":{"modelId":"test[1m]"}}}`,
		`{"type":"attachment","attachment":{"type":"skill_listing","content":"review skill","names":["review"],"isInitial":true}}`,
		`{"type":"attachment","attachment":{"type":"prompt_snapshot","systemPrompt":["system text"],"tools":[{"name":"Read","description":"read file"}]}}`,
		`{"type":"attachment","attachment":{"type":"mcp_instructions_delta","addedNames":["docs"],"addedBlocks":["search docs"]}}`,
		`{"type":"attachment","attachment":{"type":"instructions","files":[{"content":"rules"}]}}`,
		`{"type":"assistant","message":{"model":"test","usage":{"input_tokens":100,"output_tokens":50,"cache_creation_input_tokens":20,"cache_read_input_tokens":900}}}`,
		`{"type":"assistant","isSidechain":true,"message":{"usage":{"input_tokens":997}}}`,
	} {
		r.claude([]byte(line))
	}
	d := r.inventory()
	if d.Sample.Tokens != 1070 || !d.WindowHint || d.Sample.Window != 1000000 || d.SkillTokens != 3 || d.SkillMeasured || d.Instructions == 0 || d.SystemPrompt == 0 || d.ToolDefinitions == 0 || !slices.Equal(d.MCP, []string{"docs"}) || !slices.Equal(d.Skills, []string{"review"}) {
		t.Fatalf("bad Claude inventory %+v", d)
	}
}

func TestCodexRetainedContextAndWorktree(t *testing.T) {
	var r TranscriptContext
	for _, line := range []string{
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","server":"codex_app","environmentId":"local","tool":"attach_worktree","arguments":{"path":"/repo/w"},"status":"completed","result":{"isError":false}}}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","server":"codex_app","environmentId":"local","tool":"attach_worktree","arguments":{"path":"/another"},"status":"completed","result":{"isError":true}}}}`,
		`{"type":"response_item","payload":{"type":"function_call_output","output":"old tool output"}}`,
		`{"timestamp":"2026-12-16T12:00:00Z","type":"compacted","payload":{"replacement_history":[{"type":"message","role":"user","content":[{"text":"abcd"}]}]}}`,
		`{"type":"response_item","payload":{"type":"custom_tool_call_output","output":[{"type":"input_text","text":"123456"},{"type":"input_image","image_url":"ignore"}]}}`,
		`{"timestamp":"2026-12-16T12:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"model_context_window":10000,"last_token_usage":{"input_tokens":100}}}}`,
		`{"type":"response_item","payload":{"type":"custom_tool_call","input":"after sample"}}`,
	} {
		r.codex([]byte(line))
	}
	if r.AttachedWorktree() != "/repo/w" || r.data.CompactedAt.IsZero() || r.data.Text != (ContextText{User: 1, Output: 2}) {
		t.Fatalf("bad transcript %+v %s", r.data, r.AttachedWorktree())
	}
}

func TestCodexMCPNamespacesAndCalls(t *testing.T) {
	var r TranscriptContext
	r.codex([]byte(`{"type":"response_item","payload":{"type":"additional_tools","tools":[{"name":"mcp__docs","tools":[{"name":"list"},{"name":"find"}]},{"name":"functions","tools":[{"name":"exec"}]}]}}`))
	for range 2 {
		r.codex([]byte(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","server":"docs","tool":"find"}}}`))
	}
	inv := r.inventory()
	if !slices.Equal(inv.MCPTools, []string{"mcp__docs__find", "mcp__docs__list"}) || !slices.Equal(inv.MCPCalls, []string{"mcp__docs__find"}) {
		t.Fatalf("unexpected inventory %+v", inv)
	}
}

func pbVarint(v uint64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b |= 0x80
		}
		out = append(out, b)
		if v == 0 {
			return out
		}
	}
}

func pbFieldVarint(num int, v uint64) []byte {
	return append(pbVarint(uint64(num<<3)), pbVarint(v)...)
}

func pbFieldBytes(num int, data []byte) []byte {
	out := pbVarint(uint64(num<<3 | 2))
	out = append(out, pbVarint(uint64(len(data)))...)
	return append(out, data...)
}

func TestAgyTranscriptInventory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "conv-1.db")
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE gen_metadata (idx integer PRIMARY KEY, data blob)`,
		`CREATE TABLE executor_metadata (idx integer PRIMARY KEY, data blob)`,
		`CREATE TABLE steps (idx integer PRIMARY KEY, step_type integer, metadata blob)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}

	makeGroup := func(name string, kind uint64, tokens uint64, children [][2]any) []byte {
		var g []byte
		g = append(g, pbFieldBytes(1, []byte(name))...)
		g = append(g, pbFieldVarint(2, kind)...)
		g = append(g, pbFieldVarint(4, tokens)...)
		for _, ch := range children {
			var c []byte
			c = append(c, pbFieldBytes(1, []byte(ch[0].(string)))...)
			c = append(c, pbFieldVarint(3, uint64(ch[1].(int)))...)
			g = append(g, pbFieldBytes(5, c)...)
		}
		return pbFieldBytes(1, g)
	}
	var breakdown []byte
	breakdown = append(breakdown, makeGroup("System Prompt", 1, 3126, [][2]any{{"identity", 99}, {"artifacts", 1177}})...)
	breakdown = append(breakdown, makeGroup("Tools", 2, 8614, [][2]any{{"read_file", 254}, {"run_command", 691}})...)
	breakdown = append(breakdown, makeGroup("Rules", 3, 1698, [][2]any{{"user_rules", 1698}})...)
	breakdown = append(breakdown, makeGroup("Mcp Tools", 4, 485, [][2]any{{"mcp_servers", 485}})...)
	breakdown = append(breakdown, makeGroup("Skills", 5, 6196, [][2]any{{"skills", 6196}})...)
	breakdown = append(breakdown, makeGroup("Subagents", 6, 606, [][2]any{{"subagents", 606}})...)
	breakdown = append(breakdown, makeGroup("Chat Messages", 7, 163008, [][2]any{
		{"0: USER_INPUT", 1800}, {"1: PLANNER_RESPONSE", 118208}, {"2: GENERIC", 42000}, {"3: SYSTEM_MESSAGE", 1000},
	})...)

	var ctxMeta []byte
	ctxMeta = append(ctxMeta, pbFieldVarint(1, 183733)...)
	ctxMeta = append(ctxMeta, pbFieldBytes(3, breakdown)...)
	ctxMeta = append(ctxMeta, pbFieldVarint(4, 512000)...)
	var genInner []byte
	genInner = append(genInner, pbFieldBytes(9, pbFieldBytes(10, ctxMeta))...)
	genInner = append(genInner, pbFieldBytes(19, []byte("gemini-4-neon"))...)
	genBlob := pbFieldBytes(1, genInner)
	if _, err := db.Exec(`INSERT INTO gen_metadata VALUES (1, ?)`, genBlob); err != nil {
		t.Fatal(err)
	}

	var execBlob []byte
	for _, p := range []string{"/skills/code-review/SKILL.md", "/skills/tdd-workflow/SKILL.md"} {
		execBlob = append(execBlob, pbFieldBytes(18, pbFieldBytes(1, pbFieldBytes(3, []byte(p))))...)
	}
	if _, err := db.Exec(`INSERT INTO executor_metadata VALUES (1, ?)`, execBlob); err != nil {
		t.Fatal(err)
	}

	stamp := time.Date(2026, 12, 17, 10, 34, 0, 0, time.UTC)
	stepMeta := pbFieldBytes(1, pbFieldVarint(1, uint64(stamp.Unix())))
	if _, err := db.Exec(`INSERT INTO steps VALUES (1, 15, ?)`, stepMeta); err != nil {
		t.Fatal(err)
	}

	var r TranscriptContext
	inv := r.Refresh(context.Background(), "agy", "conv-1")
	if inv.Sample.Model != "gemini-4-neon" || inv.Sample.Tokens != 183733 || inv.Sample.Window != 512000 {
		t.Fatalf("bad Agy sample: %+v", inv.Sample)
	}
	if !inv.At.Equal(stamp) {
		t.Fatalf("At = %v, want %v", inv.At, stamp)
	}
	if inv.SystemPrompt != 3126 || inv.ToolDefinitions != 8614 || inv.Instructions != 1698 || inv.MCPText != 485 || inv.SkillTokens != 6196 || !inv.SkillMeasured || inv.AgentText != 606 {
		t.Fatalf("bad Agy counters: %+v", inv)
	}
	if inv.Text != (ContextText{User: 1800, Assistant: 118208, Developer: 1000, Output: 42000}) {
		t.Fatalf("bad Agy text breakdown: %+v", inv.Text)
	}
	if !slices.Equal(inv.SystemTools, []string{"read_file", "run_command"}) || !slices.Equal(inv.Skills, []string{"code-review", "tdd-workflow"}) {
		t.Fatalf("bad Agy lists: tools=%v skills=%v", inv.SystemTools, inv.Skills)
	}
	if len(inv.AgyParts.SystemPrompt) != 2 || len(inv.AgyParts.Tools) != 2 {
		t.Fatalf("expected measured AgyParts for SystemPrompt and Tools, got %+v", inv.AgyParts)
	}
	if len(inv.AgyParts.Rules) != 0 || len(inv.AgyParts.MCP) != 0 || len(inv.AgyParts.Skills) != 0 || len(inv.AgyParts.Agents) != 0 {
		t.Fatalf("generic container wrappers should not populate AgyParts: %+v", inv.AgyParts)
	}

	// A newer generation has its own window and occupancy, even when Agy omits its breakdown.
	var strippedMeta []byte
	strippedMeta = append(strippedMeta, pbFieldVarint(1, 190000)...)
	strippedMeta = append(strippedMeta, pbFieldVarint(4, 512000)...)
	strippedBlob := pbFieldBytes(1, append(pbFieldBytes(9, pbFieldBytes(10, strippedMeta)), pbFieldBytes(19, []byte("gemini-4-neon"))...))
	if _, err := db.Exec(`INSERT INTO gen_metadata VALUES (2, ?)`, strippedBlob); err != nil {
		t.Fatal(err)
	}
	// Ensure mtime/size changes are visible even on coarse filesystem timestamps.
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(dbPath, future, future)

	updated := r.Refresh(context.Background(), "agy", "conv-1")
	if updated.Sample.Tokens != 190000 || updated.Sample.Window != 512000 || updated.ToolDefinitions != 0 || updated.Text != (ContextText{}) {
		t.Fatalf("bad updated Agy inventory: %+v", updated)
	}

	// A canceled read with an otherwise unchanged database can be retried.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var retry TranscriptContext
	if got := retry.Refresh(ctx, "agy", "conv-1"); got.Sample.Tokens != 0 {
		t.Fatalf("canceled refresh returned a snapshot: %+v", got.Sample)
	}
	if got := retry.Refresh(t.Context(), "agy", "conv-1"); got.Sample.Tokens != 190000 {
		t.Fatalf("refresh after cancellation returned %+v", got.Sample)
	}

	// A newer model may only supply native step usage. It must not get
	// Gemini's measured occupancy or assume that Gemini's limit applies.
	usage := append(pbFieldVarint(2, 20480), pbFieldBytes(11, []byte("gen-3"))...)
	newModel := pbFieldBytes(1, append(pbFieldBytes(4, usage), pbFieldBytes(19, []byte("new-model"))...))
	if _, err := db.Exec(`INSERT INTO gen_metadata VALUES (3, ?)`, newModel); err != nil {
		t.Fatal(err)
	}
	gen3At := stamp.Add(10 * time.Second)
	otherAt := stamp.Add(20 * time.Second)
	stepFor := func(at time.Time, id string) []byte {
		ts := pbFieldBytes(1, pbFieldVarint(1, uint64(at.Unix())))
		u := pbFieldBytes(9, pbFieldBytes(11, []byte(id)))
		return append(ts, u...)
	}
	if _, err := db.Exec(`INSERT INTO steps VALUES (2, 15, ?), (3, 15, ?)`, stepFor(gen3At, "gen-3"), stepFor(otherAt, "gen-other")); err != nil {
		t.Fatal(err)
	}
	r = TranscriptContext{}
	switched := r.Refresh(t.Context(), "agy", "conv-1")
	if (switched.Sample.Model != "new-model" || switched.Sample.Tokens != 20480 || switched.Sample.Window != 0) || switched.ToolDefinitions != 0 {
		t.Fatalf("new model inherited old context data: %+v", switched)
	}
	if !switched.At.Equal(gen3At) {
		t.Fatalf("switched.At = %v, want matching usageID step time %v", switched.At, gen3At)
	}
}
