//go:build !windows

package engine

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestClaudePromptSuggestion(t *testing.T) {
	for _, supported := range []bool{true, false} {
		help, flag := "--prompt-suggestions", "0"
		if !supported {
			help, flag = "old", "1"
		}
		script := `if [ "$1" = --help ]; then echo ` + help + `; exit; fi
case "$*" in *'--prompt-suggestions true'*) actual=0;; *) actual=1;; esac
[ "$actual" = ` + flag + ` ] || exit 2
` + strings.Split(heldClaude, "read -r second")[0] + `
echo '{"type":"prompt_suggestion","session_id":"other","suggestion":"other"}'
echo '{"type":"prompt_suggestion","session_id":"sess-1","parent_tool_use_id":"child","suggestion":"child"}'
echo '{"type":"prompt_suggestion","session_id":"sess-1","suggestion":"继续检查"}'
read -r eof
`
		turn, result, _ := runHeld(t, "claude", script, Request{PromptSuggestions: true})
		if result.Err != nil || result.NativeID != "sess-1" {
			t.Fatalf("result %+v", result)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		got := turn.Held.(PromptSuggester).SuggestPrompt(ctx)
		cancel()
		if (supported && got != "继续检查") || (!supported && got != "") {
			t.Fatalf("supported=%v got %q", supported, got)
		}
	}
}

func TestCodexPromptSuggestionStaleTurn(t *testing.T) {
	script := strings.Replace(heldCodex, `*'"method":"thread/compact/start"'*)`, `*'"method":"thread/sample"'*) reply "$line" '{"sourceTurnId":"old","text":"wrong"}';;
  *'"method":"thread/compact/start"'*)`, 1)
	turn, result, _ := runHeld(t, "codex", script, Request{PromptSuggestions: true})
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if got := turn.Held.(PromptSuggester).SuggestPrompt(ctx); got != "" || ctx.Err() != nil {
		t.Fatalf("got %q, err %v", got, ctx.Err())
	}
}

func TestFilterPromptSuggestion(t *testing.T) {
	for _, bad := range []string{"NO_PREDICTION.", "none", " 再试 ", "/compact", "!ls", "a\nb", strings.Repeat("试", 181), "…"} {
		if got := FilterPromptSuggestion(bad, "再试"); got != "" {
			t.Errorf("accepted %q", got)
		}
	}
	if got := FilterPromptSuggestion(" 运行测试 \n", "再试"); got != "运行测试" {
		t.Errorf("got %q", got)
	}
}
