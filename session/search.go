//go:build darwin || linux

package session

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// SearchOptions narrows a search over session content on this machine.
type SearchOptions struct {
	Query  string
	Engine string
	CWD    string
	Limit  int
}

// Search returns the managed and collected sessions whose name, title, message text
// or tool output contains Query, newest first, at most Limit of them. It also returns
// how many matched before Limit was applied, like ListMerged.
func (m *Manager) Search(ctx context.Context, collected store.Reader, opts SearchOptions) ([]store.Session, int, error) {
	query := strings.TrimSpace(opts.Query)
	if query == "" {
		return nil, 0, fail(ErrInvalid, "a search needs something to look for")
	}
	rows, err := searchCollected(ctx, collected, opts)
	if err != nil {
		return nil, 0, err
	}
	managed, err := m.list()
	if err != nil {
		return nil, 0, err
	}
	matched := []Session{}
	for _, s := range managed {
		if opts.Engine != "" && s.Engine != opts.Engine {
			continue
		}
		if opts.CWD != "" && !store.UnderDir(s.CWD, opts.CWD) {
			continue
		}
		ok, err := m.contains(ctx, s, query)
		if err != nil {
			return nil, 0, err
		}
		if ok {
			matched = append(matched, s)
		}
	}
	rows = mergeManaged(rows, matched, m.opts.Config.Machine)
	setConversationIDs(rows, managed)
	slices.SortStableFunc(rows, func(a, b store.Session) int { return b.Updated.Compare(a.Updated) })
	total := len(rows)
	if opts.Limit > 0 && len(rows) > opts.Limit {
		rows = rows[:opts.Limit]
	}
	return rows, total, nil
}

// searchCollected finds the collected sessions that match. A reader that searches in
// its database answers directly; any other is scanned session by session, which is
// slower but needs no more than the Reader interface.
func searchCollected(ctx context.Context, collected store.Reader, opts SearchOptions) ([]store.Session, error) {
	if collected == nil {
		return nil, nil
	}
	if searcher, ok := collected.(store.Searcher); ok {
		// The caller limits after merging, so a store-side limit could drop a row that
		// belongs in the result.
		return searcher.SearchSessions(ctx, store.SearchOptions{Query: opts.Query, Engine: opts.Engine, CWD: opts.CWD})
	}
	query := strings.ToLower(opts.Query)
	rows, err := collected.ListSessions(ctx, "", 0)
	if err != nil {
		return nil, err
	}
	out := []store.Session{}
	for _, row := range rows {
		if opts.Engine != "" && row.Engine != opts.Engine {
			continue
		}
		if opts.CWD != "" && !store.UnderDir(row.CWD, opts.CWD) {
			continue
		}
		ok := strings.Contains(strings.ToLower(row.Title), query)
		if !ok {
			events, _, err := collected.ReadEvents(ctx, row.Ref, 0, 0)
			if err != nil {
				return nil, err
			}
			ok = containsAny(events, query)
		}
		if ok {
			out = append(out, row)
		}
	}
	return out, nil
}

// contains reports whether a managed session's name, title or stored events contain
// the query, which must be lower case.
func (m *Manager) contains(ctx context.Context, s Session, query string) (bool, error) {
	if strings.Contains(strings.ToLower(firstOf(s.Name, s.Title)), query) {
		return true, nil
	}
	dir, err := sessionDir(m.root, s.ID)
	if err != nil {
		return false, err
	}
	events, _, err := readEvents(filepath.Join(dir, "events.jsonl"), 0, 0)
	if err != nil {
		return false, err
	}
	return containsAny(events, query), nil
}

// containsAny matches the query, already lower case, against the message text and the
// tool output, as store.SearchOptions promises.
func containsAny(events []engine.Event, query string) bool {
	for _, e := range events {
		if strings.Contains(strings.ToLower(e.Text), query) || strings.Contains(strings.ToLower(e.Output), query) {
			return true
		}
	}
	return false
}
