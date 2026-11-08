//go:build !windows

package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func heldScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cli")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// runHeld starts a held turn and waits for its result. It returns the events seen so far.
func runHeld(t *testing.T, id, script string, req Request) (*Turn, Result, *[]Event) {
	t.Helper()
	d, err := Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	req.Bin, req.CWD, req.Env, req.Hold = heldScript(t, script), t.TempDir(), os.Environ(), true
	if req.Prompt == "" {
		req.Prompt = "go"
	}
	events := &[]Event{}
	turn, err := d.Start(ctx, req, Sink{Event: func(e Event) { *events = append(*events, e) }})
	if err != nil {
		t.Fatal(err)
	}
	if turn.Held == nil {
		t.Fatal("no Held on a held turn")
	}
	t.Cleanup(turn.Held.Close)
	result := <-turn.Done
	return turn, result, events
}

func compactHeld(t *testing.T, held Held) CompactOutcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	calls := 0
	outcome := held.Compact(ctx, func() error { calls++; return nil })
	if outcome.Failure == "" && calls != 1 {
		t.Fatalf("accepted ran %d times", calls)
	}
	return outcome
}

const heldClaude = `
read -r first
S=sess-1
echo '{"type":"system","subtype":"init","session_id":"'$S'","model":"m"}'
echo '{"type":"user","message":{"role":"user","content":"go"},"session_id":"'$S'","isReplay":true}'
echo '{"type":"assistant","uuid":"a1","session_id":"'$S'","message":{"model":"m","usage":{"input_tokens":90,"output_tokens":10,"cache_read_input_tokens":0,"cache_creation_input_tokens":0},"content":[{"type":"text","text":"hi"}]}}'
echo '{"type":"result","uuid":"r1","subtype":"success","session_id":"'$S'","result":"done","stop_reason":"end_turn","terminal_reason":"completed","result_index":1,"queued_turn_count":0,"modelUsage":{"m":{"contextWindow":200}}}'
read -r second
case "$second" in *"/compact"*) ;; *) exit 9;; esac
echo '{"type":"assistant","parent_tool_use_id":"","uuid":"never","session_id":"other"}' >/dev/null
echo '{"type":"system","subtype":"status","uuid":"c1","session_id":"'$S'","status":"compacting"}'
echo '{"type":"system","subtype":"status","uuid":"c2","session_id":"'$S'","compact_result":"success"}'
echo '{"type":"system","subtype":"compact_boundary","uuid":"c3","session_id":"'$S'","compact_metadata":{"trigger":"manual","pre_tokens":100}}'
echo '{"type":"result","uuid":"c4","subtype":"success","local_command":"compact","session_id":"'$S'","result":"compacted","terminal_reason":"completed","result_index":2,"queued_turn_count":0}'
read -r eof
`

func TestHeldClaudeCompactsOnTheSameConnection(t *testing.T) {
	turn, result, events := runHeld(t, "claude", heldClaude, Request{})
	if result.Err != nil || result.Output != "done" || result.NativeID != "sess-1" {
		t.Fatalf("result = %+v", result)
	}
	seen := len(*events)
	ctx := context.Background()
	b, err := turn.Held.Boundary(ctx)
	if err != nil || b.Busy || b.Session != "sess-1" || b.Turn != "r1" || b.Usage.Tokens != 100 || b.Usage.Window != 200 || b.Usage.Source != claudeUsageSource {
		t.Fatalf("boundary = %+v, err = %v", b, err)
	}
	outcome := compactHeld(t, turn.Held)
	if outcome.Failure != "" || outcome.ItemID != "c3" || outcome.TurnStatus != "completed" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(*events) != seen {
		t.Fatalf("maintenance output reached the sink: %+v", (*events)[seen:])
	}
	if err := turn.Steer(ctx, "late"); err == nil {
		t.Fatal("a finished turn must not take input")
	}
}

// A gateway can report a different model in the assistant message than the one the
// turn asked for; the window still comes from modelUsage.
func TestHeldClaudeFindsWindowAfterAGatewayRewrite(t *testing.T) {
	turn, result, _ := runHeld(t, "claude", `
read -r first
S=sess-1
echo '{"type":"system","subtype":"init","session_id":"'$S'","model":"auto/deepseek-flash"}'
echo '{"type":"user","message":{"role":"user","content":"go"},"session_id":"'$S'","isReplay":true}'
echo '{"type":"assistant","uuid":"a1","session_id":"'$S'","message":{"model":"deepseek-flash","usage":{"input_tokens":90,"output_tokens":10,"cache_read_input_tokens":0,"cache_creation_input_tokens":0},"content":[{"type":"text","text":"hi"}]}}'
echo '{"type":"result","uuid":"r1","subtype":"success","session_id":"'$S'","result":"done","stop_reason":"end_turn","terminal_reason":"completed","result_index":1,"queued_turn_count":0,"modelUsage":{"auto/deepseek-flash":{"contextWindow":1000000},"deepseek/deepseek-flash[1m]":{"contextWindow":200000}}}'
read -r eof
`, Request{})
	if result.Err != nil {
		t.Fatalf("result = %+v", result)
	}
	if b, err := turn.Held.Boundary(context.Background()); err != nil || b.Usage.Window != 1000000 {
		t.Fatalf("boundary = %+v, err = %v", b, err)
	}
}

func TestClaudeContextWindowCandidates(t *testing.T) {
	rewritten := map[string]claudeModelUsage{
		"auto/deepseek-flash":         {Window: 1000000},
		"deepseek/deepseek-flash[1m]": {Window: 200000},
	}
	variant := map[string]claudeModelUsage{
		"deepseek/deepseek-flash[1m]": {Window: 200000},
	}
	canonical := map[string]claudeModelUsage{
		"gateway-1": {Window: 300000, Canonical: "deepseek-flash"},
	}
	single := map[string]claudeModelUsage{"unrelated": {Window: 100000}}
	two := map[string]claudeModelUsage{"a": {Window: 1}, "b": {Window: 2}}
	empty := map[string]claudeModelUsage{"auto/deepseek-flash": {}, "deepseek/deepseek-flash[1m]": {Window: 200000}}
	cases := []struct {
		name   string
		usage  map[string]claudeModelUsage
		models []string
		want   int
	}{
		{"request model wins", rewritten, []string{"auto/deepseek-flash", "deepseek-flash"}, 1000000},
		{"assistant model falls back to the short name", rewritten, []string{"deepseek-flash"}, 1000000},
		{"variant suffix", variant, []string{"deepseek-flash"}, 200000},
		{"canonical model", canonical, []string{"deepseek-flash"}, 300000},
		{"an entry without a window is skipped", empty, []string{"auto/deepseek-flash", "deepseek-flash"}, 200000},
		{"one usage entry", single, []string{"other"}, 100000},
		{"no match", two, []string{"deepseek-flash"}, 0},
		{"no model", rewritten, []string{""}, 0},
	}
	for _, tc := range cases {
		if got := claudeContextWindow(tc.usage, tc.models...); got != tc.want {
			t.Errorf("%s = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestHeldClaudeOpenToolIsBusy(t *testing.T) {
	turn, _, _ := runHeld(t, "claude", `
read -r first
echo '{"type":"system","subtype":"init","session_id":"s","model":"m"}'
echo '{"type":"user","message":{"role":"user","content":"go"},"session_id":"s","isReplay":true}'
echo '{"type":"assistant","uuid":"a1","session_id":"s","message":{"model":"m","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}'
echo '{"type":"result","uuid":"r1","subtype":"success","session_id":"s","result":"done","stop_reason":"end_turn","terminal_reason":"completed","result_index":1,"queued_turn_count":0}'
read -r eof
`, Request{})
	if b, _ := turn.Held.Boundary(context.Background()); !b.Busy {
		t.Fatalf("boundary = %+v", b)
	}
}

func TestHeldFailedCompactionReportsWhy(t *testing.T) {
	script := strings.Replace(heldClaude, `"compact_result":"success"`, `"compact_result":"failed"`, 1)
	turn, _, _ := runHeld(t, "claude", script, Request{})
	if outcome := compactHeld(t, turn.Held); outcome.Failure == "" {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestClaudeSubagentResultDoesNotEndTheTurn(t *testing.T) {
	turn, result, _ := runHeld(t, "claude", `
read -r first
echo '{"type":"system","subtype":"init","session_id":"s","model":"m"}'
echo '{"type":"user","message":{"role":"user","content":"go"},"session_id":"s","isReplay":true}'
echo '{"type":"result","subtype":"success","parent_tool_use_id":"t1","session_id":"s","result":"child"}'
echo '{"type":"result","subtype":"success","session_id":"s","result":"early","queued_turn_count":1}'
echo '{"type":"result","subtype":"success","session_id":"s","result":"parent","queued_turn_count":0}'
read -r eof
`, Request{})
	_ = turn
	if result.Err != nil || result.Output != "parent" {
		t.Fatalf("result = %+v", result)
	}
}

func TestClaudePromptTooLongFailsTheTurn(t *testing.T) {
	_, result, _ := runHeld(t, "claude", `
read -r first
echo '{"type":"system","subtype":"init","session_id":"s","model":"m"}'
echo '{"type":"user","message":{"role":"user","content":"go"},"session_id":"s","isReplay":true}'
echo '{"type":"result","subtype":"success","session_id":"s","result":"too long","is_error":false,"terminal_reason":"prompt_too_long"}'
read -r eof
`, Request{})
	if result.Err == nil || result.Output != "" || !strings.Contains(result.Err.Error(), "prompt_too_long") {
		t.Fatalf("result = %+v", result)
	}
}

const heldCodex = `
reply() { id=$(printf '%s' "$1" | sed -n 's/.*"id":\([0-9]*\).*/\1/p'); echo '{"id":'$id',"result":'"$2"'}'; }
while IFS= read -r line; do
  case "$line" in
  *'"method":"initialize"'*) reply "$line" '{}';;
  *'"method":"initialized"'*) ;;
  *'"method":"thread/start"'*) reply "$line" '{"model":"m","thread":{"id":"th1"}}';;
  *'"method":"turn/start"'*)
    reply "$line" '{"turn":{"id":"t1"}}'
    echo '{"method":"turn/started","params":{"threadId":"th1","turn":{"id":"t1"}}}'
    echo '{"method":"item/completed","params":{"threadId":"th1","turnId":"t1","item":{"id":"m1","type":"agentMessage","text":"done"}}}'
    echo '{"method":"thread/tokenUsage/updated","params":{"threadId":"th1","turnId":"t1","tokenUsage":{"last":{"inputTokens":90,"outputTokens":10,"totalTokens":100},"modelContextWindow":200}}}'
    echo '{"method":"turn/completed","params":{"threadId":"th1","turn":{"id":"t1","status":"completed"}}}'
    ;;
  *'"method":"thread/compact/start"'*)
    reply "$line" '{}'
    echo '{"method":"turn/started","params":{"threadId":"th1","turn":{"id":"t2"}}}'
    echo '{"method":"item/started","params":{"threadId":"th1","turnId":"t2","item":{"id":"c1","type":"contextCompaction"}}}'
    echo '{"method":"item/completed","params":{"threadId":"th1","turnId":"t2","item":{"id":"c1","type":"contextCompaction"}}}'
    echo '{"method":"turn/completed","params":{"threadId":"th1","turn":{"id":"t2","status":"completed"}}}'
    ;;
  esac
done
`

func TestHeldCodexCompactsOnTheSameConnection(t *testing.T) {
	turn, result, events := runHeld(t, "codex", heldCodex, Request{})
	if result.Err != nil || result.Output != "done" || result.NativeID != "th1" {
		t.Fatalf("result = %+v", result)
	}
	seen := len(*events)
	b, err := turn.Held.Boundary(context.Background())
	if err != nil || b.Busy || b.Turn != "t1" || b.Usage.Tokens != 100 || b.Usage.Window != 200 {
		t.Fatalf("boundary = %+v, err = %v", b, err)
	}
	outcome := compactHeld(t, turn.Held)
	if outcome.Failure != "" || outcome.TurnID != "t2" || outcome.ItemID != "c1" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(*events) != seen {
		t.Fatalf("maintenance output reached the sink: %+v", (*events)[seen:])
	}
}

func TestCodexInterruptedIsNotAFailure(t *testing.T) {
	script := strings.Replace(heldCodex, `"id":"t1","status":"completed"`, `"id":"t1","status":"interrupted"`, 1)
	_, result, _ := runHeld(t, "codex", script, Request{})
	if !errors.Is(result.Err, ErrInterrupted) || result.Output != "" {
		t.Fatalf("result = %+v", result)
	}
}

const heldPi = `
reply() { id=$(printf '%s' "$1" | sed -n 's/.*"id":"\([0-9]*\)".*/\1/p'); echo '{"type":"response","id":"'$id'","success":true,"data":'"$2"'}'; }
RESULT='{"summary":"s","firstKeptEntryId":"e1","tokensBefore":100}'
state() { echo '{"sessionId":"p1","sessionFile":"/f","isStreaming":false,"isCompacting":false,"pendingMessageCount":0,"model":{"id":"m","provider":"x","contextWindow":200}}'; }
while IFS= read -r line; do
  case "$line" in
  *'"type":"get_state"'*) reply "$line" "$(state)";;
  *'"type":"prompt"'*)
    reply "$line" '{}'
    echo '{"type":"agent_start"}'
    echo '{"type":"message_end","message":{"role":"assistant","model":"m","stopReason":"stop","content":[{"type":"text","text":"done"}],"usage":{"input":90,"output":10,"cacheRead":0,"cacheWrite":0,"totalTokens":100}}}'
    echo '{"type":"agent_settled"}'
    ;;
  *'"since"'*'"type":"get_entries"'*) reply "$line" '{"leafId":"e2","entries":[{"id":"e2","parentId":"e1","type":"compaction","summary":"s","firstKeptEntryId":"e1","tokensBefore":100}]}';;
  *'"type":"get_entries"'*) reply "$line" '{"leafId":"e1","entries":[]}';;
  *'"type":"compact"'*)
    echo '{"type":"compaction_start","reason":"manual"}'
    echo '{"type":"compaction_end","reason":"manual","result":'"$RESULT"'}'
    reply "$line" "$RESULT"
    ;;
  esac
done
`

func TestHeldPiCompactsOnTheSameConnection(t *testing.T) {
	turn, result, events := runHeld(t, "pi", heldPi, Request{})
	if result.Err != nil || result.Output != "done" || result.NativeID != "p1" {
		t.Fatalf("result = %+v", result)
	}
	seen := len(*events)
	b, err := turn.Held.Boundary(context.Background())
	if err != nil || b.Busy || b.Usage.Tokens != 100 || b.Usage.Window != 200 {
		t.Fatalf("boundary = %+v, err = %v", b, err)
	}
	outcome := compactHeld(t, turn.Held)
	if outcome.Failure != "" || outcome.ItemID != "e2" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(*events) != seen {
		t.Fatalf("maintenance output reached the sink: %+v", (*events)[seen:])
	}
}

func TestPiHeldRefusesAnotherSession(t *testing.T) {
	d, _ := Lookup("pi")
	_, err := d.Start(context.Background(), Request{Bin: heldScript(t, heldPi), CWD: t.TempDir(), Env: os.Environ(), Prompt: "go", Resume: "other", Hold: true}, Sink{})
	if err == nil || !strings.Contains(err.Error(), "identity mismatch") {
		t.Fatalf("err = %v", err)
	}
}

func TestHoldIsRefusedWhereItCannotWork(t *testing.T) {
	for name, req := range map[string]Request{
		"no tools": {NoTools: true, Hold: true},
		"fork":     {Fork: true, Resume: "x", Hold: true},
	} {
		d, _ := Lookup("claude")
		req.Bin, req.Prompt = "/usr/bin/false", "x"
		if _, err := d.Start(context.Background(), req, Sink{}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	d, _ := Lookup("agy")
	if _, err := d.Start(context.Background(), Request{Bin: "/usr/bin/false", Prompt: "x", Hold: true}, Sink{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("agy: err = %v", err)
	}
}

func TestExtraArgsReachTheCLI(t *testing.T) {
	file := filepath.Join(t.TempDir(), "args")
	_, _, _ = runHeld(t, "claude", `printf '%s\n' "$@" > '`+file+`'
read -r first
echo '{"type":"system","subtype":"init","session_id":"s","model":"m"}'
echo '{"type":"user","message":{"role":"user","content":"go"},"session_id":"s","isReplay":true}'
echo '{"type":"result","subtype":"success","session_id":"s","result":"r"}'
read -r eof
`, Request{ExtraArgs: []string{"--system-prompt-snapshot", "off"}})
	data, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(data), "--system-prompt-snapshot\noff") {
		t.Fatalf("args = %q, err = %v", data, err)
	}
}
