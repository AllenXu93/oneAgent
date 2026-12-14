package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const clientCacheSchema = `
CREATE TABLE IF NOT EXISTS client_cache (
	scope TEXT NOT NULL,
	kind TEXT NOT NULL,
	key TEXT NOT NULL,
	value BLOB NOT NULL,
	touched INTEGER NOT NULL,
	PRIMARY KEY (scope, kind, key)
);
CREATE INDEX IF NOT EXISTS client_cache_age ON client_cache (scope, kind, touched DESC);
`

// ClientCache reads a remote snapshot without touching the official session or
// upload tables.
func (s *Store) ClientCache(ctx context.Context, scope, kind, key string, dst any) (bool, error) {
	var data []byte
	err := s.readDB.QueryRowContext(ctx, `SELECT value FROM client_cache
		WHERE scope = ? AND kind = ? AND key = ?`, scope, kind, key).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = json.Unmarshal(data, dst)
	return err == nil, err
}

// PutClientCache commits a snapshot and its cursor together, evicting the
// oldest entries within the same cache kind.
func (s *Store) PutClientCache(ctx context.Context, scope, kind, key string, value any, limit int) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO client_cache (scope, kind, key, value, touched)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT (scope, kind, key)
		DO UPDATE SET value = excluded.value, touched = excluded.touched`, scope, kind, key, data, time.Now().UnixNano())
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM client_cache WHERE scope = ? AND kind = ? AND key IN (
		SELECT key FROM client_cache WHERE scope = ? AND kind = ? ORDER BY touched DESC LIMIT -1 OFFSET ?
	)`, scope, kind, scope, kind, limit)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DeleteClientCache(ctx context.Context, scope, kind, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM client_cache WHERE scope = ? AND kind = ? AND key = ?`, scope, kind, key)
	return err
}

func (s *Store) KeepClientCacheScope(ctx context.Context, scope string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM client_cache WHERE scope <> ?`, scope)
	return err
}

// DeleteClientCachePrefix evicts one session's result entries on revocation.
func (s *Store) DeleteClientCachePrefix(ctx context.Context, scope, kind, prefix string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM client_cache WHERE scope=? AND kind=? AND substr(key,1,length(?))=?`, scope, kind, prefix, prefix)
	return err
}
