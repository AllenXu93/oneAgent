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
	breakdown = append(breakdown, makeGroup("System Prompt", 1, 3126, nil)...)
	breakdown = append(breakdown, makeGroup("Tools", 2, 8614, [][2]any{{"read_file", 254}, {"run_command", 691}})...)
	breakdown = append(breakdown, makeGroup("Rules", 3, 1698, nil)...)
	breakdown = append(breakdown, makeGroup("Mcp Tools", 4, 485, [][2]any{{"mcp_servers", 485}})...)
	breakdown = append(breakdown, makeGroup("Skills", 5, 6196, nil)...)
	breakdown = append(breakdown, makeGroup("Subagents", 6, 606, nil)...)
	breakdown = append(breakdown, makeGroup("Chat Messages", 7, 163008, [][2]any{
		{"0: USER_INPUT", 1800}, {"1: PLANNER_RESPONSE", 119208}, {"2: GENERIC", 42000},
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
	if inv.Text != (ContextText{User: 1800, Assistant: 119208, Output: 42000}) {
		t.Fatalf("bad Agy text breakdown: %+v", inv.Text)
	}
	if !slices.Equal(inv.SystemTools, []string{"read_file", "run_command"}) || !slices.Equal(inv.Skills, []string{"code-review", "tdd-workflow"}) {
		t.Fatalf("bad Agy lists: tools=%v skills=%v", inv.SystemTools, inv.Skills)
	}

	// A newer stripped gen_metadata row keeps the latest tokens and falls back to the previous breakdown.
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
	if updated.Sample.Tokens != 190000 || updated.Sample.Window != 512000 || updated.ToolDefinitions != 8614 {
		t.Fatalf("bad updated Agy inventory: %+v", updated)
	}
}
