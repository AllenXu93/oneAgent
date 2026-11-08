package pricing

import (
	"slices"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
)

func TestPriceForModel(t *testing.T) {
	for _, tt := range []struct {
		model string
		want  string // canonical model of the row; "" means unpriced
	}{
		{"claude-sonnet-4.6", "claude-sonnet-4.6"},
		{"claude-sonnet-4-5", "claude-sonnet-4.5"},
		{"anthropic/claude-opus-5", "claude-opus-5"},
		{"claude-3-5-sonnet-20241022", ""}, // too old for the table, not silently nearest-matched
		{"gpt_5.1-codex-max-xhigh", "gpt-5.1-codex"},
		{"openai/gpt-5.1-codex-mini", "gpt-5.1-codex-mini"},
		{"gpt-5.1-codex-20251113", "gpt-5.1-codex"},
		{"gpt-5.2", "gpt-5.2"},
		{"gpt-6-luna", "gpt-6-luna"},
		{"openai/gpt-6-luna", "gpt-6-luna"},
		{"gpt-6.1-terra", "gpt-6.1-terra"},
		{"gemini-3-pro-preview", "gemini-3-pro"},
		{"gemini-2.5-flash-image", "gemini-2.5-flash"},
		{"litellm-demo-example/router-a/deepseek-flash[1m]", "deepseek-v4-flash"},
		{"gpt-6.1-sol", "gpt-6.1-sol"},
		{"gpt_5.6-sol-xhigh", "gpt-5.6-sol"},
		{"gpt-5.6-terra", "gpt-5.6-terra"},
		{"gpt-5.6-luna", "gpt-5.6-luna"},
		{"gpt-5.4-mini", "gpt-5.4-mini"},
		{"gpt-5.4", "gpt-5.4"},
		{"gpt-5.3-codex-spark", "gpt-5.3-codex"},
		{"gpt-5.3-codex", "gpt-5.3-codex"},
		{"claude-opus-4.8", "claude-opus-4.8"},
		// Kimi: the coding CLI reports the plan's name, hosts add tags, and a
		// gateway's own name is not the maker's.
		{"kimi-for-coding", "kimi-k2.8-preview"},
		{"kimi-code-cn/kimi-for-coding[1M][1m]", "kimi-k2.8-preview"},
		{"kimi-k2.8-preview", "kimi-k2.8-preview"},
		{"k3", "kimi-k3"},
		{"kimi-code-cn/k3[1M][1m]", "kimi-k3"},
		{"moonshotai/kimi-k3", "kimi-k3"},
		{"k3-agent", "kimi-k3"},
		{"kimi-k2.6", "kimi-k2.6"},
		{"kimi-k2.7-code", "kimi-k2.7-code"},
		{"tokenhub/kimi-k3", ""},
		{"litellm-demo-example/router-b/kimi-k3[1m]", ""},
		{"funcloud/claude-opus-4-7", "claude-opus-4.7"},
		{"claude-fable-5", "claude-fable-5"},
		{"gemini-3.1-pro-preview", "gemini-3.1-pro"},
		{"some-future-model", ""},
		{"", ""},
	} {
		rates, ok := PriceForModel(tt.model)
		if tt.want == "" {
			if ok {
				t.Errorf("%s priced as %s, want unpriced", tt.model, rates.Model)
			}
			continue
		}
		if !ok || rates.Model != tt.want {
			t.Errorf("%s = %s (%v), want %s", tt.model, rates.Model, ok, tt.want)
		}
	}
}

// The OpenAI rows follow the price sheet's cache conventions: no write fee up to
// gpt-5.5, so writes price as input; 1.25x input from gpt-5.6 on. GPT-6.1 Sol's
// cached input is half of GPT-6 Sol's, which is published that way.
func TestGptRates(t *testing.T) {
	for _, tt := range []struct {
		model                      string
		input, output, write, read float64
	}{
		{"gpt-5", 1.25, 10, 1.25, 0.125},
		{"gpt-5.2", 1.75, 14, 1.75, 0.175},
		{"gpt-5.2-codex", 1.75, 14, 1.75, 0.175},
		{"gpt-5.3-codex", 1.75, 14, 1.75, 0.175},
		{"gpt-5.4", 2.5, 15, 2.5, 0.25},
		{"gpt-5.4-mini", 0.75, 4.5, 0.75, 0.075},
		{"gpt-5.5", 5, 30, 5, 0.5},
		{"gpt-5.6-sol", 4, 20, 5, 0.4},
		{"gpt-5.6-terra", 2, 12, 2.5, 0.2},
		{"gpt-5.6-luna", 0.2, 1.2, 0.25, 0.02},
		{"gpt-6-sol", 2, 10, 2.5, 0.2},
		{"gpt-6.1-sol", 2, 10, 2.5, 0.1},
		{"gpt-6-luna", 0.1, 0.5, 0.125, 0.01},
		{"gpt-6.1-terra", 1, 5, 1.25, 0.05},
		{"gpt-6-astra", 10, 50, 12.5, 1},
	} {
		rates, ok := PriceForModel(tt.model)
		if !ok {
			t.Errorf("%s unpriced", tt.model)
			continue
		}
		got := [4]float64{rates.InputPerM, rates.OutputPerM, rates.CacheWritePerM, rates.CacheReadPerM}
		want := [4]float64{tt.input, tt.output, tt.write, tt.read}
		if got != want {
			t.Errorf("%s rates = %v, want %v", tt.model, got, want)
		}
	}
}

// DeepSeek's sheet has peak and off-peak bands; the table keeps the standard
// one, which is also the base row in AgentsView's catalog.
func TestDeepseekRates(t *testing.T) {
	rates, ok := PriceForModel("deepseek/deepseek-flash[1m]")
	if !ok || rates.Model != "deepseek-v4-flash" {
		t.Fatalf("deepseek-flash = %+v (%v)", rates, ok)
	}
	if rates.InputPerM != 0.3 || rates.OutputPerM != 1.2 || rates.CacheReadPerM != 0.006 {
		t.Fatalf("deepseek-flash rates = %+v", rates)
	}
}

func TestCost(t *testing.T) {
	// claude-sonnet-4.6: $3/$15 per M, cache read $0.30, cache write $3.75.
	u := engine.TokenUsage{Model: "claude-sonnet-4.5", Input: 1_000_000, Output: 1_000_000, CacheRead: 2_000_000, CacheWrite: 1_000_000}
	cost, ok := Cost(u)
	if !ok {
		t.Fatal("claude-sonnet-4.5 unpriced")
	}
	want := 3.0 + 15.0 + 2*0.30 + 3.75
	if cost != want {
		t.Fatalf("cost = %v, want %v", cost, want)
	}
	if cost, ok := Cost(engine.TokenUsage{Model: "mystery"}); ok || cost != 0 {
		t.Fatalf("unknown model cost = %v (%v), want 0 false", cost, ok)
	}
}

func TestSum(t *testing.T) {
	events := []engine.Event{
		{Type: engine.TypeAssistant, Usage: &engine.TokenUsage{Model: "gpt-5.1-codex", Input: 1000, Output: 100}},
		{Type: engine.TypeUsage, Usage: &engine.TokenUsage{Model: "gpt-5.1-codex", Input: 500, Output: 50, CacheRead: 800}},
		{Type: engine.TypeUsage, Usage: &engine.TokenUsage{Model: "gemini-9", Input: 100}},
		{Type: engine.TypeAssistant, Text: "no usage"},
		{Type: engine.TypeUsage, Usage: &engine.TokenUsage{Input: 10}}, // model unknown
	}
	totals := Sum(events)
	gpt := totals.ByModel["gpt-5.1-codex"]
	if gpt.Input != 1500 || gpt.Output != 150 {
		t.Fatalf("gpt tokens = %+v", gpt)
	}
	if !slices.Contains(totals.Unpriced, "gemini-9") || !slices.Contains(totals.Unpriced, "unknown") {
		t.Fatalf("unpriced = %v", totals.Unpriced)
	}
	// gpt-5.1-codex: $1.25 in, $10 out, $0.125 cache read, per M.
	want := (1500*1.25 + 150*10 + 800*0.125) / 1_000_000
	if totals.CostUSD != want {
		t.Fatalf("cost = %v, want %v", totals.CostUSD, want)
	}
}
