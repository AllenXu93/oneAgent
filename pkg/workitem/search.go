package workitem

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/store"
)

const (
	DefaultSearchLimit = 5
	MaxSearchLimit     = 50
)

type SearchQuery struct {
	terms []string
	limit int
}

func NewSearchQuery(args []string, limit int) (SearchQuery, error) {
	if limit < 1 || limit > MaxSearchLimit {
		return SearchQuery{}, fmt.Errorf("work search limit must be between 1 and %d", MaxSearchLimit)
	}
	text := strings.Join(args, " ")
	if len(text) > 1024 || !utf8.ValidString(text) ||
		strings.ContainsFunc(text, func(r rune) bool { return unicode.IsControl(r) && !unicode.IsSpace(r) }) {
		return SearchQuery{}, fmt.Errorf("work search requires 1 to 32 keywords with a total length of at most 1024 bytes")
	}
	terms := strings.Fields(strings.ToLower(text))
	if len(terms) == 0 || len(terms) > 32 {
		return SearchQuery{}, fmt.Errorf("work search requires 1 to 32 keywords with a total length of at most 1024 bytes")
	}
	slices.Sort(terms)
	return SearchQuery{terms: slices.Compact(terms), limit: limit}, nil
}

// Search ranks confirmed items without consulting their referenced files or source conversations.
func (s *Service) Search(ctx context.Context, query SearchQuery) ([]store.WorkItem, error) {
	items, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	type rankedItem struct {
		item  store.WorkItem
		score int
	}
	matches := make([]rankedItem, 0)
	for _, item := range items {
		if score := workSearchScore(item, query.terms); score != 0 {
			matches = append(matches, rankedItem{item, score})
		}
	}
	// List already orders items by descending update time and then by ID.
	slices.SortStableFunc(matches, func(a, b rankedItem) int { return cmp.Compare(b.score, a.score) })
	count := min(query.limit, len(matches))
	result := make([]store.WorkItem, 0, count)
	for _, match := range matches[:count] {
		result = append(result, match.item)
	}
	return result, nil
}

func workSearchScore(item store.WorkItem, terms []string) int {
	id, goal := strings.ToLower(item.ID), strings.ToLower(item.Goal)
	progress, next := strings.ToLower(item.Progress), strings.ToLower(item.Next)
	var score int
	for _, term := range terms {
		field := 0
		switch {
		case matchesWorkID(id, term) || slices.ContainsFunc(item.Sources, func(source store.WorkSource) bool { return matchesWorkID(strings.ToLower(source.ID), term) }):
			field = 6
		case strings.Contains(goal, term) || slices.ContainsFunc(item.Sources, func(source store.WorkSource) bool {
			return strings.Contains(strings.ToLower(source.Goal), term)
		}):
			field = 5
		default:
			for _, path := range slices.Concat(item.Outputs, item.OriginalOutputs) {
				if strings.Contains(strings.ToLower(path), term) {
					field = 3
					if item.Origin == "file" && filepath.IsAbs(path) {
						field = 4
						break
					}
				}
			}
			if field == 0 && (strings.Contains(progress, term) || strings.Contains(next, term) ||
				slices.ContainsFunc(item.Sources, func(source store.WorkSource) bool {
					return strings.Contains(strings.ToLower(source.Progress), term) || strings.Contains(strings.ToLower(source.Next), term)
				})) {
				field = 2
			}
			if field == 0 && slices.ContainsFunc(item.References, func(ref string) bool {
				return strings.Contains(strings.ToLower(ref), term)
			}) {
				field = 1
			}
		}
		if field == 0 {
			return 0
		}
		score += field
	}
	if score > 0 && item.Origin == "file" && slices.ContainsFunc(item.Outputs, filepath.IsAbs) {
		return 2*score + 1
	}
	return 2 * score
}

func matchesWorkID(id, term string) bool {
	return id == term || len(strings.TrimPrefix(term, "file-msg_")) >= 8 && strings.HasPrefix(id, term)
}
