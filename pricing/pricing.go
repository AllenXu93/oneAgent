// Package pricing turns token counts into money. The rates are a static table
// of list prices per million tokens, the way multica keeps them; AgentsView
// instead syncs a catalog into its database, which is more faithful but needs
// a database. Costs computed here are estimates: priority tiers, subscription
// windows, and regional premiums are not applied. A sheet that reprices a whole
// request past a prompt size (OpenAI above 272k tokens, xAI above 200k) is
// applied; see LongContextRates.
//
// The table is code, not configuration: a rate changes by editing a row. Rates
// are USD list prices from the provider's own price sheet at the time noted on
// each row. A model whose price changed on a date, or depends on the time of
// day, has bands in modelBands; each call is priced with the band that covers
// the time it ran.
package pricing

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// Rates is what one model's tokens cost, per million tokens, in USD.
type Rates struct {
	Provider       string  `json:"provider"` // "anthropic", "openai", "google"
	Model          string  `json:"model"`    // the canonical model id the rates belong to
	InputPerM      float64 `json:"input_per_m"`
	CacheReadPerM  float64 `json:"cache_read_per_m"`
	CacheWritePerM float64 `json:"cache_write_per_m"`
	OutputPerM     float64 `json:"output_per_m"`
}

// modelRates keys canonical model ids to their list prices.
var modelRates = map[string]Rates{
	// Anthropic, from anthropic.com/pricing.
	"claude-opus-4.5":   {Provider: "anthropic", Model: "claude-opus-4.5", InputPerM: 5, CacheReadPerM: 0.5, CacheWritePerM: 6.25, OutputPerM: 25},
	"claude-opus-4.6":   {Provider: "anthropic", Model: "claude-opus-4.6", InputPerM: 5, CacheReadPerM: 0.5, CacheWritePerM: 6.25, OutputPerM: 25},
	"claude-opus-4.7":   {Provider: "anthropic", Model: "claude-opus-4.7", InputPerM: 5, CacheReadPerM: 0.5, CacheWritePerM: 6.25, OutputPerM: 25},
	"claude-opus-4.8":   {Provider: "anthropic", Model: "claude-opus-4.8", InputPerM: 5, CacheReadPerM: 0.5, CacheWritePerM: 6.25, OutputPerM: 25},
	"claude-fable-5":    {Provider: "anthropic", Model: "claude-fable-5", InputPerM: 10, CacheReadPerM: 1, CacheWritePerM: 12.5, OutputPerM: 50},
	"claude-sonnet-4.5": {Provider: "anthropic", Model: "claude-sonnet-4.5", InputPerM: 3, CacheReadPerM: 0.3, CacheWritePerM: 3.75, OutputPerM: 15},
	"claude-sonnet-4.6": {Provider: "anthropic", Model: "claude-sonnet-4.6", InputPerM: 3, CacheReadPerM: 0.3, CacheWritePerM: 3.75, OutputPerM: 15},
	"claude-haiku-4.5":  {Provider: "anthropic", Model: "claude-haiku-4.5", InputPerM: 1, CacheReadPerM: 0.1, CacheWritePerM: 1.25, OutputPerM: 5},
	"claude-sonnet-5":   {Provider: "anthropic", Model: "claude-sonnet-5", InputPerM: 2, CacheReadPerM: 0.2, CacheWritePerM: 2.5, OutputPerM: 10},
	// Sonnet 5.5 matches Sonnet 5 on input, 5-minute cache writes, and output.
	// Cache reads are half, 0.05x input instead of 0.1x. agy reports it as
	// claude-sonnet-5-5-<effort>.
	"claude-sonnet-5.5": {Provider: "anthropic", Model: "claude-sonnet-5.5", InputPerM: 2, CacheReadPerM: 0.1, CacheWritePerM: 2.5, OutputPerM: 10},
	"claude-opus-5":     {Provider: "anthropic", Model: "claude-opus-5", InputPerM: 5, CacheReadPerM: 0.5, CacheWritePerM: 6.25, OutputPerM: 25},
	"claude-opus-5.5":   {Provider: "anthropic", Model: "claude-opus-5.5", InputPerM: 4, CacheReadPerM: 0.2, CacheWritePerM: 5, OutputPerM: 20},

	// OpenAI, from openai.com/api/pricing. Codex's gpt-5.x-codex SKUs bill like
	// their base model. OpenAI charges no cache-write fee up to gpt-5.5: writing a
	// cache entry is ordinary input, so the write rate is the input rate. From
	// gpt-5.6 on the sheet prices writes at 1.25x input.
	"gpt-5":              {Provider: "openai", Model: "gpt-5", InputPerM: 1.25, CacheReadPerM: 0.125, CacheWritePerM: 1.25, OutputPerM: 10},
	"gpt-5-codex":        {Provider: "openai", Model: "gpt-5-codex", InputPerM: 1.25, CacheReadPerM: 0.125, CacheWritePerM: 1.25, OutputPerM: 10},
	"gpt-5.1":            {Provider: "openai", Model: "gpt-5.1", InputPerM: 1.25, CacheReadPerM: 0.125, CacheWritePerM: 1.25, OutputPerM: 10},
	"gpt-5.2":            {Provider: "openai", Model: "gpt-5.2", InputPerM: 1.75, CacheReadPerM: 0.175, CacheWritePerM: 1.75, OutputPerM: 14},
	"gpt-5.1-codex":      {Provider: "openai", Model: "gpt-5.1-codex", InputPerM: 1.25, CacheReadPerM: 0.125, CacheWritePerM: 1.25, OutputPerM: 10},
	"gpt-5.1-codex-mini": {Provider: "openai", Model: "gpt-5.1-codex-mini", InputPerM: 0.25, CacheReadPerM: 0.025, CacheWritePerM: 0.25, OutputPerM: 2},
	"gpt-5.2-codex":      {Provider: "openai", Model: "gpt-5.2-codex", InputPerM: 1.75, CacheReadPerM: 0.175, CacheWritePerM: 1.75, OutputPerM: 14},
	"gpt-5.3-codex":      {Provider: "openai", Model: "gpt-5.3-codex", InputPerM: 1.75, CacheReadPerM: 0.175, CacheWritePerM: 1.75, OutputPerM: 14},
	"gpt-5.4":            {Provider: "openai", Model: "gpt-5.4", InputPerM: 2.5, CacheReadPerM: 0.25, CacheWritePerM: 2.5, OutputPerM: 15},
	"gpt-5.4-mini":       {Provider: "openai", Model: "gpt-5.4-mini", InputPerM: 0.75, CacheReadPerM: 0.075, CacheWritePerM: 0.75, OutputPerM: 4.5},
	"gpt-5.5":            {Provider: "openai", Model: "gpt-5.5", InputPerM: 5, CacheReadPerM: 0.5, CacheWritePerM: 5, OutputPerM: 30},
	// GPT-5.6 series, from OpenAI's GPT-5.6 price sheet (current rates; the
	// 2026-07-30 Luna/Terra and 2026-08-21 Sol cuts' earlier rates are bands).
	// Writes bill at 1.25x input.
	"gpt-5.6-sol":   {Provider: "openai", Model: "gpt-5.6-sol", InputPerM: 4, CacheReadPerM: 0.4, CacheWritePerM: 5, OutputPerM: 20},
	"gpt-5.6-terra": {Provider: "openai", Model: "gpt-5.6-terra", InputPerM: 2, CacheReadPerM: 0.2, CacheWritePerM: 2.5, OutputPerM: 12},
	"gpt-5.6-luna":  {Provider: "openai", Model: "gpt-5.6-luna", InputPerM: 0.2, CacheReadPerM: 0.02, CacheWritePerM: 0.25, OutputPerM: 1.2},
	// GPT-6 sol/astra, from OpenAI's GPT-6 price sheet via AgentsView's fallback
	// copy. Writes bill at 1.25x input. 6.1 Sol halves 6 Sol's cached-input rate
	// (0.10 against 0.20), which is the published rate, not a typo. Astra bills
	// 2x past 272K input tokens; that band is not applied here.
	"gpt-6-sol":     {Provider: "openai", Model: "gpt-6-sol", InputPerM: 2, CacheReadPerM: 0.2, CacheWritePerM: 2.5, OutputPerM: 10},
	"gpt-6.1-sol":   {Provider: "openai", Model: "gpt-6.1-sol", InputPerM: 2, CacheReadPerM: 0.1, CacheWritePerM: 2.5, OutputPerM: 10},
	"gpt-6-luna":    {Provider: "openai", Model: "gpt-6-luna", InputPerM: 0.1, CacheReadPerM: 0.01, CacheWritePerM: 0.125, OutputPerM: 0.5},
	"gpt-6.1-terra": {Provider: "openai", Model: "gpt-6.1-terra", InputPerM: 1, CacheReadPerM: 0.05, CacheWritePerM: 1.25, OutputPerM: 5},
	"gpt-6-astra":   {Provider: "openai", Model: "gpt-6-astra", InputPerM: 10, CacheReadPerM: 1, CacheWritePerM: 12.5, OutputPerM: 50},
	// GPT-6.2, from developers.openai.com/api/docs/pricing. Sol keeps 6.1 Sol's
	// rates. Astra is $8 / $0.40 / $40, 20% under GPT-6 Astra on input and output.
	// Writes are the 30-minute rate, 1.25x input. Both reprice above 272k.
	"gpt-6.2-sol":   {Provider: "openai", Model: "gpt-6.2-sol", InputPerM: 2, CacheReadPerM: 0.1, CacheWritePerM: 2.5, OutputPerM: 10},
	"gpt-6.2-astra": {Provider: "openai", Model: "gpt-6.2-astra", InputPerM: 8, CacheReadPerM: 0.4, CacheWritePerM: 10, OutputPerM: 40},

	// Standard, 30-minute cache writes. https://developers.openai.com/api/docs/pricing
	"gpt-6.3-astra": {Provider: "openai", Model: "gpt-6.3-astra", InputPerM: 8, CacheReadPerM: 0.4, CacheWritePerM: 10, OutputPerM: 40},

	// Moonshot, from platform.moonshot.ai/docs/pricing. Kimi For Coding bills by
	// subscription, so kimi-for-coding has no per-token price; the alias serves
	// K2.8 Preview and is priced at that model's API list rates as an
	// equivalent. Callers that use k3 report k3 itself. Moonshot does not bill
	// cache writes separately, so that rate is 0.
	"kimi-k3":           {Provider: "moonshot", Model: "kimi-k3", InputPerM: 3, CacheReadPerM: 0.3, OutputPerM: 15},
	"kimi-k2.8-preview": {Provider: "moonshot", Model: "kimi-k2.8-preview", InputPerM: 0.95, CacheReadPerM: 0.19, OutputPerM: 4},
	"kimi-k2.7-code":    {Provider: "moonshot", Model: "kimi-k2.7-code", InputPerM: 0.95, CacheReadPerM: 0.19, OutputPerM: 4},
	"kimi-k2.6":         {Provider: "moonshot", Model: "kimi-k2.6", InputPerM: 0.95, CacheReadPerM: 0.16, OutputPerM: 4},

	// DeepSeek, from deepseek.com pricing. Gateways spell it plain: deepseek-flash.
	// These are the off-peak rates; the peak windows are in modelBands.
	"deepseek-v4-flash": {Provider: "deepseek", Model: "deepseek-v4-flash", InputPerM: 0.15, CacheReadPerM: 0.003, CacheWritePerM: 0.15, OutputPerM: 0.6},
	"deepseek-v4-pro":   {Provider: "deepseek", Model: "deepseek-v4-pro", InputPerM: 0.66, CacheReadPerM: 0.022, CacheWritePerM: 0.66, OutputPerM: 1.98},

	// Google, from ai.google.dev/gemini-api/docs/pricing. agy reports these as
	// gemini-4-neon-medium and the like; thinking level is not a different SKU.
	"gemini-2.5-flash": {Provider: "google", Model: "gemini-2.5-flash", InputPerM: 0.3, CacheReadPerM: 0.03, CacheWritePerM: 0.3, OutputPerM: 2.5},
	"gemini-2.5-pro":   {Provider: "google", Model: "gemini-2.5-pro", InputPerM: 1.25, CacheReadPerM: 0.31, CacheWritePerM: 1.25, OutputPerM: 10},
	"gemini-3-flash":   {Provider: "google", Model: "gemini-3-flash", InputPerM: 0.5, CacheReadPerM: 0.05, CacheWritePerM: 0.5, OutputPerM: 3},
	"gemini-3-pro":     {Provider: "google", Model: "gemini-3-pro", InputPerM: 2, CacheReadPerM: 0.2, CacheWritePerM: 2, OutputPerM: 12},
	"gemini-3.1-pro":   {Provider: "google", Model: "gemini-3.1-pro", InputPerM: 2, CacheReadPerM: 0.2, CacheWritePerM: 2, OutputPerM: 12},
	// 3.8 Flash's intro rate is in modelBands until 2027-01-01; this row is the
	// published post-intro rate. Writes are implicit cache only, billed as input.
	"gemini-3.8-flash": {Provider: "google", Model: "gemini-3.8-flash", InputPerM: 1.5, CacheReadPerM: 0.15, CacheWritePerM: 1.5, OutputPerM: 7.5},
	// https://ai.google.dev/gemini-api/docs/pricing#gemini-helium
	"gemini-helium":     {Provider: "google", Model: "gemini-helium", InputPerM: 1.5, CacheReadPerM: 0.075, CacheWritePerM: 1.5, OutputPerM: 7.5},
	"gemini-4-hydrogen": {Provider: "google", Model: "gemini-4-hydrogen", InputPerM: 1.5, CacheReadPerM: 0.075, CacheWritePerM: 1.5, OutputPerM: 7.5},
	// Argon's intro rate is in modelBands until 2026-12-01.
	"gemini-4-argon":  {Provider: "google", Model: "gemini-4-argon", InputPerM: 4, CacheReadPerM: 0.2, CacheWritePerM: 4, OutputPerM: 20},
	"gemini-4-carbon": {Provider: "google", Model: "gemini-4-carbon", InputPerM: 4, CacheReadPerM: 0.2, CacheWritePerM: 4, OutputPerM: 20},
	"gemini-4-neon":   {Provider: "google", Model: "gemini-4-neon", InputPerM: 3, CacheReadPerM: 0.15, CacheWritePerM: 3, OutputPerM: 15},

	// xAI, from docs.x.ai/developers/pricing. grok-4.7-build-fast is 2x the
	// 4.7 rates and is served only in Cursor/Grok Build; the CLI still reports it.
	"grok-4.5":            {Provider: "xai", Model: "grok-4.5", InputPerM: 2, CacheReadPerM: 0.3, CacheWritePerM: 2, OutputPerM: 6},
	"grok-4.6":            {Provider: "xai", Model: "grok-4.6", InputPerM: 2, CacheReadPerM: 0.5, CacheWritePerM: 2, OutputPerM: 6},
	"grok-4.7":            {Provider: "xai", Model: "grok-4.7", InputPerM: 2, CacheReadPerM: 0.5, CacheWritePerM: 2, OutputPerM: 6},
	"grok-4.7-build-fast": {Provider: "xai", Model: "grok-4.7-build-fast", InputPerM: 4, CacheReadPerM: 1, CacheWritePerM: 4, OutputPerM: 12},
}

// Band is a rate row that applies for a window of time. A call is priced with
// the last band of its model that covers it, so later entries win where windows
// overlap: DeepSeek's peak hours override the off-peak base, and a rate cut
// overrides the older rate. modelRates is the fallback when no band covers a
// call.
type Band struct {
	InputPerM      float64 `json:"input_per_m"`
	CacheReadPerM  float64 `json:"cache_read_per_m"`
	CacheWritePerM float64 `json:"cache_write_per_m"`
	OutputPerM     float64 `json:"output_per_m"`
	// From is the first day the band applies and To the first day it no longer
	// does, both UTC midnight. Zero is open-ended.
	From time.Time `json:"from,omitzero"`
	To   time.Time `json:"to,omitzero"`
	// StartHour and EndHour bound the hour of the UTC day, [StartHour, EndHour).
	// Both zero means the whole day.
	StartHour int `json:"start_hour,omitempty"`
	EndHour   int `json:"end_hour,omitempty"`
}

// day is a UTC midnight, for a band's date edge.
func day(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

// modelBands holds the rates that apply only inside a window, keyed like
// modelRates. Later bands override earlier ones where both cover a call.
var modelBands = map[string][]Band{
	// OpenAI's 2026-07-30 and 2026-08-21 price cuts, as the earlier rates.
	"gpt-5.6-luna":  {{InputPerM: 1, CacheReadPerM: 0.1, CacheWritePerM: 1.25, OutputPerM: 6, To: day(2026, 7, 30)}},
	"gpt-5.6-terra": {{InputPerM: 2.5, CacheReadPerM: 0.25, CacheWritePerM: 3.125, OutputPerM: 15, To: day(2026, 7, 30)}},
	"gpt-5.6-sol":   {{InputPerM: 5, CacheReadPerM: 0.5, CacheWritePerM: 6.25, OutputPerM: 30, To: day(2026, 8, 21)}},
	// https://api-docs.deepseek.com/quick_start/pricing
	// Peak hours apply only after the split on eligible weekdays.
	"deepseek-v4-flash": {
		{InputPerM: 0.14, CacheReadPerM: 0.0028, CacheWritePerM: 0.14, OutputPerM: 0.28, To: day(2026, 8, 17)},
		{InputPerM: 0.22, CacheReadPerM: 0.007, CacheWritePerM: 0.22, OutputPerM: 0.66, From: day(2026, 8, 17), To: day(2026, 9, 10)},
		{InputPerM: 0.3, CacheReadPerM: 0.006, CacheWritePerM: 0.3, OutputPerM: 1.2, From: day(2026, 8, 17), StartHour: 1, EndHour: 4},
		{InputPerM: 0.3, CacheReadPerM: 0.006, CacheWritePerM: 0.3, OutputPerM: 1.2, From: day(2026, 8, 17), StartHour: 6, EndHour: 10},
	},
	"deepseek-v4-pro": {
		{InputPerM: 0.435, CacheReadPerM: 0.003625, CacheWritePerM: 0.435, OutputPerM: 0.87, To: day(2026, 8, 17)},
		{InputPerM: 1.32, CacheReadPerM: 0.044, CacheWritePerM: 1.32, OutputPerM: 3.96, From: day(2026, 8, 17), StartHour: 1, EndHour: 4},
		{InputPerM: 1.32, CacheReadPerM: 0.044, CacheWritePerM: 1.32, OutputPerM: 3.96, From: day(2026, 8, 17), StartHour: 6, EndHour: 10},
	},
	"gemini-4-argon": {
		{InputPerM: 2, CacheReadPerM: 0.1, CacheWritePerM: 2, OutputPerM: 10, To: day(2026, 12, 1)},
	},
	"gemini-4-carbon": {
		{InputPerM: 2, CacheReadPerM: 0.1, CacheWritePerM: 2, OutputPerM: 10, To: day(2026, 12, 1)},
	},
	"gemini-3.8-flash": {
		{InputPerM: 0.75, CacheReadPerM: 0.075, CacheWritePerM: 0.75, OutputPerM: 3.75, To: day(2027, 1, 1)},
	},
}

// Both UTC peak windows fall on the same calendar day in China.
// State Council holiday schedules, notices 2025/7 and 2026/10. The split
// started in August 2026. Add the next schedule once announced.
func deepseekOffDay(at time.Time) bool {
	if day := at.Weekday(); day == time.Saturday || day == time.Sunday {
		return true
	}
	year, month, day := at.Date()
	md := int(month)*100 + day
	switch year {
	case 2026:
		return md >= 925 && md <= 927 || md >= 1001 && md <= 1007
	case 2027:
		return md <= 103 || md >= 205 && md <= 213 || md >= 403 && md <= 405 || md >= 501 && md <= 505 || md == 609 || md == 915 || md >= 1001 && md <= 1007
	}
	return false
}

// covers reports whether a call at the given time is inside the band.
func (b Band) covers(at time.Time) bool {
	if !b.From.IsZero() && at.Before(b.From) {
		return false
	}
	if !b.To.IsZero() && !at.Before(b.To) {
		return false
	}
	if b.StartHour == 0 && b.EndHour == 0 {
		return true
	}
	hour := at.UTC().Hour()
	if b.StartHour < b.EndHour {
		return hour >= b.StartHour && hour < b.EndHour
	}
	return hour >= b.StartHour || hour < b.EndHour
}

// aliasRules map what the CLIs actually report to a canonical row. Patterns are
// matched against the normalized id: lowercased, with any "provider/" prefix
// and any "-YYYYMMDD" snapshot suffix removed. An id nothing matches stays
// unpriced, which callers report rather than guess.
var aliasRules = []struct {
	re    *regexp.Regexp
	model string
}{
	{regexp.MustCompile(`^claude-opus-4[-.]5`), "claude-opus-4.5"},
	{regexp.MustCompile(`^claude-opus-4[-.]6`), "claude-opus-4.6"},
	{regexp.MustCompile(`^claude-opus-4[-.]7`), "claude-opus-4.7"},
	{regexp.MustCompile(`^claude-opus-4[-.]8`), "claude-opus-4.8"},
	{regexp.MustCompile(`^claude-opus-5[-.]5`), "claude-opus-5.5"},
	{regexp.MustCompile(`^claude-5[-.]5-opus`), "claude-opus-5.5"},
	{regexp.MustCompile(`^claude-opus-5`), "claude-opus-5"},
	{regexp.MustCompile(`^claude-fable-5$`), "claude-fable-5"},
	{regexp.MustCompile(`^claude-sonnet-4[-.]5`), "claude-sonnet-4.5"},
	{regexp.MustCompile(`^claude-sonnet-4[-.]6`), "claude-sonnet-4.6"},
	{regexp.MustCompile(`^claude-sonnet-5[-.]5`), "claude-sonnet-5.5"},
	{regexp.MustCompile(`^claude-5[-.]5-sonnet`), "claude-sonnet-5.5"},
	{regexp.MustCompile(`^claude-sonnet-5`), "claude-sonnet-5"},
	{regexp.MustCompile(`^claude-5-sonnet`), "claude-sonnet-5"},
	{regexp.MustCompile(`^claude-haiku-4[-.]5`), "claude-haiku-4.5"},
	// Codex spells its models with underscores and date snapshots: gpt_5.1-codex-max-xhigh → gpt-5.1-codex.
	{regexp.MustCompile(`^gpt[-_]5\.1-codex-mini`), "gpt-5.1-codex-mini"},
	{regexp.MustCompile(`^gpt[-_]5\.1-codex`), "gpt-5.1-codex"},
	{regexp.MustCompile(`^gpt[-_]5\.1$`), "gpt-5.1"},
	{regexp.MustCompile(`^gpt[-_]5[-.]2-codex`), "gpt-5.2-codex"},
	{regexp.MustCompile(`^gpt[-_]5[.]2$`), "gpt-5.2"},
	{regexp.MustCompile(`^gpt[-_]5[-.]5`), "gpt-5.5"},
	{regexp.MustCompile(`^gpt-6[.]3-astra(-(low|medium|high|xhigh|max|[0-9]{4}-[0-9]{2}-[0-9]{2}))?$`), "gpt-6.3-astra"},
	{regexp.MustCompile(`^gpt[-_]6[.]2-sol`), "gpt-6.2-sol"},
	{regexp.MustCompile(`^gpt[-_]6[.]2-astra`), "gpt-6.2-astra"},
	{regexp.MustCompile(`^gpt[-_]6[.]1-sol`), "gpt-6.1-sol"},
	{regexp.MustCompile(`^gpt[-_]6[.]1-terra`), "gpt-6.1-terra"},
	{regexp.MustCompile(`^gpt[-_]6-luna`), "gpt-6-luna"},
	{regexp.MustCompile(`^gpt[-_]6-sol`), "gpt-6-sol"},
	{regexp.MustCompile(`^gpt[-_]6-astra`), "gpt-6-astra"},
	{regexp.MustCompile(`^gpt[-_]5[.]6-sol`), "gpt-5.6-sol"},
	{regexp.MustCompile(`^gpt[-_]5[.]6-terra`), "gpt-5.6-terra"},
	{regexp.MustCompile(`^gpt[-_]5[.]6-luna`), "gpt-5.6-luna"},
	{regexp.MustCompile(`^gpt[-_]5[.]4-mini`), "gpt-5.4-mini"},
	{regexp.MustCompile(`^gpt[-_]5[.]4`), "gpt-5.4"},
	{regexp.MustCompile(`^gpt[-_]5[.]3-codex`), "gpt-5.3-codex"},
	// Codex effort tiers ride the base SKU's price.
	{regexp.MustCompile(`^gpt[-_]5[.]3-codex-spark`), "gpt-5.3-codex"},
	// Kimi. k3 is what a k3 caller reports; kimi-for-coding is the coding plan's
	// reported name, which the plan serves as kimi-k2.8-preview, and
	// kimi-for-coding-highspeed is the K2.7 Code highspeed variant. Hosts add
	// tags and a gateway's prefix.
	{regexp.MustCompile(`^k3$`), "kimi-k3"},
	{regexp.MustCompile(`^k3-agent$`), "kimi-k3"},
	{regexp.MustCompile(`^kimi-k3`), "kimi-k3"},
	{regexp.MustCompile(`^kimi-k2[.]8`), "kimi-k2.8-preview"},
	{regexp.MustCompile(`^kimi-for-coding-highspeed$`), "kimi-k2.7-code"},
	{regexp.MustCompile(`^kimi-for-coding$`), "kimi-k2.8-preview"},
	{regexp.MustCompile(`^kimi-k2[.]7-code`), "kimi-k2.7-code"},
	{regexp.MustCompile(`^kimi-k2[.]6`), "kimi-k2.6"},
	{regexp.MustCompile(`^gpt[-_]5-codex`), "gpt-5-codex"},
	{regexp.MustCompile(`^gpt[-_]5$`), "gpt-5"},
	{regexp.MustCompile(`^gemini-helium-(low|medium|high|xhigh|max)$`), "gemini-helium"},
	{regexp.MustCompile(`^gemini-4-neon-(low|medium|high|xhigh|max)$`), "gemini-4-neon"},
	{regexp.MustCompile(`^gemini-4-argon-(low|medium|high|xhigh|max)$`), "gemini-4-argon"},
	{regexp.MustCompile(`^gemini-4-carbon-(low|medium|high|xhigh|max)$`), "gemini-4-carbon"},
	{regexp.MustCompile(`^gemini-4-hydrogen-(low|medium|high|xhigh|max)$`), "gemini-4-hydrogen"},
	// 3.8 before the gemini-3 flash prefix, or agy's gemini-3.8-flash-high
	// prices as Gemini 3 Flash.
	{regexp.MustCompile(`^gemini-3[.]8.*flash`), "gemini-3.8-flash"},
	{regexp.MustCompile(`^gemini-3[.]1.*pro`), "gemini-3.1-pro"},
	{regexp.MustCompile(`^gemini-3.*flash`), "gemini-3-flash"},
	{regexp.MustCompile(`^gemini-3.*pro`), "gemini-3-pro"},
	{regexp.MustCompile(`^gemini-2\.5.*flash`), "gemini-2.5-flash"},
	{regexp.MustCompile(`^gemini-2\.5.*pro`), "gemini-2.5-pro"},
	// build-fast before the 4.7 prefix.
	{regexp.MustCompile(`^grok-4[.]7-build-fast`), "grok-4.7-build-fast"},
	{regexp.MustCompile(`^grok-4[.]7`), "grok-4.7"},
	{regexp.MustCompile(`^grok-4[.]6`), "grok-4.6"},
	{regexp.MustCompile(`^grok-4[.]5`), "grok-4.5"},
	{regexp.MustCompile(`^deepseek(-v4([.]1)?)?-flash(-[0-9]{4}|-vision-exp)?$`), "deepseek-v4-flash"},
	{regexp.MustCompile(`^deepseek(-v4)?-pro(-[0-9]{4})?$`), "deepseek-v4-pro"},
}

var (
	snapshotSuffix   = regexp.MustCompile(`-\d{8}$`)
	variantTagSuffix = regexp.MustCompile(`\[[^\]]*\]$`)
)

// List returns every rate row, sorted by provider and model. Hosts embed this to
// show the table or to drive their own lookup; the CLI's pricing command is a
// thin projection over it.
func List() []Rates {
	rows := make([]Rates, 0, len(modelRates))
	for _, rates := range modelRates {
		rows = append(rows, rates)
	}
	slices.SortFunc(rows, func(a, b Rates) int {
		return cmp.Or(
			strings.Compare(a.Provider, b.Provider),
			strings.Compare(a.Model, b.Model),
		)
	})
	return rows
}

// resolve finds the canonical row a reported model id belongs to. The second
// return value is false when no row matches.
func resolve(model string) (string, bool) {
	id := normalizeModelID(model)
	if id == "" {
		return "", false
	}
	if _, ok := modelRates[id]; ok {
		return id, true
	}
	for _, rule := range aliasRules {
		if rule.re.MatchString(id) {
			return rule.model, true
		}
	}
	return "", false
}

// PriceForModel finds the list prices for a model id the way a CLI reports it,
// ignoring time: the model's current row. The second return value is false when
// no row matches: the caller keeps the tokens, reports the model as unpriced,
// and charges nothing.
func PriceForModel(model string) (Rates, bool) {
	id, ok := resolve(model)
	if !ok {
		return Rates{}, false
	}
	return modelRates[id], true
}

// RatesAt finds the rates for a model call made at a given time. A model whose
// price changed on a date, or depends on the time of day, is priced by its band
// for that time; otherwise by its one row. A zero time has nothing to choose
// with, so it takes the model's row.
func RatesAt(model string, at time.Time) (Rates, bool) {
	id, ok := resolve(model)
	if !ok {
		return Rates{}, false
	}
	return ratesFor(id, at), true
}

// ratesFor resolves the rate row of a canonical model, with the band that
// covers at applied.
func ratesFor(id string, at time.Time) Rates {
	rates := modelRates[id]
	if at.IsZero() {
		return rates
	}
	for _, band := range modelBands[id] {
		if rates.Provider == "deepseek" && band.EndHour != 0 && deepseekOffDay(at.UTC()) {
			continue
		}
		if band.covers(at) {
			rates.InputPerM, rates.CacheReadPerM = band.InputPerM, band.CacheReadPerM
			rates.CacheWritePerM, rates.OutputPerM = band.CacheWritePerM, band.OutputPerM
		}
	}
	return rates
}

// longContextAbove is the OpenAI prompt size, input plus cached tokens, above
// which the whole request is repriced. It is a pricing boundary, not the
// context limit: a 900K-token request pays the long-context rate.
const longContextAbove = 272_000

// grokLongContextFrom is inclusive: xAI bills the long-context rate once the
// prompt reaches 200k tokens.
const grokLongContextFrom = 200_000

type longContextRule struct {
	// From is the first prompt size that pays the long-context multipliers.
	// OpenAI's sheet is exclusive of 272k, so From is 272001.
	From      int64
	InputMul  float64
	CacheMul  float64
	OutputMul float64
}

var openaiLongContext = longContextRule{From: longContextAbove + 1, InputMul: 2, CacheMul: 2, OutputMul: 1.5}

var grokLongContext = longContextRule{From: grokLongContextFrom, InputMul: 2, CacheMul: 2, OutputMul: 2}

var grokFastLongContext = longContextRule{From: grokLongContextFrom, InputMul: 1.5, CacheMul: 1.5, OutputMul: 1.5}

// longContextRules are the rows whose price sheet bills a large prompt at a
// different rate. Claude and Gemini bill flat, so they are not here.
var longContextRules = map[string]longContextRule{
	"gpt-5.4":             openaiLongContext,
	"gpt-5.5":             openaiLongContext,
	"gpt-5.6-luna":        openaiLongContext,
	"gpt-5.6-sol":         openaiLongContext,
	"gpt-5.6-terra":       openaiLongContext,
	"gpt-6-astra":         openaiLongContext,
	"gpt-6-luna":          openaiLongContext,
	"gpt-6-sol":           openaiLongContext,
	"gpt-6.1-sol":         openaiLongContext,
	"gpt-6.1-terra":       openaiLongContext,
	"gpt-6.2-sol":         openaiLongContext,
	"gpt-6.2-astra":       openaiLongContext,
	"gpt-6.3-astra":       openaiLongContext,
	"grok-4.5":            grokLongContext,
	"grok-4.6":            grokLongContext,
	"grok-4.7":            grokLongContext,
	"grok-4.7-build-fast": grokFastLongContext,
}

// LongContextRates returns the rates for a request whose prompt is over the
// model's long-context threshold. OpenAI multiplies input and cached tokens at
// 2x and output at 1.5x; Grok 4.5–4.7 doubles every token type; Grok 4.7 Build
// Fast is 1.5x its already-doubled base. The second result is false when the
// model has no long-context tier; those requests are priced by RatesAt.
func LongContextRates(model string, at time.Time) (Rates, bool) {
	id, ok := resolve(model)
	if !ok {
		return Rates{}, false
	}
	rule, ok := longContextRules[id]
	if !ok {
		return Rates{}, false
	}
	rates := ratesFor(id, at)
	rates.InputPerM *= rule.InputMul
	rates.CacheReadPerM *= rule.CacheMul
	rates.CacheWritePerM *= rule.CacheMul
	rates.OutputPerM *= rule.OutputMul
	return rates, true
}

// Bands returns a model's time-dependent rate rows in the order they apply, and
// nil when its price never changed and has no time of day. It resolves the id
// the way PriceForModel does.
func Bands(model string) []Band {
	id, ok := resolve(model)
	if !ok {
		return nil
	}
	return slices.Clone(modelBands[id])
}

// normalizeModelID is the shape CLIs agree on after removing decoration:
// lowercase, no provider prefix, no date snapshot suffix, underscores from
// Codex spelling made dashes.
func normalizeModelID(model string) string {
	id := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	id = snapshotSuffix.ReplaceAllString(id, "")
	// Hosts stack tags: kimi-code-cn/k3[1M][1m].
	for {
		trimmed := variantTagSuffix.ReplaceAllString(id, "")
		if trimmed == id {
			break
		}
		id = trimmed
	}
	id = strings.ReplaceAll(id, "_", "-")
	return id
}

// Cost prices one model call at the model's current rate. Unknown models cost
// nothing and say so.
func Cost(u engine.TokenUsage) (float64, bool) {
	return costAt(u, time.Time{})
}

// CostAt prices one model call made at a given time, with the rate that was in
// force then. A call whose prompt reaches the model's long-context threshold
// is priced as a whole at that tier. OpenAI's threshold is exclusive of 272k;
// xAI's includes 200k.
func CostAt(u engine.TokenUsage, at time.Time) (float64, bool) {
	return costAt(u, at)
}

func costAt(u engine.TokenUsage, at time.Time) (float64, bool) {
	id, ok := resolve(u.Model)
	if !ok {
		return 0, false
	}
	rates := ratesFor(id, at)
	prompt := u.Input + u.CacheRead + u.CacheWrite
	if rule, has := longContextRules[id]; has && prompt >= rule.From {
		rates.InputPerM *= rule.InputMul
		rates.CacheReadPerM *= rule.CacheMul
		rates.CacheWritePerM *= rule.CacheMul
		rates.OutputPerM *= rule.OutputMul
	}
	return rates.Cost(u), true
}

// Cost prices tokens already attributed to this model's rates.
func (r Rates) Cost(u engine.TokenUsage) float64 {
	return tokensCost(u.Input, r.InputPerM) +
		tokensCost(u.Output, r.OutputPerM) +
		tokensCost(u.CacheRead, r.CacheReadPerM) +
		tokensCost(u.CacheWrite, r.CacheWritePerM)
}

func tokensCost(tokens int64, perM float64) float64 {
	if tokens <= 0 || perM <= 0 {
		return 0
	}
	return float64(tokens) * perM / 1_000_000
}

// Totals is the token and cost roll-up of one session's usage events.
type Totals struct {
	// ByModel attributes tokens to the model that ran them, priced or not.
	ByModel map[string]engine.TokenUsage
	// CostUSD is the estimated spend over every priced model.
	CostUSD float64
	// Unpriced lists the models that ran tokens but have no rate row, so the
	// caller can say the cost is a lower bound instead of a number.
	Unpriced []string
}

// Sum rolls a transcript's usage events up by model and prices each call with
// the rates in force when it ran. Usage riders on other events count the same as
// usage events. Unknown models cost nothing and are named in Unpriced.
func Sum(events []engine.Event) Totals {
	t := Totals{ByModel: map[string]engine.TokenUsage{}}
	unpriced := map[string]bool{}
	for _, e := range events {
		if e.Usage == nil {
			continue
		}
		u := *e.Usage
		name := u.Model
		if name == "" {
			name = "unknown"
		}
		u.Model = ""
		sum := t.ByModel[name]
		sum.Input += u.Input
		sum.Output += u.Output
		sum.CacheRead += u.CacheRead
		sum.CacheWrite += u.CacheWrite
		t.ByModel[name] = sum
		cost, ok := CostAt(engine.TokenUsage{Model: name, Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite}, e.Time)
		if !ok {
			unpriced[name] = true
			continue
		}
		t.CostUSD += cost
	}
	for model := range unpriced {
		t.Unpriced = append(t.Unpriced, model)
	}
	slices.Sort(t.Unpriced)
	return t
}
