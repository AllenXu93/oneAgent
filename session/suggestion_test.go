//go:build darwin || linux

package session

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestPromptSuggestion(t *testing.T) {
	for _, mode := range []string{"ready", "send", "disconnect", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			if mode == "send" || mode == "disconnect" {
				t.Setenv("FAKE_CODEX_HOLD_SAMPLE", "1")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s, err := h.manager.Run(ctx, RunParams{Engine: "codex", Bin: testBinary(t), CWD: h.dir, Turn: TurnSpec{Prompt: "slow", PromptSuggestions: mode != "disabled"}})
			if err != nil {
				t.Fatal(err)
			}
			if s.TurnID == "" {
				t.Fatal("missing receipt")
			}
			result := make(chan string, 1)
			go func() { result <- h.manager.PromptSuggestion(ctx, s.ID, s.TurnID) }()
			if mode == "send" || mode == "disconnect" {
				h.waitForText(s.ID, "part one")
				for !strings.Contains(h.calls(), "thread/sample ") {
					if ctx.Err() != nil {
						t.Fatalf("no sample: %s", h.calls())
					}
					time.Sleep(20 * time.Millisecond)
				}
				h.waitFor(s.ID, StatusCompleted)
				if mode == "send" {
					if _, err := h.send(s.ID, "after"); err != nil {
						t.Fatal(err)
					}
					h.waitForText(s.ID, "echo after")
				} else {
					cancel()
				}
			}
			got := <-result
			if mode == "ready" && got != "检查下一步" || mode != "ready" && got != "" {
				t.Fatalf("got %q, calls %s", got, h.calls())
			}
			h.waitFor(s.ID, StatusCompleted)
			if strings.Contains(strings.Join(h.texts(s.ID), ","), "检查下一步") {
				t.Fatal("draft persisted")
			}
			if mode == "disabled" && strings.Contains(h.calls(), "thread/sample") {
				t.Fatal("unexpected sample")
			}
			if mode == "send" || mode == "disconnect" {
				for i := 0; i < 100 && !strings.Contains(h.calls(), "thread/sample/cancel"); i++ {
					time.Sleep(20 * time.Millisecond)
				}
				if !strings.Contains(h.calls(), "thread/sample/cancel") {
					t.Fatalf("not cancelled: %s", h.calls())
				}
			}
		})
	}
}
