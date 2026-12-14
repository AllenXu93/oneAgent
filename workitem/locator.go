package workitem

import (
	"context"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/store"
)

var workLocatorPath = regexp.MustCompile(`^/[a-zA-Z0-9_.-]+(?:/[a-zA-Z0-9_.-]+)+/(?:-/)?(?:pull|pull-requests|issues|merge_requests)/[1-9][0-9]*$`)

func outputLocators(outputs []string) []string {
	var locators []string
	for _, output := range outputs {
		if locator := canonicalWorkLocator(output); locator != "" {
			locators = append(locators, locator)
		}
	}
	slices.Sort(locators)
	return slices.Compact(locators)
}

func canonicalWorkLocator(value string) string {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	p := strings.TrimSuffix(u.Path, "/")
	if !workLocatorPath.MatchString(p) {
		return ""
	}
	segments := strings.Split(p, "/")
	if slices.Contains(segments, "..") || slices.Contains(segments, ".") {
		return ""
	}
	return "https://" + strings.ToLower(u.Host) + p
}

// reportOutput preserves the display spelling and recognizes the path evidence
// recorded at submission. Historical payloads supply only their own clean absolute paths.
func reportOutput(record store.WorkRecord, original string) (path string, located bool) {
	if slices.Contains(record.Report.References, original) {
		return "", false
	}
	if checked, ok := record.LocalOutputs[original]; ok {
		if checked == "" || slices.Contains(record.Report.References, checked) {
			return "", false
		}
		return checked, true
	}
	return original, record.LocalOutputs == nil && filepath.IsAbs(original) && filepath.Clean(original) == original
}

func existingItem(ctx context.Context, tx store.WorkTx, reports []store.WorkRecord) (string, error) {
	var locators, references []string
	paths := make(map[string]bool)
	for _, record := range reports {
		locators = union(locators, record.Locators)
		references = union(references, record.Report.References)
		for _, output := range record.Report.Outputs {
			if path, located := reportOutput(record, output); located {
				paths[path] = true
			}
		}
	}
	for _, reference := range references {
		delete(paths, reference)
	}
	if len(paths) == 0 && len(locators) == 0 {
		return "", nil
	}
	first := reports[0]
	linked, err := tx.LinkedGoalReports(ctx, first.Match.SourceID, first.Report.Goal)
	if err != nil {
		return "", err
	}
	referencesByID := make(map[string][]string)
	if len(paths) != 0 && len(linked) != 0 {
		attachments, err := tx.WorkAttachments(ctx)
		if err != nil {
			return "", err
		}
		referencesByID = workAttachmentReferences(attachments)
		for _, record := range linked {
			referencesByID[record.ItemID] = union(referencesByID[record.ItemID], record.Report.References)
		}
	}

	var candidate string
	for _, record := range linked {
		if record.ItemID == candidate {
			continue
		}
		webMatch := slices.ContainsFunc(record.Locators, func(locator string) bool {
			return slices.Contains(locators, locator)
		})
		pathMatch := slices.ContainsFunc(record.Report.Outputs, func(output string) bool {
			path, located := reportOutput(record, output)
			return located && paths[path] && !slices.Contains(referencesByID[record.ItemID], path)
		})
		if webMatch || pathMatch {
			if candidate != "" {
				return "", nil
			}
			candidate = record.ItemID
		}
	}
	return candidate, nil
}
