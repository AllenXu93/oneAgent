package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/turnresult"
)

const turnResultSchema = `
CREATE TABLE IF NOT EXISTS result_blobs (
    digest TEXT PRIMARY KEY, data BLOB NOT NULL
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS result_assets (
    session TEXT NOT NULL, id TEXT NOT NULL, turn_id TEXT NOT NULL,
    artifact INTEGER NOT NULL, asset TEXT NOT NULL, digest TEXT NOT NULL,
    PRIMARY KEY(session,id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS result_assets_turn ON result_assets(session,turn_id,artifact);
CREATE TABLE IF NOT EXISTS result_outbox (
    session TEXT NOT NULL, turn_id TEXT NOT NULL, kind TEXT NOT NULL, revision INTEGER NOT NULL,
    PRIMARY KEY(session,turn_id,kind)
) WITHOUT ROWID;
`

func (s *Store) PutResultAsset(ctx context.Context, session, turn string, artifact bool, asset turnresult.Asset, data []byte) error {
	body, err := json.Marshal(asset)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		digest := ""
		if artifact || len(data) > 0 {
			if data == nil {
				data = []byte{}
			}
			digest = turnresult.Digest(data)
			if _, err := tx.ExecContext(ctx, `INSERT INTO result_blobs(digest,data) VALUES(?,?) ON CONFLICT DO NOTHING`, digest, data); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO result_assets(session,id,turn_id,artifact,asset,digest) VALUES(?,?,?,?,?,?)
			ON CONFLICT(session,id) DO UPDATE SET
			turn_id=CASE WHEN excluded.turn_id='' THEN result_assets.turn_id ELSE excluded.turn_id END,
			asset=CASE WHEN result_assets.digest='' THEN excluded.asset ELSE result_assets.asset END,
			digest=CASE WHEN result_assets.digest='' THEN excluded.digest ELSE result_assets.digest END`,
			session, asset.ID, turn, artifact, string(body), digest)
		return err
	})
}

func (s *Store) ResultAsset(ctx context.Context, session, id string, withData bool) (string, turnresult.Asset, []byte, error) {
	var turn string
	var asset turnresult.Asset
	var body string
	var data []byte
	var err error
	if withData {
		err = s.readDB.QueryRowContext(ctx, `SELECT a.turn_id,a.asset,b.data FROM result_assets a LEFT JOIN result_blobs b ON b.digest=a.digest
		WHERE a.session=? AND a.id=?`, session, id).Scan(&turn, &body, &data)
	} else {
		err = s.readDB.QueryRowContext(ctx, `SELECT turn_id,asset FROM result_assets WHERE session=? AND id=?`, session, id).Scan(&turn, &body)
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = turnresult.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(body), &asset)
	}
	return turn, asset, data, err
}

func (s *Store) ResultArtifacts(ctx context.Context, session, turn string) ([]turnresult.Asset, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT asset FROM result_assets WHERE session=? AND turn_id=? AND artifact=1 ORDER BY id LIMIT ?`,
		session, turn, turnresult.MaxAssets)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []turnresult.Asset
	for rows.Next() {
		var raw string
		var item turnresult.Asset
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) RevokeResultArtifact(ctx context.Context, session, turn, id string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var digest string
		err := tx.QueryRowContext(ctx, `DELETE FROM result_assets WHERE session=? AND turn_id=? AND id=? AND artifact=1 RETURNING digest`,
			session, turn, id).Scan(&digest)
		if errors.Is(err, sql.ErrNoRows) {
			return turnresult.ErrNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM result_blobs WHERE digest=? AND NOT EXISTS(SELECT 1 FROM result_assets WHERE digest=?)`, digest, digest)
		return err
	})
}

// ResultTurnImages returns occurrence IDs in message order. The JSON event
// journal is the authority for ordering and turn association after reconciliation.
func (s *Store) ResultTurnImages(ctx context.Context, session, turn string) ([]turnresult.Asset, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT DISTINCT a.asset, e.seq, CAST(p.key AS INTEGER)
		FROM conversation_events e JOIN json_each(NULLIF(e.event,''),'$.parts') p
		JOIN result_assets a ON a.session=e.conversation AND a.id=json_extract(p.value,'$.attachment_id')
		WHERE e.conversation=? AND json_extract(NULLIF(e.event,''),'$.turn_id')=? ORDER BY e.seq,CAST(p.key AS INTEGER) LIMIT ?`,
		session, turn, turnresult.MaxAssets)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []turnresult.Asset
	for rows.Next() {
		var raw string
		var cursor, part int64
		var item turnresult.Asset
		if err = rows.Scan(&raw, &cursor, &part); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) HasResultTurn(ctx context.Context, session, turn string) (bool, error) {
	var exists bool
	err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_events WHERE conversation=? AND json_extract(NULLIF(event,''),'$.turn_id')=?)`,
		session, turn).Scan(&exists)
	return exists, err
}

// ResultUpload records a changed turn summary for the next synchronization pass.
func (s *Store) QueueResultSummary(ctx context.Context, session, turn string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES(?,?,'summary',?) ON CONFLICT DO UPDATE SET revision=excluded.revision`, session, turn, time.Now().UnixNano())
	return err
}

type ResultPending struct {
	Session, Turn string
	Stamp         int64
}

func (s *Store) PendingResultSummaries(ctx context.Context) ([]ResultPending, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT session,turn_id,revision FROM result_outbox WHERE kind='summary' ORDER BY revision LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ResultPending
	for rows.Next() {
		var item ResultPending
		if err = rows.Scan(&item.Session, &item.Turn, &item.Stamp); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) ResultSummaryUploaded(ctx context.Context, item ResultPending) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM result_outbox WHERE session=? AND turn_id=? AND kind='summary' AND revision=?`, item.Session, item.Turn, item.Stamp)
	return err
}

// BackfillResultSummaries schedules previously completed managed turns when
// upgrading an existing collector. The marker and queued work are atomic.
func (s *Store) BackfillResultSummaries(ctx context.Context) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var done bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM result_outbox WHERE kind='migration')`).Scan(&done); err != nil || done {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision)
			SELECT session,turn_id,'summary',finished FROM turn_completions WHERE source='' AND upload_ref<>''
			ON CONFLICT DO NOTHING`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES('','','migration',0) ON CONFLICT DO NOTHING`)
		return err
	})
}

// MediaLinks resolves file positions that unified reconciliation already
// matched. It never adds a guessed managed turn to a native-only event.
func (s *Store) MediaLinks(ctx context.Context, ref store.Ref, first, last int64) (map[[2]int64]store.CompletionLink, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT e.file_offset,e.idx,l.turn_id,l.turn FROM events e
		JOIN completion_event_links l ON l.seq=e.seq
		WHERE e.engine=? AND e.native_id=? AND e.file_offset BETWEEN ? AND ?`, ref.Engine, ref.NativeID, first, last)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[[2]int64]store.CompletionLink{}
	for rows.Next() {
		var l store.CompletionLink
		if err = rows.Scan(&l.Offset, &l.Index, &l.TurnID, &l.Turn); err != nil {
			return nil, err
		}
		out[[2]int64{l.Offset, int64(l.Index)}] = l
	}
	return out, rows.Err()
}

// BackfillResultImages queues only previously uploaded sessions whose stored
// events already have an image marker. Existing transcript cursors stay intact.
func (s *Store) BackfillResultImages(ctx context.Context) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var done bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM result_outbox WHERE kind='image-migration')`).Scan(&done); err != nil || done {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision)
			SELECT s.engine||':'||s.native_id,'','image-history',0 FROM sessions s
			WHERE s.excluded=0 AND s.owner='' AND s.cwd<>'' AND s.uploaded_seq>0 AND EXISTS (
				SELECT 1 FROM events e WHERE e.engine=s.engine AND e.native_id=s.native_id AND e.seq<=s.uploaded_seq
				AND (instr(e.text,'![')>0 OR instr(e.text,'Local image files, to read with the Read tool:')>0
					OR instr(e.output,'![')>0 OR instr(e.text,'[图片无法读取]')>0 OR instr(e.text,'[图片未提供可读取的地址]')>0))
			ON CONFLICT DO NOTHING`)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision) VALUES('','','image-migration',0) ON CONFLICT DO NOTHING`)
		return err
	})
}

func (s *Store) ResultImageBackfill(ctx context.Context) (store.Ref, int64, bool, error) {
	var ref store.Ref
	var key string
	var cursor int64
	err := s.readDB.QueryRowContext(ctx, `SELECT session,revision FROM result_outbox WHERE kind='image-history' ORDER BY revision,session LIMIT 1`).Scan(&key, &cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return ref, 0, false, nil
	}
	if err != nil {
		return ref, 0, false, err
	}
	ref, err = store.ParseLocalRef(key)
	return ref, cursor, err == nil, err
}

func (s *Store) ResultImageHistory(ctx context.Context, ref store.Ref, after int64) ([]store.Event, int64, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT `+eventColumns+` FROM events e
		WHERE engine=? AND native_id=? AND seq>? AND seq<=(SELECT uploaded_seq FROM sessions s WHERE s.engine=e.engine AND s.native_id=e.native_id)
		AND (instr(text,'![')>0 OR instr(text,'Local image files, to read with the Read tool:')>0
			OR instr(output,'![')>0 OR instr(text,'[图片无法读取]')>0 OR instr(text,'[图片未提供可读取的地址]')>0)
		ORDER BY seq LIMIT 24`, ref.Engine, ref.NativeID, after)
	if err != nil {
		return nil, after, err
	}
	defer rows.Close()
	var events []store.Event
	for rows.Next() {
		seq, event, err := scanEvent(rows)
		if err != nil {
			return nil, after, err
		}
		after = seq
		events = append(events, event)
	}
	return events, after, rows.Err()
}

func (s *Store) AdvanceResultImageBackfill(ctx context.Context, ref store.Ref, cursor int64, done bool) error {
	key := ref.Engine + ":" + ref.NativeID
	if done {
		_, err := s.db.ExecContext(ctx, `DELETE FROM result_outbox WHERE session=? AND kind='image-history'`, key)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE result_outbox SET revision=? WHERE session=? AND kind='image-history'`, cursor, key)
	return err
}
