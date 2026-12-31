package pricing

import (
	"math"
	"slices"
	"testing"
	"time"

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
		{"claude-opus-5-5", "claude-opus-5.5"},
		{"funcloud/claude-opus-5-5", "claude-opus-5.5"},
		{"claude-5-5-opus", "claude-opus-5.5"},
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
		{"gemini-3.8-flash", "gemini-3.8-flash"},
		{"gemini-3.8-flash-high", "gemini-3.8-flash"},
		{"gemini-3.8-flash-n", "gemini-3.8-flash"},
		// The table has no GLM row yet, so a gateway's GLM alias stays unpriced
		// instead of being guessed at another model's price.
		{"glm-5.2", ""},
		{"muses/glm-5.2", ""},
		{"litellm-demo-example/router-a/deepseek-flash[1m]", "deepseek-v4-flash"},
		{"gpt-6.1-sol", "gpt-6.1-sol"},
		{"magpie/codex/gpt-6.2-sol", "gpt-6.2-sol"},
		{"gpt_6.2-astra-xhigh", "gpt-6.2-astra"},
		{"gpt_5.6-sol-xhigh", "gpt-5.6-sol"},
		{"gpt-5.6-terra", "gpt-5.6-terra"},
		{"gpt-5.6-luna", "gpt-5.6-luna"},
		{"gpt-5.4-mini", "gpt-5.4-mini"},
		{"gpt-5.4", "gpt-5.4"},
		{"gpt-5.3-codex-spark", "gpt-5.3-codex"},
		{"gpt-5.3-codex", "gpt-5.3-codex"},
		{"claude-opus-4.8", "claude-opus-4.8"},
		// Kimi: the coding plan reports its own name, which it serves as
		// k2.8 preview; the highspeed variant is k2.7 code. Hosts add tags and
		// a gateway's prefix.
		{"kimi-for-coding", "kimi-k2.8-preview"},
		{"kimi-code-cn/kimi-for-coding[1M][1m]", "kimi-k2.8-preview"},
		{"kimi-for-coding-highspeed", "kimi-k2.7-code"},
		{"kimi-code-cn/kimi-for-coding-highspeed[1m]", "kimi-k2.7-code"},
		{"kimi-k2.8-preview", "kimi-k2.8-preview"},
		{"k3", "kimi-k3"},
		{"kimi-code-cn/k3[1M][1m]", "kimi-k3"},
		{"moonshotai/kimi-k3", "kimi-k3"},
		{"k3-agent", "kimi-k3"},
		{"kimi-k2.6", "kimi-k2.6"},
		{"kimi-k2.7-code", "kimi-k2.7-code"},
		{"tokenhub/kimi-k3", "kimi-k3"},
		{"litellm-demo-example/router-b/kimi-k3[1m]", "kimi-k3"},
		{"funcloud/claude-opus-4-7", "claude-opus-4.7"},
		{"claude-fable-5", "claude-fable-5"},
		{"gemini-3.1-pro-preview", "gemini-3.1-pro"},
		{"google/gemini-helium-xhigh", "gemini-helium"},
		{"openai/gpt_6.3-astra-high", "gpt-6.3-astra"},
		{"deepseek/DeepSeek-V4.1-Flash-1214[1M]", "deepseek-v4-flash"},
		{"DeepSeek-V4-Pro-0813", "deepseek-v4-pro"},
		{"deepseek-future-pro", ""},
		{"gemini-4-neon-medium", "gemini-4-neon"},
		{"gemini-4-argon-high", "gemini-4-argon"},
		{"gemini-4-hydrogen-xhigh", "gemini-4-hydrogen"},
		{"gemini-3.8-flash-high", "gemini-3.8-flash"},
		{"gemini-3-flash-preview", "gemini-3-flash"},
		{"grok-4.7", "grok-4.7"},
		{"grok-4.7-build-fast", "grok-4.7-build-fast"},
		{"magpie/grok/grok-4.6", "grok-4.6"},
		{"grok-4.5", "grok-4.5"},
		{"claude-sonnet-5-5-high", "claude-sonnet-5.5"},
		{"gemini-pro-orchestrator-neon", ""},
		{"gpt-oss-120b-medium", ""},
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

// Opus 5.5 is cheaper than Opus 5 on the 2026 price sheet; a reported
// claude-opus-5-5 must not fall through to the Opus 5 row.
func TestOpus55Rates(t *testing.T) {
	rates, ok := PriceForModel("funcloud/claude-opus-5-5")
	if !ok {
		t.Fatal("claude-opus-5-5 is unpriced")
	}
	if want := (Rates{Provider: "anthropic", Model: "claude-opus-5.5", InputPerM: 4, CacheReadPerM: 0.2, CacheWritePerM: 5, OutputPerM: 20}); rates != want {
		t.Errorf("claude-opus-5-5 = %+v, want %+v", rates, want)
	}
	rates, ok = PriceForModel("claude-opus-5")
	if !ok || rates.InputPerM != 5 || rates.OutputPerM != 25 {
		t.Errorf("claude-opus-5 = %+v (%v), want the 5/25 row", rates, ok)
	}
}

// OpenAI reprices a whole request whose prompt (input plus cached tokens) is
// over 272,000 tokens: input and cached tokens at 2x, output at 1.5x. Claude's
// 1M context bills flat, so a large Claude call stays on its one row.
func TestLongContextRates(t *testing.T) {
	at := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	tier, ok := LongContextRates("gpt-5.5", at)
	if !ok {
		t.Fatal("gpt-5.5 has no long-context tier")
	}
	want := Rates{Provider: "openai", Model: "gpt-5.5", InputPerM: 10, CacheReadPerM: 1, CacheWritePerM: 10, OutputPerM: 45}
	if tier != want {
		t.Fatalf("gpt-5.5 tier = %+v, want %+v", tier, want)
	}
	// The tier follows the time bands: before its 2026-08-21 cut Sol listed 5/30.
	old, ok := LongContextRates("gpt-5.6-sol", time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC))
	if !ok || old.InputPerM != 10 || old.OutputPerM != 45 {
		t.Fatalf("gpt-5.6-sol tier before the cut = %+v (%v)", old, ok)
	}
	if _, ok := LongContextRates("claude-opus-5", at); ok {
		t.Fatal("claude-opus-5 should have no long-context tier")
	}
	if _, ok := LongContextRates("gemini-4-neon-medium", at); ok {
		t.Fatal("gemini-4-neon bills flat across its context window")
	}
	astra, ok := LongContextRates("gpt-6.2-astra", at)
	if !ok || astra.InputPerM != 16 || astra.CacheReadPerM != 0.8 || astra.CacheWritePerM != 20 || astra.OutputPerM != 60 {
		t.Fatalf("gpt-6.2-astra tier = %+v (%v)", astra, ok)
	}

	call := func(prompt int64) engine.TokenUsage {
		return engine.TokenUsage{Model: "gpt-5.5", Input: prompt, Output: 1_000_000}
	}
	// At the threshold the base rate holds: 272000*$5 + 1M*$30.
	if cost, ok := CostAt(call(272_000), at); !ok || math.Abs(cost-31.36) > 1e-9 {
		t.Fatalf("cost at the threshold = %v (%v), want 31.36", cost, ok)
	}
	// One token over reprices the whole request: 272001*$10 + 1M*$45.
	if cost, ok := CostAt(call(272_001), at); !ok || math.Abs(cost-47.72001) > 1e-9 {
		t.Fatalf("cost over the threshold = %v (%v), want 47.72001", cost, ok)
	}
	// Cached tokens count towards the prompt: 300000 uncached + 1 cached is over.
	cached := engine.TokenUsage{Model: "gpt-5.5", Input: 271_999, CacheRead: 2, Output: 1_000_000}
	if cost, ok := CostAt(cached, at); !ok || math.Abs(cost-47.719992) > 1e-9 {
		t.Fatalf("cost with cached prompt = %v (%v), want 47.719992", cost, ok)
	}
	// A large Claude call is not repriced: 900000*$5 + 1M*$25.
	big := engine.TokenUsage{Model: "claude-opus-5", Input: 900_000, Output: 1_000_000}
	if cost, ok := CostAt(big, at); !ok || math.Abs(cost-29.5) > 1e-9 {
		t.Fatalf("claude cost = %v (%v), want 29.5", cost, ok)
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
		{"gpt-6.2-sol", 2, 10, 2.5, 0.1},
		{"gpt_6.2-astra", 8, 40, 10, 0.4},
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

// DeepSeek prices by time of day: off-peak otherwise, peak in two UTC windows.
// The base row is the off-peak rate, which is also AgentsView's fallback.
func TestDeepseekRates(t *testing.T) {
	at := func(hour int) time.Time { return time.Date(2026, 11, 10, hour, 0, 0, 0, time.UTC) }
	for _, tt := range []struct {
		hour                 int
		input, output, reads float64
	}{
		{0, 0.15, 0.6, 0.003},
		{4, 0.15, 0.6, 0.003}, // the peak window ends at 04:00, so 04:00 is off-peak
		{2, 0.3, 1.2, 0.006},
		{7, 0.3, 1.2, 0.006},
		{10, 0.15, 0.6, 0.003},
	} {
		rates, ok := RatesAt("deepseek/deepseek-flash[1m]", at(tt.hour))
		if !ok || rates.Model != "deepseek-v4-flash" || rates.InputPerM != tt.input ||
			rates.OutputPerM != tt.output || rates.CacheReadPerM != tt.reads {
			t.Errorf("%02d:00 rates = %+v (%v)", tt.hour, rates, ok)
		}
	}
	// Before V4 Flash's 2026-08-17 split its one rate was lower still.
	rates, ok := RatesAt("deepseek-v4-flash", time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))
	if !ok || rates.InputPerM != 0.14 || rates.OutputPerM != 0.28 || rates.CacheReadPerM != 0.0028 {
		t.Fatalf("pre-split rates = %+v (%v)", rates, ok)
	}
}

func TestCarbonRates(t *testing.T) {
	cutover := day(2026, 12, 1)
	for _, tc := range []struct {
		model                    string
		at                       time.Time
		input, cacheRead, output float64
	}{
		{"gemini-4-carbon-medium", cutover.Add(-time.Nanosecond), 2, 0.1, 10},
		{"google/gemini-4-carbon-high", cutover, 4, 0.2, 20},
	} {
		rates, ok := RatesAt(tc.model, tc.at)
		if !ok || rates.Model != "gemini-4-carbon" || rates.InputPerM != tc.input || rates.CacheReadPerM != tc.cacheRead || rates.OutputPerM != tc.output {
			t.Fatalf("%s at %s: rates = %+v (%t)", tc.model, tc.at, rates, ok)
		}
	}
	if _, ok := RatesAt("gemini-4-carbon-cyber-permissive", cutover); ok {
		t.Fatal("the specialized Carbon SKU inherited the standard model's rates")
	}
}

// agy and grok report effort and gateway spellings. The dollar amounts are the
// list prices in force on 2026-11-19: Argon and 3.8 Flash are still on their
// introductory rates, and a Grok prompt of 200k tokens pays the long-context row.
func TestGrokAndAgyRates(t *testing.T) {
	at := time.Date(2026, 11, 19, 6, 0, 0, 0, time.UTC)
	neon, ok := RatesAt("gemini-4-neon-medium", at)
	if !ok || neon.InputPerM != 3 || neon.CacheReadPerM != 0.15 || neon.OutputPerM != 15 {
		t.Fatalf("neon = %+v (%v)", neon, ok)
	}
	argon, ok := RatesAt("gemini-4-argon-low", at)
	if !ok || argon.InputPerM != 2 || argon.CacheReadPerM != 0.1 || argon.OutputPerM != 10 {
		t.Fatalf("argon intro = %+v (%v)", argon, ok)
	}
	later, ok := RatesAt("gemini-4-argon-low", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	if !ok || later.InputPerM != 4 || later.OutputPerM != 20 || later.CacheReadPerM != 0.2 {
		t.Fatalf("argon after intro = %+v (%v)", later, ok)
	}
	flash, ok := RatesAt("gemini-3.8-flash-high", at)
	if !ok || flash.Model != "gemini-3.8-flash" || flash.InputPerM != 0.75 || flash.OutputPerM != 3.75 {
		t.Fatalf("3.8 intro = %+v (%v)", flash, ok)
	}
	sonnet, ok := PriceForModel("claude-sonnet-5-5-medium")
	if !ok || sonnet.CacheReadPerM != 0.1 || sonnet.InputPerM != 2 || sonnet.OutputPerM != 10 {
		t.Fatalf("sonnet 5.5 = %+v (%v)", sonnet, ok)
	}
	base, ok := CostAt(engine.TokenUsage{Model: "grok-4.7", Input: 199_999, Output: 1_000_000}, at)
	if !ok || math.Abs(base-(199_999*2.0/1_000_000+6)) > 1e-9 {
		t.Fatalf("grok under 200k = %v (%v)", base, ok)
	}
	over, ok := CostAt(engine.TokenUsage{Model: "grok-4.7", Input: 200_000, Output: 1_000_000}, at)
	want := 200_000*4.0/1_000_000 + 12
	if !ok || math.Abs(over-want) > 1e-9 {
		t.Fatalf("grok at 200k = %v, want %v", over, want)
	}
	fast, ok := LongContextRates("grok-4.7-build-fast", at)
	if !ok || fast.InputPerM != 6 || fast.CacheReadPerM != 1.5 || fast.OutputPerM != 18 {
		t.Fatalf("fast tier = %+v (%v)", fast, ok)
	}
}

// A price cut applies from its day; calls before it keep the older rate.
func TestRatesAtPriceCut(t *testing.T) {
	rates := func(model string, year int, month time.Month, day int) Rates {
		r, ok := RatesAt(model, time.Date(year, month, day, 12, 0, 0, 0, time.UTC))
		if !ok {
			t.Fatalf("%s unpriced", model)
		}
		return r
	}
	if r := rates("gpt-5.6-sol", 2026, 8, 20); r.InputPerM != 5 || r.OutputPerM != 30 || r.CacheWritePerM != 6.25 {
		t.Errorf("gpt-5.6-sol before the cut = %+v", r)
	}
	if r := rates("gpt-5.6-sol", 2026, 8, 21); r.InputPerM != 4 || r.OutputPerM != 20 || r.CacheWritePerM != 5 {
		t.Errorf("gpt-5.6-sol on the cut = %+v", r)
	}
	if r := rates("gpt-5.6-luna", 2026, 7, 29); r.InputPerM != 1 || r.OutputPerM != 6 || r.CacheReadPerM != 0.1 {
		t.Errorf("gpt-5.6-luna before the cut = %+v", r)
	}
	if r := rates("gpt-5.6-luna", 2026, 7, 30); r.InputPerM != 0.2 || r.OutputPerM != 1.2 || r.CacheReadPerM != 0.02 {
		t.Errorf("gpt-5.6-luna on the cut = %+v", r)
	}
	// A model with no bands is always its one row.
	if r := rates("claude-sonnet-4.6", 2020, 1, 1); r.InputPerM != 3 {
		t.Errorf("claude-sonnet-4.6 = %+v", r)
	}
}

// Sum prices each call with the rate of its time, not one rate for the model.
func TestSumUsesCallTime(t *testing.T) {
	peak := time.Date(2026, 11, 10, 2, 0, 0, 0, time.UTC)
	off := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	events := []engine.Event{
		{Type: engine.TypeAssistant, Time: peak, Usage: &engine.TokenUsage{Model: "deepseek-flash", Input: 1_000_000}},
		{Type: engine.TypeAssistant, Time: off, Usage: &engine.TokenUsage{Model: "deepseek-flash", Input: 1_000_000}},
	}
	totals := Sum(events)
	if want := 0.3 + 0.15; math.Abs(totals.CostUSD-want) > 1e-12 {
		t.Fatalf("cost = %v, want %v", totals.CostUSD, want)
	}
	if totals.ByModel["deepseek-flash"].Input != 2_000_000 {
		t.Fatalf("tokens = %+v", totals.ByModel)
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
	if math.Abs(cost-want) > 1e-12 {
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
	if math.Abs(totals.CostUSD-want) > 1e-12 {
		t.Fatalf("cost = %v, want %v", totals.CostUSD, want)
	}
}

func TestUpdatedRatesAndPeakCalendar(t *testing.T) {
	at := day(2026, 12, 29)
	if r, ok := LongContextRates("gpt-6.3-astra", at); !ok || r.InputPerM != 16 || r.OutputPerM != 60 || r.CacheWritePerM != 20 || r.CacheReadPerM != .8 {
		t.Fatal(r)
	}
	if r, ok := RatesAt("gemini-helium-high", at); !ok || r.InputPerM != 1.5 || r.OutputPerM != 7.5 || r.CacheReadPerM != .075 {
		t.Fatal(r)
	}
	for _, tc := range []struct {
		date time.Time
		rate float64
	}{
		{day(2026, 8, 3), .14}, {day(2026, 9, 25), .15}, {day(2026, 12, 26), .15}, {day(2026, 12, 27), .15}, {day(2026, 12, 28), .3}, {day(2027, 2, 8), .15},
	} {
		at := tc.date.Add(2 * time.Hour).In(time.FixedZone("test", -8*3600))
		if r, ok := RatesAt("deepseek-flash", at); !ok || r.InputPerM != tc.rate {
			t.Errorf("%v: %+v", at, r)
		}
	}
}
