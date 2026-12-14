package workitem

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/store"
)

var ErrAmbiguousWork = errors.New("multiple work items match")

// Resolve only accepts an item ID, a verified absolute output, or a complete delivery link.
func (s *Service) Resolve(ctx context.Context, selector string) (store.WorkItem, error) {
	if selector == "" || !safeText(selector, 4096) {
		return store.WorkItem{}, ErrInvalidSource
	}
	items, err := s.List(ctx)
	if err != nil {
		return store.WorkItem{}, err
	}
	var matches []store.WorkItem
	locator := canonicalWorkLocator(selector)
	var path, originalPath string
	if filepath.IsAbs(selector) {
		originalPath = filepath.Clean(selector)
		path, err = resolveWorkPath(originalPath)
		if err != nil {
			return store.WorkItem{}, ErrInvalidSource
		}
	}
	for _, item := range items {
		if item.ID == selector || slices.ContainsFunc(item.Sources, func(source store.WorkSource) bool { return source.ID == selector }) ||
			(path != "" && (slices.Contains(item.LocalOutputs, path) || slices.Contains(item.LocalOutputs, originalPath))) ||
			(locator != "" && slices.Contains(outputLocators(item.Outputs), locator) &&
				!slices.Contains(outputLocators(item.References), locator)) {
			matches = append(matches, item)
		}
	}
	switch len(matches) {
	case 0:
		return store.WorkItem{}, store.ErrWorkNotFound
	case 1:
		return matches[0], nil
	default:
		ids := make([]string, 0, len(matches))
		for _, item := range matches {
			ids = append(ids, item.ID)
		}
		slices.Sort(ids)
		return store.WorkItem{}, fmt.Errorf("%w: %s", ErrAmbiguousWork, strings.Join(ids, ", "))
	}
}

// Recover the canonical directory spelling even when the output no longer exists.
func resolveWorkPath(path string) (string, error) {
	for ancestor := path; ; ancestor = filepath.Dir(ancestor) {
		canonical, err := filepath.EvalSymlinks(ancestor)
		if err == nil {
			suffix, err := filepath.Rel(ancestor, path)
			if err != nil {
				return "", err
			}
			return filepath.Join(canonical, suffix), nil
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(ancestor) == ancestor {
			return "", err
		}
	}
}

func (s *Service) Attach(ctx context.Context, item store.WorkItem, path, kind string) error {
	path = filepath.Clean(path)
	if item.ID == "" || !filepath.IsAbs(path) || !safeText(path, 4096) || kind != "output" && kind != "reference" {
		return ErrInvalidReport
	}
	if kind == "output" && slices.Contains(item.References, path) ||
		kind == "reference" && slices.Contains(item.LocalOutputs, path) {
		return store.ErrWorkConflict
	}
	return s.db.PutWorkAttachment(ctx, store.WorkAttachment{ItemID: item.ID, Path: path, Kind: kind})
}

func workAttachmentReferences(attachments []store.WorkAttachment) map[string][]string {
	referencesByID := make(map[string][]string)
	for _, attachment := range attachments {
		if attachment.Kind == "reference" {
			referencesByID[attachment.ItemID] = append(referencesByID[attachment.ItemID], attachment.Path)
		}
	}
	return referencesByID
}

func addWorkAttachments(items []store.WorkItem, attachments []store.WorkAttachment) {
	byID := make(map[string]int)
	for i, item := range items {
		byID[item.ID] = i
		for _, source := range item.Sources {
			byID[source.ID] = i
		}
	}
	for _, attachment := range attachments {
		i, ok := byID[attachment.ItemID]
		if !ok {
			continue
		}
		item := &items[i]
		if attachment.Kind == "reference" {
			item.References = union(item.References, []string{attachment.Path})
		}
	}
	for _, attachment := range attachments {
		i, ok := byID[attachment.ItemID]
		if !ok || attachment.Kind != "output" {
			continue
		}
		item := &items[i]
		if !slices.Contains(item.References, attachment.Path) {
			item.Outputs = union(item.Outputs, []string{attachment.Path})
			item.LocalOutputs = union(item.LocalOutputs, []string{attachment.Path})
		}
	}
	for i := range items {
		reconcileWorkPaths(&items[i])
	}
}

func reconcileWorkPaths(item *store.WorkItem) {
	isReference := func(path string) bool { return slices.Contains(item.References, path) }
	item.Outputs = slices.DeleteFunc(item.Outputs, isReference)
	item.LocalOutputs = slices.DeleteFunc(item.LocalOutputs, isReference)
	if !slices.Contains(item.LocalOutputs, item.Primary) {
		item.Primary = ""
		if len(item.LocalOutputs) == 1 {
			item.Primary = item.LocalOutputs[0]
		}
	}
}
