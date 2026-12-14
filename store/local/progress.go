package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// Progress returns what is known of every session file, in one query.
func (s *Store) Progress(ctx context.Context) (map[Key]Progress, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT engine, native_id, path, size, mtime, read_offset, meta, excluded, workspace, workspace_id, source_stamp, source_missing, source_generation FROM sessions WHERE path <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[Key]Progress{}
	for rows.Next() {
		var key Key
		var p Progress
		var mtime int64
		var meta string
		if err = rows.Scan(&key.Engine, &key.NativeID, &p.Path, &p.Size, &mtime, &p.Offset, &meta, &p.Excluded, &p.Workspace, &p.WorkspaceID, &p.Stamp, &p.Missing, &p.Generation); err != nil {
			return nil, err
		}
		p.ModTime = fromNano(mtime)
		if err = json.Unmarshal([]byte(meta), &p.Meta); err != nil {
			return nil, fmt.Errorf("meta of session %s:%s: %w", key.Engine, key.NativeID, err)
		}
		out[key] = p
	}
	return out, rows.Err()
}

// ProgressOf returns what is known of a single session file. Reading one key
// avoids loading every session's metadata to answer a per-session question.
func (s *Store) ProgressOf(ctx context.Context, key Key) (Progress, bool, error) {
	var p Progress
	var mtime int64
	var meta string
	err := s.readDB.QueryRowContext(ctx, `SELECT path, size, mtime, read_offset, meta, excluded, workspace, workspace_id, source_stamp, source_missing, source_generation
		FROM sessions WHERE engine=? AND native_id=? AND path <> ''`, key.Engine, key.NativeID).
		Scan(&p.Path, &p.Size, &mtime, &p.Offset, &meta, &p.Excluded, &p.Workspace, &p.WorkspaceID, &p.Stamp, &p.Missing, &p.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return p, false, nil
	}
	if err != nil {
		return p, false, err
	}
	p.ModTime = fromNano(mtime)
	if err = json.Unmarshal([]byte(meta), &p.Meta); err != nil {
		return p, false, fmt.Errorf("meta of session %s:%s: %w", key.Engine, key.NativeID, err)
	}
	return p, true, nil
}

// SaveNativeStamp upgrades a checkpoint without dirtying a session's summary.
func (s *Store) SaveNativeStamp(ctx context.Context, key Key, stamp []byte) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET source_stamp = ?, source_missing = 0 WHERE engine = ? AND native_id = ?`, stamp, key.Engine, key.NativeID)
	return err
}

// MarkMissingNativeSource retains collected history when its file disappears.
func (s *Store) MarkMissingNativeSource(ctx context.Context, key Key) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET source_missing = 1 WHERE engine = ? AND native_id = ? AND path <> '' AND source_missing = 0`, key.Engine, key.NativeID)
	return err
}

// MarkMissingNativeSources also covers files removed while the daemon was stopped.
func (s *Store) MarkMissingNativeSources(ctx context.Context, engine string, active map[Key]bool) error {
	rows, err := s.readDB.QueryContext(ctx, `SELECT native_id FROM sessions WHERE engine = ? AND path <> '' AND source_missing = 0`, engine)
	if err != nil {
		return err
	}
	var missing []Key
	for rows.Next() {
		key := Key{Engine: engine}
		if err = rows.Scan(&key.NativeID); err != nil {
			_ = rows.Close()
			return err
		}
		if !active[key] {
			missing = append(missing, key)
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}
	for _, key := range missing {
		if err := s.MarkMissingNativeSource(ctx, key); err != nil {
			return err
		}
	}
	return nil
}
