package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/turnresult"
)

const turnResultSchema = `
CREATE TABLE IF NOT EXISTS turn_image_blobs (
    digest text PRIMARY KEY,
    data bytea NOT NULL
);
CREATE TABLE IF NOT EXISTS turn_images (
    machine text NOT NULL,
    engine text NOT NULL,
    native_id text NOT NULL,
    id text NOT NULL,
    turn_id text NOT NULL,
    asset jsonb NOT NULL,
    digest text REFERENCES turn_image_blobs(digest),
    PRIMARY KEY (machine, engine, native_id, id)
);
CREATE TABLE IF NOT EXISTS turn_result_summaries (
    machine text NOT NULL,
    engine text NOT NULL,
    native_id text NOT NULL,
    turn_id text NOT NULL,
    body jsonb NOT NULL,
    PRIMARY KEY (machine, engine, native_id, turn_id)
);
CREATE TABLE IF NOT EXISTS turn_image_uploads (
    machine text NOT NULL,
    owner text NOT NULL,
    id text NOT NULL,
    mime text NOT NULL,
    data bytea NOT NULL,
    expires_at timestamptz NOT NULL,
    PRIMARY KEY(machine, owner, id)
);
CREATE INDEX IF NOT EXISTS turn_image_uploads_expiry ON turn_image_uploads(expires_at);
CREATE INDEX IF NOT EXISTS commands_transient_results ON commands(machine,created_at) WHERE payload->>'kind'='turn_result';
ALTER TABLE commands ADD COLUMN IF NOT EXISTS request_key text;
CREATE UNIQUE INDEX IF NOT EXISTS commands_request_key ON commands (machine, request_key) WHERE request_key IS NOT NULL;
`

func (s *Store) PutTurnImage(ctx context.Context, item store.TurnImage) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var digest string
	if len(item.Data) > 0 {
		digest = turnresult.Digest(item.Data)
		if _, err := tx.Exec(ctx, `INSERT INTO turn_image_blobs(digest,data) VALUES($1,$2)
			ON CONFLICT DO NOTHING`, digest, item.Data); err != nil {
			return err
		}
	}
	asset, err := json.Marshal(item.Asset)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest)
		VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,'')) ON CONFLICT (machine,engine,native_id,id)
		DO UPDATE SET turn_id=CASE WHEN EXCLUDED.turn_id='' THEN turn_images.turn_id ELSE EXCLUDED.turn_id END,
		asset=CASE WHEN turn_images.digest IS NULL THEN EXCLUDED.asset ELSE turn_images.asset END,
		digest=COALESCE(turn_images.digest,EXCLUDED.digest)`,
		item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.Asset.ID, item.TurnID, asset, digest)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) GetTurnImage(ctx context.Context, ref store.Ref, id string) (store.TurnImage, error) {
	item := store.TurnImage{Ref: ref}
	var asset []byte
	err := s.pool.QueryRow(ctx, `SELECT i.turn_id,i.asset,COALESCE(b.data,''::bytea) FROM turn_images i
		LEFT JOIN turn_image_blobs b ON b.digest=i.digest
		WHERE i.machine=$1 AND i.engine=$2 AND i.native_id=$3 AND i.id=$4`,
		ref.Machine, ref.Engine, ref.NativeID, id).Scan(&item.TurnID, &asset, &item.Data)
	if errors.Is(err, pgx.ErrNoRows) {
		return item, turnresult.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(asset, &item.Asset)
	}
	return item, err
}

func (s *Store) PutTurnSummary(ctx context.Context, ref store.Ref, turn string, result turnresult.Reply) error {
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `WITH changed AS (
		INSERT INTO turn_result_summaries(machine,engine,native_id,turn_id,body)
			VALUES($1,$2,$3,$4,$5) ON CONFLICT (machine,engine,native_id,turn_id)
			DO UPDATE SET body=EXCLUDED.body WHERE turn_result_summaries.body IS DISTINCT FROM EXCLUDED.body
			RETURNING 1
	)
	SELECT `+streamNotification("'results'", "$6::text")+` FROM changed`, ref.Machine, ref.Engine, ref.NativeID, turn, body, ref.String())
	return err
}

func (s *Store) GetTurnSummary(ctx context.Context, ref store.Ref, turn string) (turnresult.Reply, error) {
	var result turnresult.Reply
	var body []byte
	err := s.pool.QueryRow(ctx, `SELECT body FROM turn_result_summaries WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4`,
		ref.Machine, ref.Engine, ref.NativeID, turn).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, turnresult.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(body, &result)
	}
	return result, err
}

func (s *Store) PutImageUpload(ctx context.Context, machine, owner, id string, c turnresult.Content) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, `DELETE FROM turn_image_uploads WHERE expires_at <= now()`); err != nil {
		return err
	}
	// Serialize the storage budget per account across gateway processes.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,7501001))`, owner); err != nil {
		return err
	}
	var count int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM turn_image_uploads WHERE owner=$1 AND (machine,id) <> ($2,$3)`, owner, machine, id).Scan(&count); err != nil {
		return err
	}
	if count >= 128 {
		return turnresult.ErrUpload
	}
	_, err = tx.Exec(ctx, `INSERT INTO turn_image_uploads(machine,owner,id,mime,data,expires_at)
		VALUES($1,$2,$3,$4,$5,now()+interval '24 hours') ON CONFLICT(machine,owner,id)
		DO UPDATE SET expires_at=EXCLUDED.expires_at`, machine, owner, id, c.MIME, c.Data)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) GetImageUpload(ctx context.Context, machine, owner, id string) (turnresult.Content, error) {
	var c turnresult.Content
	err := s.pool.QueryRow(ctx, `SELECT mime,data FROM turn_image_uploads
		WHERE machine=$1 AND owner=$2 AND id=$3 AND expires_at>now()`, machine, owner, id).Scan(&c.MIME, &c.Data)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, turnresult.ErrNotFound
	}
	return c, err
}

func (s *Store) enqueueOnce(ctx context.Context, machine, key string, payload []byte) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `INSERT INTO commands(machine,payload,request_key)
		VALUES($1,$2::jsonb,$3) ON CONFLICT (machine,request_key) WHERE request_key IS NOT NULL
        DO UPDATE SET request_key=EXCLUDED.request_key WHERE
            commands.payload=EXCLUDED.payload OR
            (NOT (commands.payload ? 'request_digest') AND commands.payload=EXCLUDED.payload - 'request_digest') OR
            (EXCLUDED.payload->>'request_digest' <> '' AND
                commands.payload->>'request_digest' = EXCLUDED.payload->>'request_digest' AND
                coalesce(commands.payload->'prompt',commands.payload->'text') IS NOT DISTINCT FROM
                    coalesce(EXCLUDED.payload->'prompt',EXCLUDED.payload->'text') AND
                commands.payload - ARRAY['kind','id','version','cwd','resume','prompt','text','queue','turn_id'] =
                    EXCLUDED.payload - ARRAY['kind','id','version','cwd','resume','prompt','text','queue','turn_id'])
        RETURNING id`,
		machine, string(payload), key).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, store.ErrRequestConflict
	}
	return id, err
}

func (s *Store) FinishForMachine(ctx context.Context, machine string, id int64, output, failure string) error {
	raw := strings.ToValidUTF8(strings.ReplaceAll(output, "\x00", ""), "�")
	tag, err := s.pool.Exec(ctx, `UPDATE commands SET finished_at=now(),
		output = CASE WHEN payload->>'kind' IN ('handoff-scan','handoff-capture') THEN $5 ELSE $3 END,error=$4
		WHERE machine=$1 AND id=$2 AND claimed_at IS NOT NULL AND finished_at IS NULL`, machine, id, clean(output), clean(failure), raw)
	if err == nil && tag.RowsAffected() == 0 {
		return turnresult.ErrNotFound
	}
	return err
}

func (s *Store) ListTurnSummaries(ctx context.Context, ref store.Ref, turns []string) ([]turnresult.Update, error) {
	rows, err := s.pool.Query(ctx, `SELECT turn_id,body FROM turn_result_summaries
		WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=ANY($4::text[]) ORDER BY turn_id`,
		ref.Machine, ref.Engine, ref.NativeID, turns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []turnresult.Update
	for rows.Next() {
		var item turnresult.Update
		var body []byte
		if err = rows.Scan(&item.TurnID, &body); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(body, &item.Result); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) ForgetTurnResult(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM commands WHERE id=$1 AND payload->>'kind'='turn_result'`, id)
	return err
}

// CommandReceipt looks up the authenticated request within its original native session.
func (s *Store) CommandReceipt(ctx context.Context, ref store.Ref, key string) (store.SendReceipt, error) {
	var output, failure string
	var finished, stale bool
	err := s.pool.QueryRow(ctx, `SELECT output, error, finished_at IS NOT NULL,
        COALESCE(claimed_at, created_at) < now() - interval '`+commandTTL+`'
        FROM commands WHERE machine=$1 AND request_key=$2
        AND payload->>'engine'=$3 AND payload->>'native_id'=$4
        AND payload->>'kind' IN ('send_message','send_attachment','send','run')`,
		ref.Machine, key, ref.Engine, ref.NativeID).Scan(&output, &failure, &finished, &stale)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !finished && stale) {
		return store.SendReceipt{State: store.SendUnknown}, nil
	}
	return store.CommandSendReceipt(output, failure, finished), err
}
