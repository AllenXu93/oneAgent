package workitem

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/store"
)

const MaxReportBytes = 4 * 1024

var ErrInvalidReport = errors.New("invalid work report")
var ErrInvalidSource = errors.New("invalid work report source")

var sensitive = regexp.MustCompile(`(?i)(?:\b(?-i:Bearer)\s+[a-z0-9+/_.=-]{6,}|(?:^|[^a-z0-9])(?:authorization|proxy-authorization|(?:api|access|private|secret|master|virtual)[ _-]?key|(?:access|refresh|auth|session)[ _-]?token|token|password|passwd|secret|cookie|set-cookie|connection[ _-]?(?:string|url)|database[ _-]?url|dsn)\b["']?\s*[:=]\s*["']?\S|-----BEGIN [A-Z ]*PRIVATE KEY-----|[a-z][a-z0-9+.-]*://[^/@\s]+:[^/@\s]+@|\b(?:sk-[a-z0-9_-]{12,}|gh[pousr]_[a-z0-9]{12,}|github_pat_[a-z0-9_]{12,}|AKIA[A-Z0-9]{16}|ASIA[A-Z0-9]{16}|xox[baprs]-[a-z0-9-]{10,}|eyJ[a-z0-9_-]+\.eyJ[a-z0-9_-]+\.[a-z0-9_-]+))`)

func safeText(value string, size int) bool {
	return len(value) <= size && utf8.ValidString(value) && !strings.ContainsFunc(value, unicode.IsControl) && !sensitive.MatchString(value)
}

// Validate checks admitted fields without including caller-provided text in errors.
func Validate(report store.WorkReport) error {
	if strings.TrimSpace(report.Goal) == "" || strings.TrimSpace(report.Progress) == "" ||
		!safeText(report.Goal, 512) || !safeText(report.Progress, 2048) || !safeText(report.Next, 1024) {
		return ErrInvalidReport
	}
	for _, list := range [][]string{report.Outputs, report.References} {
		if len(list) > 16 {
			return ErrInvalidReport
		}
		for _, value := range list {
			if strings.TrimSpace(value) == "" || !safeText(value, 512) {
				return ErrInvalidReport
			}
		}
	}
	encoded, err := json.Marshal(report)
	if err != nil || len(encoded) > MaxReportBytes {
		return ErrInvalidReport
	}
	return nil
}

func normalize(report store.WorkReport) store.WorkReport {
	report.Goal = strings.TrimSpace(report.Goal)
	report.Progress = strings.TrimSpace(report.Progress)
	report.Next = strings.TrimSpace(report.Next)
	report.References = normalizeList(report.References)
	report.Outputs = normalizeList(report.Outputs)
	referenceLocators := outputLocators(report.References)
	report.Outputs = slices.DeleteFunc(report.Outputs, func(output string) bool {
		locator := canonicalWorkLocator(output)
		return slices.Contains(report.References, output) || (locator != "" && slices.Contains(referenceLocators, locator))
	})
	return report
}

func normalizeList(list []string) []string {
	if len(list) == 0 {
		return nil
	}
	values := make([]string, len(list))
	for i, v := range list {
		values[i] = strings.TrimSpace(v)
	}
	slices.Sort(values)
	return slices.Compact(values)
}

func validateRequest(req store.WorkRequest) error {
	if strings.TrimSpace(req.RequestID) == "" || !safeText(req.RequestID, 256) ||
		!safeText(req.Engine, 64) || !safeText(req.NativeID, 256) ||
		!safeText(req.ManagedID, 256) || !safeText(req.CWD, 4096) {
		return ErrInvalidSource
	}
	return Validate(req.Report)
}

func validateMatch(match store.WorkMatch) error {
	for _, value := range []string{match.Engine, match.NativeID, match.ConversationID, match.TurnID, match.CallID} {
		if strings.TrimSpace(value) == "" || !safeText(value, 256) {
			return ErrInvalidSource
		}
	}
	for _, value := range []string{match.Receipt, match.ManagedID, match.SourceID} {
		if !safeText(value, 256) {
			return ErrInvalidSource
		}
	}
	return nil
}
