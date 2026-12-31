package cli

import (
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// The page footer totals the usage events of the events shown, per model, with
// the estimated cost and any model no rate row knows.
func TestPrintTranscriptUsageFooter(t *testing.T) {
	got := store.Transcript{Status: "completed", Events: []engine.Event{
		{Type: engine.TypeUser, Text: "hi"},
		{Type: engine.TypeAssistant, Text: "done", Usage: &engine.TokenUsage{Model: "claude-sonnet-4.5", Input: 1_000_000, Output: 100_000}},
		{Type: engine.TypeUsage, Usage: &engine.TokenUsage{Model: "claude-sonnet-4.5", Input: 500_000, CacheRead: 2_000_000}},
		{Type: engine.TypeUsage, Usage: &engine.TokenUsage{Model: "future-model", Input: 100}},
	}}
	var out strings.Builder
	if err := printTranscript(got, session.ViewChat, &options{}, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if strings.Contains(text, "usage  ") && !strings.Contains(text, "usage of shown events:") {
		t.Fatalf("usage events leaked into the listing:\n%s", text)
	}
	for _, want := range []string{
		"-- usage of shown events: claude-sonnet-4.5 1.5M in · 100.0K out · 2.0M cache",
		"future-model 100 in",
		"unpriced: future-model",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("footer misses %q:\n%s", want, text)
		}
	}
}
