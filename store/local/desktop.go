package local

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/AllenXu93/oneAgent/store"
)

// Persistent desktop state is independent of the evictable gateway cache.
const desktopSchema = `
CREATE TABLE IF NOT EXISTS desktop_state (
	kind TEXT NOT NULL, key TEXT NOT NULL, value BLOB NOT NULL,
	revision INTEGER NOT NULL DEFAULT 0,
	UNIQUE (kind, key)
);
`

const legacyImport = "_desktop_json_v1"

func (s *Store) DesktopState(ctx context.Context) ([]store.DesktopEntry, error) {
	// Row order preserves arrival order for the unread inbox.
	rows, err := s.readDB.QueryContext(ctx, "SELECT kind,key,value,revision FROM desktop_state WHERE kind<>? ORDER BY rowid", legacyImport)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []store.DesktopEntry
	for rows.Next() {
		var e store.DesktopEntry
		if err := rows.Scan(&e.Kind, &e.Key, &e.Value, &e.Revision); err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	return result, rows.Err()
}

func (s *Store) SaveDesktopState(ctx context.Context, update store.DesktopUpdate) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The marker and the last imported entry commit together. A lost response
	// or another window retrying after a deletion must never resurrect data.
	if update.ImportDigest != "" {
		res, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO desktop_state(kind,key,value) VALUES(?, '', ?)", legacyImport, update.ImportDigest)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			var digest string
			if err := tx.QueryRowContext(ctx, "SELECT value FROM desktop_state WHERE kind=? AND key=''", legacyImport).Scan(&digest); err != nil {
				return err
			}
			if digest != update.ImportDigest {
				return errors.New("旧配置在迁移后发生变化，已保留 desktop.json")
			}
			return nil
		}
	}
	query := `INSERT INTO desktop_state(kind,key,value,revision) VALUES(?,?,?,?)
		ON CONFLICT(kind,key) DO UPDATE SET value=excluded.value,revision=excluded.revision
		WHERE excluded.revision >= desktop_state.revision`
	if update.ImportDigest != "" {
		query = `INSERT OR IGNORE INTO desktop_state(kind,key,value,revision) VALUES(?,?,?,?)`
	}
	put, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return err
	}
	defer put.Close()
	for _, e := range update.Entries {
		if e.Kind == "" || e.Kind == legacyImport {
			return errors.New("invalid desktop state kind")
		}
		if len(e.Value) == 0 && update.ImportDigest == "" {
			_, err = tx.ExecContext(ctx, "DELETE FROM desktop_state WHERE kind=? AND key=?", e.Kind, e.Key)
		} else if json.Valid(e.Value) {
			_, err = put.ExecContext(ctx, e.Kind, e.Key, []byte(e.Value), e.Revision)
		} else {
			return errors.New("invalid desktop state value")
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DesktopFlags reads just the two shared properties, never the engine cache or paper marks.
func (s *Store) DesktopFlags(ctx context.Context) (map[string]store.SessionFlags, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT kind,key,value FROM desktop_state WHERE kind IN ('pinned','followed')")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]store.SessionFlags{}
	for rows.Next() {
		var kind, key string
		var data []byte
		if err := rows.Scan(&kind, &key, &data); err != nil {
			return nil, err
		}
		flags := out[key]
		dst := &flags.Pin
		if kind == "followed" {
			dst = &flags.Follow
		}
		if err := json.Unmarshal(data, dst); err != nil {
			return nil, err
		}
		out[key] = flags
	}
	return out, rows.Err()
}
