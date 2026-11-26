package coordinator

import (
	"context"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

// ReadMarks returns the stored read time of each named session. Refs the table
// does not know are left out.
func (s *Store) ReadMarks(ctx context.Context, refs []store.Ref) (map[string]time.Time, error) {
	out := make(map[string]time.Time, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	args := make([]any, len(refs))
	for i, ref := range refs {
		args[i] = ref.String()
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT ref,at FROM reads WHERE ref IN ("+strings.TrimSuffix(strings.Repeat("?,", len(refs)), ",")+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ref string
		var nanos int64
		if err = rows.Scan(&ref, &nanos); err != nil {
			return nil, err
		}
		out[ref] = time.Unix(0, nanos).UTC()
	}
	return out, rows.Err()
}

// MarkRead records that ref was read at at. Marks only move forward, so a phone
// that read an older update cannot undo a newer desktop read.
func (s *Store) MarkRead(ctx context.Context, ref store.Ref, at time.Time) error {
	_, err := s.db.ExecContext(ctx,
		"INSERT INTO reads(ref,at) VALUES(?,?) ON CONFLICT(ref) DO UPDATE SET at=MAX(reads.at,excluded.at)",
		ref.String(), at.UnixNano())
	return err
}
