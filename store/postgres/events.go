package postgres

import (
	"context"
	"encoding/json"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

func (s *Store) EventCursorExists(ctx context.Context, ref store.Ref, cursor int64) (bool, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM events WHERE id = $1 AND machine = $2 AND engine = $3 AND native_id = $4
	)`, cursor, ref.Machine, ref.Engine, ref.NativeID).Scan(&exists)
	return exists, err
}

// ReadEvents returns events after a cursor, or only the last tail of them, in order,
// and the cursor to continue from.
func (s *Store) ReadEvents(ctx context.Context, ref store.Ref, after int64, tail int) ([]engine.Event, int64, error) {
	events, ids, err := s.readEventRows(ctx, ref, ">", after, tail)
	if err != nil || len(ids) == 0 {
		return events, after, err
	}
	return events, ids[len(ids)-1], nil
}

func (s *Store) ReadEventWindow(ctx context.Context, ref store.Ref, before int64, tail int) (store.Transcript, error) {
	operator := ">"
	if before > 0 {
		operator = "<"
	}
	events, ids, err := s.readEventRows(ctx, ref, operator, before, tail+1)
	if err != nil {
		return store.Transcript{}, err
	}
	if before > 0 {
		valid, err := s.EventCursorExists(ctx, ref, before)
		if err != nil {
			return store.Transcript{}, err
		}
		if !valid {
			return store.Transcript{}, store.ErrHistoryCursor
		}
	}
	page := store.Transcript{Events: events}
	if len(ids) > tail {
		page.Events = events[1:]
		page.Previous, page.HasEarlier = ids[1], true
	}
	if len(ids) > 0 {
		page.Next = ids[len(ids)-1]
	}
	return page, nil
}

func (s *Store) readEventRows(ctx context.Context, ref store.Ref, operator string, bound int64, tail int) ([]engine.Event, []int64, error) {
	limit := "ORDER BY id"
	args := []any{ref.Machine, ref.Engine, ref.NativeID, bound}
	if tail > 0 {
		limit = "ORDER BY id DESC LIMIT $5"
		args = append(args, tail)
	}
	rows, err := s.pool.Query(ctx, `SELECT id, ts, turn, turn_id, type, body, tool, call_id, kind, command, path, pattern, old_text, new_text, stream_id, input, output, output_bytes, is_error, summary, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, usage_id, native_message_id, parts, file_offset, idx FROM events
		WHERE machine = $1 AND engine = $2 AND native_id = $3 AND id `+operator+` $4 `+limit, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	events := []engine.Event{}
	var ids []int64
	for rows.Next() {
		var id int64
		var at *time.Time
		var e engine.Event
		var input string
		var model string
		var offset int64
		var index int
		var inTokens, outTokens, cacheRead, cacheWrite int64
		if err = rows.Scan(&id, &at, &e.Turn, &e.TurnID, &e.Type, &e.Text, &e.Tool, &e.CallID, &e.Kind,
			&e.Command, &e.Path, &e.Pattern, &e.OldText, &e.NewText, &e.StreamID,
			&input, &e.Output, &e.OutputBytes, &e.IsError, &e.Summary,
			&model, &inTokens, &outTokens, &cacheRead, &cacheWrite, &e.UsageID, &e.NativeMessageID, &e.Parts, &offset, &index); err != nil {
			return nil, nil, err
		}
		if at != nil {
			e.Time = *at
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
