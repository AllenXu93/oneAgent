package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Usage is what a CLI says about the user's quota.
type Usage struct {
	Plan    string        `json:"plan,omitempty"`
	Windows []UsageWindow `json:"windows"`
	// Raw is the CLI's own answer, so what could not be read is not lost.
	Raw string `json:"raw,omitempty"`
}

// UsageWindow is one quota window.
type UsageWindow struct {
	Name        string    `json:"name"`
	UsedPercent float64   `json:"used_percent"`
	ResetsAt    time.Time `json:"resets_at,omitzero"`
	Disabled    bool      `json:"disabled,omitempty"`
	// Resets is the CLI's wording of the reset time when ResetsAt could not be read.
	Resets string `json:"resets,omitempty"`
}

// UsageReporter is optional: a driver implements it when its CLI can report the quota
// without spending any.
type UsageReporter interface {
	Usage(ctx context.Context, bin string, env []string) (Usage, error)
}

// usageWait bounds a CLI that is asked for its usage.
const usageWait = 30 * time.Second

// Older builds can treat /usage as a prompt. Check for the standalone
// command before sending anything, and never submit a prompt as a fallback.
func (agyDriver) Usage(ctx context.Context, bin string, env []string) (Usage, error) {
	if bin == "" {
		return Usage{}, exec.ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, usageWait)
	defer cancel()
	help := exec.CommandContext(ctx, bin, "--help")
	help.Env = env
	info, err := help.CombinedOutput()
	if err != nil {
		return Usage{}, fmt.Errorf("Antigravity --help: %w", err)
	}
	if !agyUsageCommand.Match(info) {
		return Usage{}, errors.New("请升级 Antigravity CLI 以使用独立的 usage 命令")
	}
	cmd := exec.CommandContext(ctx, bin, "usage", "--output-format", "json")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return Usage{}, fmt.Errorf("Antigravity usage: %w", err)
	}
	return parseAgyQuota(out)
}

var agyUsageCommand = regexp.MustCompile("(?m)^[ \\t]*usage[ \\t]+")

func parseAgyQuota(data []byte) (Usage, error) {
	var answer struct {
		Status   string `json:"status"`
		Turns    int    `json:"num_turns"`
		Response string `json:"response"`
		Command  struct {
			Name string `json:"name"`
			Data struct {
				Groups []struct {
					Name    string `json:"name"`
					Buckets []struct {
						Name      string   `json:"name"`
						Window    string   `json:"window"`
						Remaining *float64 `json:"remaining_fraction"`
						Reset     string   `json:"reset_time"`
						Disabled  bool     `json:"disabled"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return Usage{}, fmt.Errorf("Antigravity usage: %w", err)
	}
	if answer.Status != "SUCCESS" || answer.Turns != 0 || answer.Command.Name != "usage" {
		return Usage{}, errors.New("Antigravity 未返回有效的额度报告")
	}
	u := Usage{Raw: string(data)}
	for _, group := range answer.Command.Data.Groups {
		for _, b := range group.Buckets {
			name := strings.TrimSuffix(b.Name, " Remaining")
			switch b.Window {
			case "weekly":
				name = "Weekly Limit"
			case "5h":
				name = "Five Hour Limit"
			}
			if name == "" || group.Name == "" {
				continue
			}
			w := UsageWindow{Name: group.Name + " · " + name, Disabled: b.Disabled}
			if !b.Disabled {
				if b.Remaining == nil || *b.Remaining < 0 || *b.Remaining > 1 {
					continue
				}
				w.UsedPercent = math.Round((1-*b.Remaining)*10000) / 100
			}
			w.setReset(b.Reset)
			u.Windows = append(u.Windows, w)
		}
	}
	if len(answer.Command.Data.Groups) == 0 {
		u.Windows = parseAgyUsage(answer.Response).Windows
	}
	if len(u.Windows) == 0 {
		return Usage{}, errors.New("Antigravity 暂时没有可读的额度")
	}
	return u, nil
}

func (w *UsageWindow) setReset(when string) {
	if at, err := time.Parse(time.RFC3339, when); err == nil {
		w.ResetsAt = at.UTC()
	} else {
		w.Resets = when
	}
}

func parseAgyUsage(text string) Usage {
	usage := Usage{Windows: []UsageWindow{}, Raw: text}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Split(strings.TrimRight(line, "\r"), "\t")
		if len(fields) != 4 {
			continue
		}
		group, limit := strings.TrimSpace(fields[0]), strings.TrimSpace(fields[1])
		windowName, ok := strings.CutSuffix(limit, " Remaining")
		if group == "" || windowName == "" || !ok {
			continue
		}
		window := UsageWindow{Name: group + " · " + windowName}
		value := strings.TrimSpace(fields[2])
		if value == "disabled" {
			window.Disabled = true
		} else {
			number, percent := strings.CutSuffix(value, "%")
			remaining, err := strconv.ParseFloat(number, 64)
			if !percent || err != nil || !(remaining >= 0 && remaining <= 100) {
				continue
			}
			window.UsedPercent = 100 - remaining
		}
		window.setReset(strings.TrimSpace(fields[3]))
		usage.Windows = append(usage.Windows, window)
	}
	return usage
}

// The SDK control stream needs neither a user message nor a transcript scan.
// Skip hooks and MCP servers on these background reads.
func (claudeDriver) Usage(ctx context.Context, bin string, env []string) (Usage, error) {
	if bin == "" {
		return Usage{}, exec.ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, usageWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-p", "--input-format", "stream-json", "--output-format", "stream-json",
		"--verbose", "--no-session-persistence", "--strict-mcp-config", "--settings", `{"disableAllHooks":true}`)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(`{"type":"control_request","request_id":"quota","request":{"subtype":"get_usage","skip_behaviors":true}}` + "\n")
	out, err := cmd.Output()
	if err != nil {
		return Usage{}, fmt.Errorf("claude get_usage: %w", err)
	}
	for line := range bytes.Lines(out) {
		var msg struct {
			Type     string `json:"type"`
			Response struct {
				ID      string          `json:"request_id"`
				Subtype string          `json:"subtype"`
				Error   string          `json:"error"`
				Data    json.RawMessage `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal(line, &msg) != nil || msg.Type != "control_response" || msg.Response.ID != "quota" {
			continue
		}
		if msg.Response.Subtype == "success" {
			return parseClaudeQuota(msg.Response.Data)
		}
		reason := strings.ToLower(msg.Response.Error)
		if strings.Contains(reason, "not supported") || strings.Contains(reason, "unknown request") || strings.Contains(reason, "unknown control") {
			return legacyClaudeUsage(ctx, bin, env)
		}
		return Usage{}, errors.New("Claude Code 额度查询失败")
	}
	return Usage{}, errors.New("Claude Code 未返回 get_usage 控制响应")
}

type claudeQuotaWindow struct {
	Name  string   `json:"display_name"`
	Used  *float64 `json:"utilization"`
	Reset string   `json:"resets_at"`
}

func parseClaudeQuota(data []byte) (Usage, error) {
	var reply struct {
		Plan      string `json:"subscription_type"`
		Available *bool  `json:"rate_limits_available"`
		Limits    *struct {
			Session claudeQuotaWindow   `json:"five_hour"`
			Week    claudeQuotaWindow   `json:"seven_day"`
			Apps    claudeQuotaWindow   `json:"seven_day_oauth_apps"`
			Opus    claudeQuotaWindow   `json:"seven_day_opus"`
			Sonnet  claudeQuotaWindow   `json:"seven_day_sonnet"`
			Models  []claudeQuotaWindow `json:"model_scoped"`
		} `json:"rate_limits"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return Usage{}, fmt.Errorf("claude get_usage: %w", err)
	}
	u := Usage{Plan: reply.Plan, Raw: string(data), Windows: []UsageWindow{}}
	if reply.Available != nil && !*reply.Available {
		return u, nil
	}
	limits := reply.Limits
	if limits == nil {
		return Usage{}, errors.New("Claude Code 订阅额度暂时不可用")
	}
	add := func(name string, b claudeQuotaWindow) {
		if b.Used == nil || *b.Used < 0 {
			return
		}
		for _, w := range u.Windows {
			if strings.EqualFold(w.Name, name) {
				return
			}
		}
		w := UsageWindow{Name: name, UsedPercent: *b.Used}
		w.setReset(b.Reset)
		u.Windows = append(u.Windows, w)
	}
	add("Current session", limits.Session)
	add("Current week (all models)", limits.Week)
	add("OAuth apps · Weekly Limit", limits.Apps)
	add("Opus · Weekly Limit", limits.Opus)
	add("Sonnet · Weekly Limit", limits.Sonnet)
	for _, b := range limits.Models {
		if b.Name != "" {
			add(b.Name+" · Weekly Limit", b)
		}
	}
	if len(u.Windows) == 0 {
		return Usage{}, errors.New("Claude Code 未返回可用的额度窗口")
	}
	return u, nil
}

// Only an explicit unsupported-control reply warrants a legacy text query.
func legacyClaudeUsage(ctx context.Context, bin string, env []string) (Usage, error) {
	cmd := exec.CommandContext(ctx, bin, "-p", "/usage", "--output-format", "json", "--no-session-persistence", "--strict-mcp-config", "--settings", `{"disableAllHooks":true}`)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return Usage{}, fmt.Errorf("claude /usage: %w", err)
	}
	var answer struct {
		IsError bool   `json:"is_error"`
		Result  string `json:"result"`
	}
	if err = json.Unmarshal(out, &answer); err != nil {
		return Usage{}, fmt.Errorf("claude /usage: %w", err)
	}
	if answer.IsError {
		return Usage{}, errors.New("claude /usage: " + answer.Result)
	}
	return parseClaudeUsage(answer.Result, time.Now()), nil
}

var (
	claudePlan   = regexp.MustCompile(`^You are currently using (?:your )?(.+?) to power`)
	claudeWindow = regexp.MustCompile(`^([^:]+): (\d+(?:\.\d+)?)% used(?: · resets (.+))?$`)
	claudeReset  = regexp.MustCompile(`^(.+?) \(([^)]+)\)$`)
)

// parseClaudeUsage reads the text of /usage as of claude 2.1.318: a first line naming
// the plan, then one "Name: N% used · resets WHEN (ZONE)" line per window. Anything
// else, such as the tips that follow, is left in Raw.
func parseClaudeUsage(text string, now time.Time) Usage {
	usage := Usage{Windows: []UsageWindow{}, Raw: text}
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if m := claudePlan.FindStringSubmatch(line); m != nil && i == 0 {
			usage.Plan = m[1]
		}
		m := claudeWindow.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		used, _ := strconv.ParseFloat(m[2], 64)
		window := UsageWindow{Name: m[1], UsedPercent: used}
		if m[3] != "" {
			if at, ok := parseClaudeReset(m[3], now); ok {
				window.ResetsAt = at
			} else {
				window.Resets = m[3]
			}
		}
		usage.Windows = append(usage.Windows, window)
	}
	return usage
}

// parseClaudeReset reads "Nov 5, 11:39am (Asia/Singapore)", or just "11:39am (...)" for
// today, or "4pm". The text has no year, and a reset is always ahead, so a date that
// would be past is next year's.
func parseClaudeReset(text string, now time.Time) (time.Time, bool) {
	zone := now.Location()
	if m := claudeReset.FindStringSubmatch(text); m != nil {
		text = m[1]
		loc, err := time.LoadLocation(m[2])
		if err != nil {
			return time.Time{}, false
		}
		zone = loc
	}
	local := now.In(zone)
	for _, layout := range []string{"Jan 2, 3:04pm", "Jan 2, 3pm"} {
		if at, err := time.ParseInLocation(layout, text, zone); err == nil {
			at = time.Date(local.Year(), at.Month(), at.Day(), at.Hour(), at.Minute(), 0, 0, zone)
			if at.Before(local.Add(-24 * time.Hour)) {
				at = at.AddDate(1, 0, 0)
			}
			return at.UTC(), true
		}
	}
	for _, layout := range []string{"3:04pm", "3pm"} {
		if at, err := time.ParseInLocation(layout, text, zone); err == nil {
			at = time.Date(local.Year(), local.Month(), local.Day(), at.Hour(), at.Minute(), 0, 0, zone)
			if at.Before(local) {
				at = at.AddDate(0, 0, 1)
			}
			return at.UTC(), true
		}
	}
	return time.Time{}, false
}
