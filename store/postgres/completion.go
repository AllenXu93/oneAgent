package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const completionSchema = `
CREATE TABLE IF NOT EXISTS turn_completions (
	id bigint GENERATED ALWAYS AS IDENTITY (START WITH 2) PRIMARY KEY,
	session text NOT NULL, turn_id text NOT NULL, status text NOT NULL,
	title text NOT NULL, machine text NOT NULL, finished_at timestamptz NOT NULL,
	UNIQUE(session,turn_id)
);
CREATE TABLE IF NOT EXISTS notification_devices (
	owner text NOT NULL, device_id text NOT NULL, push_token text NOT NULL UNIQUE,
	preview_titles boolean NOT NULL, cursor bigint NOT NULL,
	PRIMARY KEY(owner,device_id)
);
ALTER TABLE notification_devices ADD COLUMN IF NOT EXISTS assistant_hosts jsonb NOT NULL DEFAULT '{}';
ALTER TABLE notification_devices ADD COLUMN IF NOT EXISTS assistant_scope text NOT NULL DEFAULT '';
ALTER TABLE notification_devices ADD COLUMN IF NOT EXISTS assistant_cursor bigint NOT NULL DEFAULT 0;
`

func (s *Store) WriteCompletion(ctx context.Context, e store.TurnCompletion) error {
	ref, err := store.ParseRef(e.Session)
	if err != nil || ref.Machine != e.Machine || !e.Valid() {
		return errors.New("invalid terminal turn or session")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	// A sequence alone orders allocation, not commits. Readers must never
	// advance past a lower ID that can still become visible.
	if _, err = tx.Exec(ctx, "LOCK TABLE turn_completions IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return err
	}
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO turn_completions(session,turn_id,status,title,machine,finished_at)
		VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(session,turn_id) DO NOTHING RETURNING id`,
		e.Session, e.TurnID, e.Status, clean(e.Title), e.Machine, e.FinishedAt).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if managedID, ok := ref.ManagedCompletionID(); ok {
		// Publish the fallback entry with the completion. Both the existing
		// session index and transcript must be readable when a client opens it.
		_, err = tx.Exec(ctx, `INSERT INTO sessions(machine,engine,native_id,cwd,title,updated_at,managed_id,status)
			VALUES($1,$2,$3,'',$4,$5,$6,$7)
			ON CONFLICT(machine,engine,native_id) DO UPDATE SET title=excluded.title,updated_at=excluded.updated_at,status=excluded.status
			WHERE sessions.updated_at <= excluded.updated_at`,
			ref.Machine, ref.Engine, ref.NativeID, clean(e.Title), e.FinishedAt, managedID, e.Status)
		if err != nil {
			return err
		}
		kind := engine.TypeAssistant
		if e.Status == store.StatusFailed {
			kind = engine.TypeError
		}
		_, err = tx.Exec(ctx, `INSERT INTO events(machine,engine,native_id,file_offset,idx,ts,type,body,turn_id)
			VALUES($1,$2,$3,$4,0,$5,$6,$7,$8)`, ref.Machine, ref.Engine, ref.NativeID,
			id, e.FinishedAt, kind, store.CompletionLabel(e.Status), e.TurnID)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, notifyStream, "transcript", ref.String()); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) TurnCompletions(ctx context.Context, after int64, limit int, machines []string) (store.TurnCompletionPage, error) {
	p := store.TurnCompletionPage{Items: []store.TurnCompletion{}, Next: after}
	limit, err := store.CompletionLimit(after, limit)
	if err != nil {
		return p, err
	}
	if after == 0 {
		err = s.pool.QueryRow(ctx, `SELECT COALESCE(MAX(id),1) FROM turn_completions WHERE COALESCE(cardinality($1::text[]),0)=0 OR machine=ANY($1)`, machines).Scan(&p.Next)
		return p, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id,session,turn_id,status,title,machine,finished_at FROM turn_completions WHERE id>$1 AND (COALESCE(cardinality($2::text[]),0)=0 OR machine=ANY($2)) ORDER BY id LIMIT $3`, after, machines, limit)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var e store.TurnCompletion
		if err = rows.Scan(&e.ID, &e.Session, &e.TurnID, &e.Status, &e.Title, &e.Machine, &e.FinishedAt); err != nil {
			return p, err
		}
		p.Items = append(p.Items, e)
		p.Next = e.ID
	}
	return p, rows.Err()
}

func (s *Store) SetNotificationDevice(ctx context.Context, owner string, d store.NotificationDevice, remove bool) error {
	if remove {
		_, err := s.pool.Exec(ctx, "DELETE FROM notification_devices WHERE owner=$1 AND device_id=$2", owner, d.DeviceID)
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO notification_devices(owner,device_id,push_token,preview_titles,cursor)
		VALUES($1,$2,$3,$4,(SELECT COALESCE(MAX(id),1) FROM turn_completions))
		ON CONFLICT(owner,device_id) DO UPDATE SET push_token=excluded.push_token,preview_titles=excluded.preview_titles`, owner, d.DeviceID, d.PushToken, d.PreviewTitles)
	var duplicate *pgconn.PgError
	if errors.As(err, &duplicate) && duplicate.Code == "23505" {
		return store.ErrPushTokenInUse
	}
	return err
}

// Reserve before HTTP handoff. Expo has no idempotency key. Replaying an
// ambiguous handoff after a crash could put two banners on the same device.
func (s *Store) ClaimPush(ctx context.Context, owners, machines []string) (*store.PushDelivery, error) {
	var p store.PushDelivery
	err := s.pool.QueryRow(ctx, `WITH picked AS (
		SELECT d.owner,d.device_id,e.* FROM notification_devices d
		CROSS JOIN LATERAL (SELECT * FROM turn_completions e WHERE e.id>d.cursor
			AND (COALESCE(cardinality($2::text[]),0)=0 OR e.machine=ANY($2)) ORDER BY e.id LIMIT 1) e
		WHERE d.owner=ANY($1::text[]) ORDER BY e.id FOR UPDATE OF d SKIP LOCKED LIMIT 1)
		UPDATE notification_devices d SET cursor=p.id FROM picked p
		WHERE d.owner=p.owner AND d.device_id=p.device_id AND d.cursor<p.id
		RETURNING d.owner,d.device_id,d.push_token,d.preview_titles,p.id,p.session,p.turn_id,p.status,p.title,p.machine,p.finished_at`, owners, machines).Scan(&p.Owner, &p.Device.DeviceID, &p.Device.PushToken, &p.Device.PreviewTitles,
		&p.Event.ID, &p.Event.Session, &p.Event.TurnID, &p.Event.Status, &p.Event.Title, &p.Event.Machine, &p.Event.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Store) RemovePushToken(ctx context.Context, owner, device, token string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM notification_devices WHERE owner=$1 AND device_id=$2 AND push_token=$3`, owner, device, token)
	return err
}

func (s *Store) LinkCompletionEvents(ctx context.Context, b store.CompletionLinks) error {
	raw, err := json.Marshal(b.Items)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// Writers and index rebuilds share the session row lock.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM sessions WHERE machine=$1 AND engine=$2 AND native_id=$3 FOR UPDATE`,
		b.Ref.Machine, b.Ref.Engine, b.Ref.NativeID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `WITH changed AS (UPDATE events e SET turn_id=l.turn_id,turn=l.turn
		FROM jsonb_to_recordset($4::jsonb) AS l("offset" bigint,"index" int,turn_id text,turn int)
		WHERE e.machine=$1 AND e.engine=$2 AND e.native_id=$3 AND e.file_offset=l."offset" AND e.idx=l."index"
		AND (e.turn_id,e.turn) IS DISTINCT FROM (l.turn_id,l.turn)
		AND EXISTS (SELECT 1 FROM turn_completions c WHERE c.session=$5 AND c.turn_id=l.turn_id) RETURNING 1),
	invalidated AS (UPDATE sessions SET transcript_indexed=false
		WHERE machine=$1 AND engine=$2 AND native_id=$3 AND EXISTS(SELECT 1 FROM changed))
	SELECT `+streamNotification("'revision'", "$5::text")+` WHERE EXISTS(SELECT 1 FROM changed)`, b.Ref.Machine, b.Ref.Engine, b.Ref.NativeID, raw, b.Ref.String())
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
