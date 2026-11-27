package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// Usage runs agy's standalone quota query, which returns a tab-separated report.
func (agyDriver) Usage(ctx context.Context, bin string, env []string) (Usage, error) {
	if bin == "" {
		return Usage{}, exec.ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, usageWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--print", "/usage")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return Usage{}, fmt.Errorf("agy /usage: %w", err)
	}
	return parseAgyUsage(string(out)), nil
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
		if when := strings.TrimSpace(fields[3]); when != "" {
			if at, err := time.Parse(time.RFC3339, when); err == nil {
				window.ResetsAt = at.UTC()
			} else {
				window.Resets = when
			}
		}
		usage.Windows = append(usage.Windows, window)
	}
	return usage
}

// Usage runs `claude -p /usage`, which prints the quota as text and calls no model.
// Stdin is the null device, since claude waits for input otherwise.
func (claudeDriver) Usage(ctx context.Context, bin string, env []string) (Usage, error) {
	if bin == "" {
		return Usage{}, exec.ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, usageWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-p", "/usage", "--output-format", "json", "--no-session-persistence")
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
