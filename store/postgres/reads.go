package postgres

import (
	"context"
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
	machines := make([]string, len(refs))
	engines := make([]string, len(refs))
	natives := make([]string, len(refs))
	for i, ref := range refs {
		machines[i], engines[i], natives[i] = ref.Machine, ref.Engine, ref.NativeID
	}
	rows, err := s.pool.Query(ctx, `
		SELECT r.machine, r.engine, r.native_id, m.read_at
		FROM unnest($1::text[], $2::text[], $3::text[]) AS r(machine, engine, native_id)
		JOIN session_reads m USING (machine, engine, native_id)`, machines, engines, natives)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ref store.Ref
		var at time.Time
		if err = rows.Scan(&ref.Machine, &ref.Engine, &ref.NativeID, &at); err != nil {
			return nil, err
		}
		out[ref.String()] = at
	}
	return out, rows.Err()
}

// MarkRead records that ref was read at at. Marks only move forward, so a phone
// that read an older update cannot undo a newer desktop read.
func (s *Store) MarkRead(ctx context.Context, ref store.Ref, at time.Time) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO session_reads (machine, engine, native_id, read_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (machine, engine, native_id)
		DO UPDATE SET read_at = GREATEST(session_reads.read_at, excluded.read_at)`,
		ref.Machine, ref.Engine, ref.NativeID, at)
	if err != nil {
		return err
	}
	// The read state is part of every row, so list subscribers refresh once.
	// An empty key asks every gateway on this database for a list pass.
	_, err = s.pool.Exec(ctx, notifyStream, "read", "")
	return err
}
