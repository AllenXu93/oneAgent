package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

const eventColumns = `seq, ts, turn, turn_id, type, text, tool, call_id, kind, command, path, pattern, old_text, new_text, stream_id, input, output, output_bytes, is_error, summary, file_offset, idx, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, usage_id, native_message_id, client_message_id`

func scanEvent(rows *sql.Rows) (seq int64, event store.Event, err error) {
	return scanEventRow(rows)
}

func scanEventRow(rows *sql.Rows, extra ...any) (seq int64, event store.Event, err error) {
	var ts int64
	var input string
	var model string
	var inTokens, outTokens, cacheRead, cacheWrite int64
	e := &event.Event
	dest := make([]any, 0, len(extra)+29)
	dest = append(dest, extra...)
	dest = append(dest, &seq, &ts, &e.Turn, &e.TurnID, &e.Type, &e.Text, &e.Tool, &e.CallID, &e.Kind,
		&e.Command, &e.Path, &e.Pattern, &e.OldText, &e.NewText, &e.StreamID,
		&input, &e.Output, &e.OutputBytes, &e.IsError, &e.Summary, &event.Offset, &event.Index,
		&model, &inTokens, &outTokens, &cacheRead, &cacheWrite, &e.UsageID, &e.NativeMessageID, &e.ClientMessageID)
	err = rows.Scan(dest...)
	e.Time = fromNano(ts)
	// A RawMessage must be valid JSON to be encoded again.
	if input != "" && json.Valid([]byte(input)) {
		e.Input = json.RawMessage(input)
	}
	if inTokens > 0 || outTokens > 0 || cacheRead > 0 || cacheWrite > 0 {
		e.Usage = &engine.TokenUsage{Model: model, Input: inTokens, Output: outTokens, CacheRead: cacheRead, CacheWrite: cacheWrite}
	}
	return seq, event, err
}

// ReadEvents returns events after a cursor, or only the last tail of them, in order,
// and the cursor to continue from.
func (s *Store) ReadEvents(ctx context.Context, ref store.Ref, after int64, tail int) ([]engine.Event, int64, error) {
	if ref.Machine == "" {
		ref.Machine = s.machine
	}
	query := `SELECT ` + eventColumns + ` FROM events WHERE engine = ? AND native_id = ? AND seq > ? ORDER BY seq`
	args := []any{ref.Engine, ref.NativeID, after}
	if tail > 0 {
		query += ` DESC LIMIT ?`
		args = append(args, tail)
	}
	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, after, err
	}
	defer rows.Close()
	events := []engine.Event{}
	next := after
	for rows.Next() {
		seq, event, err := scanEvent(rows)
		if err != nil {
			return nil, after, err
		}
		event.Event.MessageID = store.NativeMessageIdentity(ref, event.Offset, event.Index)
		events = append(events, event.Event)
		next = max(next, seq)
	}
	if err = rows.Err(); err != nil {
		return nil, after, err
	}
	if tail > 0 {
		for i, j := 0, len(events)-1; i < j; i, j = i+1, j-1 {
			events[i], events[j] = events[j], events[i]
		}
	}
	return events, next, nil
}

// LastEvents returns the time of each key's newest stored event. A session
// file's modification time also moves for writes that are not conversation,
// such as metadata or summaries, so callers that need real activity use this
// instead of Step.Updated. Keys without events are absent from the map.
func (s *Store) LastEvents(ctx context.Context, keys []Key) (map[Key]time.Time, error) {
	out := make(map[Key]time.Time, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	// One key can be asked for twice when a caller merges sources.
	unique := make([]Key, 0, len(keys))
	seen := make(map[Key]bool, len(keys))
	for _, key := range keys {
		if seen[key] {
			continue
		}
		seen[key] = true
		unique = append(unique, key)
	}
	// The events_latest index makes MAX(ts) a single index lookup per session.
	// Asking key by key is much cheaper than one big row-value IN grouped by
	// key, which has to walk every matching event in the table.
	//
	// Every key is asked inside one read transaction. A list asks this for
	// every session it shows, and each query run on its own would take and
	// release the WAL's shared lock again; the locking, not the index seek,
	// was most of the cost. Read-only on purpose: the store's write
	// transactions begin immediate, which would block the collector for the
	// whole scan.
	tx, err := s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx, `SELECT COALESCE(MAX(ts), 0) FROM events WHERE engine = ? AND native_id = ?`)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	for _, key := range unique {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var ts int64
		if err := stmt.QueryRowContext(ctx, key.Engine, key.NativeID).Scan(&ts); err != nil {
			return nil, err
		}
		if ts != 0 {
			out[key] = fromNano(ts)
		}
	}
	return out, nil
}

// EventsAfter returns up to limit events of a session after an event sequence number,
// and the last one's number.
func (s *Store) EventsAfter(ctx context.Context, key Key, after int64, limit int) ([]store.Event, int64, error) {
	events, last, _, _, err := s.EventsAfterWithGen(ctx, key, after, limit)
	return events, last, err
}

// EventsAfterWithGen atomically returns up to limit events after a sequence
// number along with the session's current source_generation and cwd from the
// same SQLite snapshot.
func (s *Store) EventsAfterWithGen(ctx context.Context, key Key, after int64, limit int) ([]store.Event, int64, int64, string, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT
		COALESCE((SELECT s.source_generation FROM sessions s WHERE s.engine = e.engine AND s.native_id = e.native_id), 0),
		COALESCE((SELECT s.cwd FROM sessions s WHERE s.engine = e.engine AND s.native_id = e.native_id), ''), `+eventColumns+` FROM events e
		WHERE e.engine = ? AND e.native_id = ? AND e.seq > ? ORDER BY e.seq LIMIT ?`, key.Engine, key.NativeID, after, limit)
	if err != nil {
		return nil, after, 0, "", err
	}
	defer rows.Close()
	var events []store.Event
	last := after
	var srcGen int64
	var cwd string
	for rows.Next() {
		var gen int64
		var rowCWD string
		seq, event, err := scanEventRow(rows, &gen, &rowCWD)
		if err != nil {
			return nil, after, 0, "", err
		}
		srcGen, cwd = gen, rowCWD
		events = append(events, event)
		last = seq
	}
	return events, last, srcGen, cwd, rows.Err()
}

// NativeSourceGeneration returns the current native log replacement generation
// for ref, or ErrConversationChanged if the session row no longer exists.
func (s *Store) NativeSourceGeneration(ctx context.Context, ref store.Ref) (int64, error) {
	if ref.NativeID == "" {
		return 0, nil
	}
	var gen int64
	err := s.readDB.QueryRowContext(ctx, `SELECT source_generation FROM sessions WHERE engine = ? AND native_id = ?`,
		ref.Engine, ref.NativeID).Scan(&gen)
	if err == sql.ErrNoRows {
		return 0, ErrConversationChanged
	}
	return gen, err
}
