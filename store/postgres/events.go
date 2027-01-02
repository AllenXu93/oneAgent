package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/jackc/pgx/v5"
)

func (s *Store) EventCursorExists(ctx context.Context, ref store.Ref, cursor int64) (bool, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM events e
		WHERE e.id = $1 AND e.machine = $2 AND e.engine = $3 AND e.native_id = $4
		AND NOT EXISTS (
			SELECT 1 FROM sessions s
			WHERE s.machine = e.machine AND s.engine = e.engine AND s.native_id = e.native_id AND s.owner <> ''
		)
	)`, cursor, ref.Machine, ref.Engine, ref.NativeID).Scan(&exists)
	return exists, err
}

// ReadEvents returns events after a cursor, or only the last tail of them, in order,
// and the cursor to continue from.
func (s *Store) ReadEvents(ctx context.Context, ref store.Ref, after int64, tail int) ([]engine.Event, int64, error) {
	tx, err := s.transcriptRead(ctx, ref)
	if err != nil {
		return nil, after, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	events, ids, err := readEventRows(ctx, tx, ref, after, 0, tail, nil)
	next := after
	if len(ids) > 0 {
		next = max(next, slices.Max(ids))
	}
	return events, next, err
}

func (s *Store) ReadEventWindow(ctx context.Context, ref store.Ref, before int64, tail int) (store.Transcript, error) {
	tx, err := s.transcriptRead(ctx, ref)
	if err != nil {
		return store.Transcript{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var position int
	if before > 0 {
		err = tx.QueryRow(ctx, `SELECT transcript_position FROM events WHERE
			machine=$1 AND engine=$2 AND native_id=$3 AND id=$4`, ref.Machine, ref.Engine, ref.NativeID, before).Scan(&position)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.Transcript{}, store.ErrHistoryCursor
		}
		if err != nil {
			return store.Transcript{}, err
		}
	}
	events, ids, err := readEventRows(ctx, tx, ref, 0, position, tail+1, nil)
	if err != nil {
		return store.Transcript{}, err
	}
	page := store.Transcript{Events: events}
	if len(ids) > tail {
		page.Events, ids = events[1:], ids[1:]
		page.Previous, page.HasEarlier = ids[0], true
	}
	if before == 0 {
		// A late historical event can have the greatest transport cursor even
		// though it is outside the most recent display window.
		err = tx.QueryRow(ctx, `SELECT coalesce(max(id),0) FROM events WHERE machine=$1 AND engine=$2 AND native_id=$3`,
			ref.Machine, ref.Engine, ref.NativeID).Scan(&page.Next)
	} else if len(ids) > 0 {
		page.Next = slices.Max(ids)
	}
	return page, err
}

type turnRange struct{ first, last int }

func (s *Store) ReadTurnWindow(ctx context.Context, ref store.Ref, before int64, tail int) (store.Transcript, error) {
	tx, err := s.transcriptRead(ctx, ref)
	if err != nil {
		return store.Transcript{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var page store.Transcript
	var turns turnRange
	const source = ` FROM events WHERE machine=$1 AND engine=$2 AND native_id=$3 AND NOT EXISTS
  (SELECT 1 FROM sessions WHERE machine=$1 AND engine=$2 AND native_id=$3 AND owner <> '')`
	if before == 0 {
		err = tx.QueryRow(ctx, `SELECT coalesce(max(transcript_turn_order),0),coalesce(max(id),0)`+source, ref.Machine, ref.Engine, ref.NativeID).Scan(&turns.last, &page.Next)
	} else {
		err = tx.QueryRow(ctx, `SELECT transcript_turn_order-1`+source+` AND id=$4`, ref.Machine, ref.Engine, ref.NativeID, before).Scan(&turns.last)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && turns.last <= 0 {
			return page, store.ErrHistoryCursor
		}
	}
	if err != nil || turns.last == 0 {
		return page, err
	}
	turns.first = max(1, turns.last-tail+1)
	events, ids, err := readEventRows(ctx, tx, ref, 0, 0, 0, &turns)
	if err != nil || len(ids) == 0 {
		return page, err
	}
	page.Events = events
	page.TurnCursors = make(map[int]int64)
	for i, e := range events {
		if _, ok := page.TurnCursors[e.TurnOrder]; !ok {
			page.TurnCursors[e.TurnOrder] = ids[i]
		}
	}
	if turns.first > 1 {
		page.HasEarlier, page.Previous = true, ids[0]
	}
	if before != 0 {
		page.Next = slices.Max(ids)
	}
	return page, nil
}

func readEventRows(ctx context.Context, tx pgx.Tx, ref store.Ref, after int64, beforePosition, tail int, turns *turnRange) ([]engine.Event, []int64, error) {
	query := `WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id > $4 AND NOT EXISTS (SELECT 1 FROM sessions s WHERE s.machine=$1 AND s.engine=$2 AND s.native_id=$3 AND s.owner <> '')`
	args := []any{ref.Machine, ref.Engine, ref.NativeID, after}
	if turns != nil {
		args = append(args, turns.first, turns.last)
		query += " AND transcript_turn_order BETWEEN $5 AND $6"
	} else if beforePosition > 0 {
		args = append(args, beforePosition)
		query += " AND transcript_position < $5"
	}
	if tail > 0 {
		args = append(args, tail)
		query += " ORDER BY transcript_position DESC LIMIT $" + itoa(len(args))
	} else {
		query += " ORDER BY transcript_position"
	}
	rows, err := tx.Query(ctx, `SELECT id, ts, turn, transcript_turn_id, transcript_position, transcript_turn_order, transcript_turn_started, type, body, tool, call_id, kind, command, path, pattern, old_text, new_text, stream_id, input, output, output_bytes, is_error, summary, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, usage_id, native_message_id, parts, file_offset, idx FROM events `+query, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	events := []engine.Event{}
	var ids []int64
	for rows.Next() {
		var id int64
		var at, turnStarted *time.Time
		var e engine.Event
		var input string
		var model string
		var offset int64
		var index int
		var inTokens, outTokens, cacheRead, cacheWrite int64
		if err = rows.Scan(&id, &at, &e.Turn, &e.TurnID, &e.Position, &e.TurnOrder, &turnStarted, &e.Type, &e.Text, &e.Tool, &e.CallID, &e.Kind,
			&e.Command, &e.Path, &e.Pattern, &e.OldText, &e.NewText, &e.StreamID,
			&input, &e.Output, &e.OutputBytes, &e.IsError, &e.Summary,
			&model, &inTokens, &outTokens, &cacheRead, &cacheWrite, &e.UsageID, &e.NativeMessageID, &e.Parts, &offset, &index); err != nil {
			return nil, nil, err
		}
		if at != nil {
			e.Time = *at
		}
		if turnStarted != nil {
			e.TurnStarted = *turnStarted
		}
		// Clipping can cut the JSON, and a RawMessage must stay valid to be encoded.
		if input != "" && json.Valid([]byte(input)) {
			e.Input = json.RawMessage(input)
		}
		if inTokens > 0 || outTokens > 0 || cacheRead > 0 || cacheWrite > 0 {
			e.Usage = &engine.TokenUsage{Model: model, Input: inTokens, Output: outTokens, CacheRead: cacheRead, CacheWrite: cacheWrite}
		}
		e.MessageID = store.NativeMessageIdentity(ref, offset, index)
		events = append(events, e)
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		return nil, nil, err
	}
	if tail > 0 {
		for i, j := 0, len(events)-1; i < j; i, j = i+1, j-1 {
			events[i], events[j] = events[j], events[i]
			ids[i], ids[j] = ids[j], ids[i]
		}
	}
	return events, ids, nil
}
