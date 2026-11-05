//go:build darwin || linux

package session

import (
	"context"
	"slices"

	"github.com/AllenXu93/oneAgent/store"
)

// ListOptions selects rows of a merged session list.
type ListOptions struct {
	// Limit is the most rows to return; zero means all of them.
	Limit int
	// Active keeps only sessions that are running or waiting for input.
	Active bool
	// Managed keeps only sessions started by oneagent, without reading collected ones.
	Managed bool
	// Engine keeps only sessions of this engine.
	Engine string
	// CWD keeps only sessions in this directory and its subdirectories.
	CWD string
}

// ListAll returns the managed sessions together with the sessions collected into reader,
// newest first, at most limit of them. A native session that oneagent runs is one row
// with the managed session's ID and its live status. The status of the others is worked
// out when the reader gives them.
func (m *Manager) ListAll(ctx context.Context, collected store.Reader, limit int) ([]store.Session, error) {
	rows, _, err := m.ListMerged(ctx, collected, ListOptions{Limit: limit})
	return rows, err
}

// ListMerged is ListAll with filters. It also returns how many sessions matched before
// Limit was applied, so a caller can say how many were left out.
func (m *Manager) ListMerged(ctx context.Context, collected store.Reader, opts ListOptions) ([]store.Session, int, error) {
	managed, err := m.list()
	if err != nil {
		return nil, 0, err
	}
	var rows []store.Session
	if opts.Managed {
		for _, s := range managed {
			rows = append(rows, rowOf(s))
		}
	} else {
		if rows, err = collected.ListSessions(ctx, "", 0); err != nil {
			return nil, 0, err
		}
		rows = mergeManaged(rows, managed)
	}
	rows = slices.DeleteFunc(rows, func(row store.Session) bool {
		return (opts.Active && !IsActive(row.Status)) ||
			(opts.Engine != "" && row.Engine != opts.Engine) ||
			(opts.CWD != "" && !store.UnderDir(row.CWD, opts.CWD))
	})
	slices.SortStableFunc(rows, func(a, b store.Session) int { return b.Updated.Compare(a.Updated) })
	total := len(rows)
	if opts.Limit > 0 && len(rows) > opts.Limit {
		rows = rows[:opts.Limit]
	}
	return rows, total, nil
}

// IsActive reports whether a status means the session is running or waiting for input.
func IsActive(status string) bool {
	switch status {
	case StatusInProgress, StatusIncomplete:
		return true
	}
	return false
}

// mergeManaged joins the managed sessions into the collected rows. A managed session
// whose native session was collected becomes one row with its live status; the others
// are added as managed-only rows.
func mergeManaged(rows []store.Session, managed []Session) []store.Session {
	byNative := map[store.Ref]int{}
	for i, row := range rows {
		byNative[store.Ref{Engine: row.Engine, NativeID: row.NativeID}] = i
	}
	for _, s := range managed {
		i, found := byNative[store.Ref{Engine: s.Engine, NativeID: s.NativeID}]
		if !found || s.NativeID == "" {
			rows = append(rows, rowOf(s))
			if s.NativeID != "" {
				byNative[store.Ref{Engine: s.Engine, NativeID: s.NativeID}] = len(rows) - 1
			}
			continue
		}
		row := &rows[i]
		row.ManagedID, row.Status = s.ID, s.Status
		row.Title = firstOf(s.Name, s.Title, row.Title)
		row.Effort = firstOf(row.Effort, s.EffortUsed, s.Effort)
		if s.Updated.After(row.Updated) {
			row.Updated = s.Updated
		}
	}
	return rows
}

// rowOf is the list row of a managed session that has no collected counterpart.
func rowOf(s Session) store.Session {
	row := store.Session{
		Ref: store.Ref{Machine: s.Machine, Engine: s.Engine, NativeID: s.NativeID},
		CWD: s.CWD, Title: firstOf(s.Name, s.Title), Updated: s.Updated,
		Model: firstOf(s.ModelUsed, s.Model), Effort: firstOf(s.EffortUsed, s.Effort),
		ManagedID: s.ID, Status: s.Status,
	}
	row.Address = row.Ref.String()
	return row
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
