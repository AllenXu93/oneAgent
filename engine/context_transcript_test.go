package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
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
