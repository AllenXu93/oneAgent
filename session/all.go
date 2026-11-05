//go:build darwin || linux

package session

import (
	"context"
	"slices"

	"github.com/AllenXu93/oneAgent/store"
)

// ListAll returns the managed sessions together with the sessions collected into reader,
// newest first, at most limit of them. A native session that oneagent runs is one row
// with the managed session's ID and its live status. The status of the others is worked
// out when the reader gives them.
func (m *Manager) ListAll(ctx context.Context, collected store.Reader, limit int) ([]store.Session, error) {
	managed, err := m.list()
	if err != nil {
		return nil, err
	}
	rows, err := collected.ListSessions(ctx, "", limit)
	if err != nil {
		return nil, err
	}
	byNative := map[store.Ref]int{}
	for i, row := range rows {
		byNative[store.Ref{Engine: row.Engine, NativeID: row.NativeID}] = i
	}
	// The list is oldest first, so the newest session of a native one wins.
	for _, s := range managed {
		i, found := byNative[store.Ref{Engine: s.Engine, NativeID: s.NativeID}]
		if !found || s.NativeID == "" {
			rows = append(rows, store.Session{
				Ref: store.Ref{Machine: s.Machine, Engine: s.Engine, NativeID: s.NativeID}, CWD: s.CWD, Title: s.Name,
				Updated: s.Updated, Model: firstOf(s.ModelUsed, s.Model), Effort: firstOf(s.EffortUsed, s.Effort),
				ManagedID: s.ID, Status: s.Status,
			})
			rows[len(rows)-1].Address = rows[len(rows)-1].Ref.String()
			if s.NativeID != "" {
				byNative[store.Ref{Engine: s.Engine, NativeID: s.NativeID}] = len(rows) - 1
			}
			continue
		}
		row := &rows[i]
		row.ManagedID, row.Status = s.ID, s.Status
		row.Title = firstOf(row.Title, s.Name)
		row.Effort = firstOf(row.Effort, s.EffortUsed, s.Effort)
		if s.Updated.After(row.Updated) {
			row.Updated = s.Updated
		}
	}
	slices.SortStableFunc(rows, func(a, b store.Session) int { return b.Updated.Compare(a.Updated) })
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, nil
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
