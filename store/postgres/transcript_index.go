package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/jackc/pgx/v5"
)

// transcriptRead opens a snapshot that has a complete index, even when a
// writer commits just after a rebuild. A read touches only its requested
// page once the derived index is current.
func (s *Store) transcriptRead(ctx context.Context, ref store.Ref) (pgx.Tx, error) {
	for {
		tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
		if err != nil {
			return nil, err
		}
		var indexed bool
		err = tx.QueryRow(ctx, `SELECT transcript_indexed FROM sessions
			WHERE machine=$1 AND engine=$2 AND native_id=$3`, ref.Machine, ref.Engine, ref.NativeID).Scan(&indexed)
		if indexed || errors.Is(err, pgx.ErrNoRows) {
			return tx, nil
		}
		_ = tx.Rollback(context.WithoutCancel(ctx))
		if err != nil {
			return nil, err
		}
		if err = s.rebuildTranscriptIndex(ctx, ref); err != nil {
			return nil, err
		}
	}
}

// rebuildTranscriptIndex reads boundary metadata only. Source events and their
// delivery cursors stay intact, including rows written by earlier versions.
func (s *Store) rebuildTranscriptIndex(ctx context.Context, ref store.Ref) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var indexed bool
	err = tx.QueryRow(ctx, `SELECT transcript_indexed FROM sessions
		WHERE machine=$1 AND engine=$2 AND native_id=$3 FOR UPDATE`, ref.Machine, ref.Engine, ref.NativeID).Scan(&indexed)
	if indexed || errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	orderClause := "ORDER BY ts NULLS FIRST,file_offset,idx"
	if engine.CapabilitiesOf(ref.Engine).NativeFileOrder {
		orderClause = "ORDER BY file_offset,idx,ts NULLS FIRST"
	}
	rows, err := tx.Query(ctx, `SELECT id,file_offset,idx,type,turn_id,ts,
		CASE WHEN type='user' AND (body ~ '[^[:space:]]' OR parts NOT IN ('null','[]')) THEN 'user' ELSE '' END
		FROM events WHERE machine=$1 AND engine=$2 AND native_id=$3 `+orderClause,
		ref.Machine, ref.Engine, ref.NativeID)
	if err != nil {
		return err
	}
	var ids []int64
	var events []engine.Event
	for rows.Next() {
		var id, offset int64
		var index int
		var e engine.Event
		var at *time.Time
		if err = rows.Scan(&id, &offset, &index, &e.Type, &e.TurnID, &at, &e.Text); err != nil {
			rows.Close()
			return err
		}
		if at != nil {
			e.Time = *at
		}
		e.MessageID = store.NativeMessageIdentity(ref, offset, index)
		ids = append(ids, id)
		events = append(events, e)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	turns := make([]string, len(events))
	orders := make([]int32, len(events))
	started := make([]*time.Time, len(events))
	for i, e := range engine.IndexTranscript(events, nil) {
		turns[i], orders[i] = e.TurnID, int32(e.TurnOrder)
		if !e.TurnStarted.IsZero() {
			started[i] = &e.TurnStarted
		}
	}
	_, err = tx.Exec(ctx, `UPDATE events e
		SET transcript_position=p.position,transcript_turn_id=p.turn_id,transcript_turn_order=p.turn_order,
			transcript_turn_started=p.started
		FROM unnest($1::bigint[],$2::text[],$3::int[],$4::timestamptz[]) WITH ORDINALITY p(id,turn_id,turn_order,started,position)
		WHERE e.id=p.id AND (e.transcript_position,e.transcript_turn_id,e.transcript_turn_order,e.transcript_turn_started)
			IS DISTINCT FROM (p.position,p.turn_id,p.turn_order,p.started)`, ids, turns, orders, started)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE sessions SET transcript_indexed=true
		WHERE machine=$1 AND engine=$2 AND native_id=$3`, ref.Machine, ref.Engine, ref.NativeID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
