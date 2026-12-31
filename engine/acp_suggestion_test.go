package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func fakeACPSuggestions(session string) {
	for _, id := range []string{"unrelated", session} {
		fakePrint(fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":"prompt_suggestions_update","suggestions":[{"prompt":[{"type":"image"}]},{"prompt":[{"type":"text","text":"继续"},{"type":"text","text":%q}]}]}}}`, id, id))
	}
}

func TestACPPromptSuggestion(t *testing.T) {
	for _, name := range []string{"agy", "grok"} {
		t.Run(name, func(t *testing.T) {
			driver, err := Lookup(name)
			if err != nil {
				t.Fatal(err)
			}
			h := newHarness(t, driver, "suggestion")
			req := h.request(true)
			req.PromptSuggestions = true
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			turn, err := driver.Start(ctx, req, Sink{})
			if err != nil {
				t.Fatal(err)
			}
			if turn.Suggestion == nil {
				t.Fatal("no ACP reader")
			}
			defer turn.Suggestion.Close()
			result := <-turn.Done
			if result.Err != nil || result.Output != fakeReply {
				t.Fatalf("unexpected result: %+v", result)
			}
			if got := turn.Suggestion.SuggestPrompt(ctx); got != "继续"+fakeNewID {
				t.Fatalf("wrong draft %q", got)
			}
			if log := h.logged(); !strings.Contains(log, `"promptSuggestions":{}`) || strings.Count(log, `"method":"session/prompt"`) != 1 {
				t.Fatalf("unexpected ACP handshake or prompt count: %s", log)
			}
		})
	}
}

func TestACPPromptSuggestionReplacement(t *testing.T) {
	if newACPSuggestions(Request{}) != nil {
		t.Fatal("enabled by default")
	}
	s := newACPSuggestions(Request{PromptSuggestions: true})
	s.update([]byte(`[{"prompt":[{"type":"text","text":"stale"}]}]`))
	s.update([]byte(`[]`))
	if text := s.SuggestPrompt(t.Context()); text != "" {
		t.Fatal("withdrawn suggestion", text)
	}
}
