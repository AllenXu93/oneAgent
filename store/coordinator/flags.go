package coordinator

import (
	"context"
	"strings"

	"github.com/AllenXu93/oneAgent/store"
)

func (s *Store) SessionFlags(ctx context.Context, refs []store.Ref) (map[string]store.SessionFlags, error) {
	out := make(map[string]store.SessionFlags)
	if len(refs) == 0 {
		return out, nil
	}
	keys := make([]any, len(refs))
	for i, ref := range refs {
		keys[i] = ref.String()
	}
	rows, err := s.db.QueryContext(ctx, "SELECT ref,pinned,pinned_at,followed,followed_at FROM session_flags WHERE ref IN ("+strings.TrimSuffix(strings.Repeat("?,", len(keys)), ",")+")", keys...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var f store.SessionFlags
		if err := rows.Scan(&key, &f.Pin.Value, &f.Pin.At, &f.Follow.Value, &f.Follow.At); err != nil {
			return nil, err
		}
		out[key] = f
	}
	return out, rows.Err()
}

func (s *Store) SetSessionFlags(ctx context.Context, changes map[string]store.SessionFlags) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for key, f := range changes {
		_, err := tx.ExecContext(ctx, `INSERT INTO session_flags(ref,pinned,pinned_at,followed,followed_at) VALUES(?,?,?,?,?)
			ON CONFLICT(ref) DO UPDATE SET
			pinned=CASE WHEN excluded.pinned_at>session_flags.pinned_at THEN excluded.pinned ELSE session_flags.pinned END,
			pinned_at=MAX(excluded.pinned_at,session_flags.pinned_at),
			followed=CASE WHEN excluded.followed_at>session_flags.followed_at THEN excluded.followed ELSE session_flags.followed END,
			followed_at=MAX(excluded.followed_at,session_flags.followed_at)`, key, f.Pin.Value, f.Pin.At, f.Follow.Value, f.Follow.At)
		if err != nil {
			return err
		}
	}

	return tx.Commit()
}
