package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
)

const shareSchema = `
CREATE TABLE IF NOT EXISTS shares (
	id text PRIMARY KEY, owner text NOT NULL, machine text NOT NULL, session text NOT NULL, digest text UNIQUE NOT NULL,
	expires_at timestamptz NOT NULL, snapshot jsonb NOT NULL
);
CREATE INDEX IF NOT EXISTS shares_expiry ON shares(expires_at);
CREATE INDEX IF NOT EXISTS shares_owner ON shares(owner,session);
CREATE TABLE IF NOT EXISTS share_files (
	share text NOT NULL REFERENCES shares(id) ON DELETE CASCADE, id text NOT NULL,
	name text NOT NULL, mime text NOT NULL, data bytea NOT NULL, PRIMARY KEY(share,id)
);
CREATE INDEX IF NOT EXISTS events_share_turn ON events(machine,engine,native_id,turn_id,id)
	WHERE turn_id <> '';
`

func (s *Store) ShareMessages(ctx context.Context, ref store.Ref, turn string, includeUser bool) ([]store.ShareMessage, error) {
	rows, err := s.pool.Query(ctx, `SELECT CASE WHEN e.type='user' THEN 'user' ELSE 'assistant' END, left(e.body,262145)
		FROM events e WHERE e.machine=$1 AND e.engine=$2 AND e.native_id=$3 AND e.turn_id=$4
		AND NOT EXISTS (
			SELECT 1 FROM sessions s
			WHERE s.machine=e.machine AND s.engine=e.engine AND s.native_id=e.native_id AND s.owner<>''
		)
		AND (e.type IN ('assistant','text') OR ($5 AND e.type='user')) AND e.body <> '' ORDER BY e.id LIMIT 257`,
		ref.Machine, ref.Engine, ref.NativeID, turn, includeUser)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.ShareMessage
	total := 0
	for rows.Next() {
		var message store.ShareMessage
		if err := rows.Scan(&message.Role, &message.Text); err != nil {
			return nil, err
		}
		total += len(message.Text)
		if total > 256<<10 || len(out) >= 256 {
			return nil, store.ErrShareTooLarge
		}
		out = append(out, message)
	}
	return out, rows.Err()
}

func (s *Store) CreateShare(ctx context.Context, owner, machine, session, digest string, share store.Share) error {
	data, err := json.Marshal(share)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM shares WHERE expires_at <= now()`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO shares(id,owner,machine,session,digest,expires_at,snapshot) VALUES($1,$2,$3,$4,$5,$6,$7)`,
		share.ID, owner, machine, session, digest, share.ExpiresAt, data); err != nil {
		return err
	}
	for _, file := range share.Files {
		if _, err := tx.Exec(ctx, `INSERT INTO share_files(share,id,name,mime,data) VALUES($1,$2,$3,$4,$5)`,
			share.ID, file.ID, file.Name, file.Data.MIME, file.Data.Data); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) ListShares(ctx context.Context, owner, session string, now time.Time) ([]store.Share, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,snapshot->>'title',expires_at FROM shares
		WHERE owner=$1 AND session=$2 AND expires_at>$3 ORDER BY expires_at DESC,id LIMIT 100`, owner, session, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.Share{}
	for rows.Next() {
		var share store.Share
		if err = rows.Scan(&share.ID, &share.Title, &share.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, share)
	}
	return out, rows.Err()
}

func (s *Store) RevokeShare(ctx context.Context, owner, session, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM shares WHERE id=$1 AND owner=$2 AND session=$3`, id, owner, session)
	if err == nil && tag.RowsAffected() == 0 {
		return store.ErrShareNotFound
	}
	return err
}

func (s *Store) OpenShare(ctx context.Context, digest string, allowed []string, now time.Time) (store.Share, error) {
	var share store.Share
	var data []byte
	err := s.pool.QueryRow(ctx, `SELECT snapshot FROM shares WHERE digest=$1 AND expires_at>$2
		AND (cardinality($3::text[])=0 OR machine=ANY($3))`, digest, now, allowed).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return share, store.ErrShareNotFound
	}
	if err == nil {
		err = json.Unmarshal(data, &share)
	}
	return share, err
}

func (s *Store) OpenShareFile(ctx context.Context, digest, id string, allowed []string, now time.Time) (turnresult.Content, error) {
	var out turnresult.Content
	err := s.pool.QueryRow(ctx, `SELECT f.name,f.mime,f.data FROM share_files f JOIN shares s ON s.id=f.share
		WHERE s.digest=$1 AND f.id=$2 AND s.expires_at>$3 AND (cardinality($4::text[])=0 OR s.machine=ANY($4))`,
		digest, id, now, allowed).Scan(&out.Name, &out.MIME, &out.Data)
	if errors.Is(err, pgx.ErrNoRows) {
		err = store.ErrShareNotFound
	}
	return out, err
}
