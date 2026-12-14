package local

import (
	"context"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// WorkReceiptEvents only searches the claimed source and the short receipt lifetime.
func (s *Store) WorkReceiptEvents(ctx context.Context, ref store.Ref, receipt string, since time.Time) ([]store.Event, error) {
	return s.readWorkEvents(ctx, ref, "AND ts >= ? AND type = ? AND instr(output, ?) > 0 LIMIT 3",
		since.UnixNano(), engine.TypeToolResult, receipt)
}

func (s *Store) WorkCallEvents(ctx context.Context, ref store.Ref, callID string, since time.Time) ([]store.Event, error) {
	return s.readWorkEvents(ctx, ref, "AND ts >= ? AND type IN (?, ?) AND call_id = ? ORDER BY file_offset, idx LIMIT 3",
		since.UnixNano(), engine.TypeToolUse, engine.TypeToolResult, callID)
}

// WorkReceiptPrompt returns the last native user observation before the receipt in file order.
func (s *Store) WorkReceiptPrompt(ctx context.Context, ref store.Ref, result store.Event) ([]store.Event, error) {
	return s.readWorkEvents(ctx, ref, "AND type = ? AND (file_offset, idx) < (?, ?) ORDER BY file_offset DESC, idx DESC LIMIT 1",
		engine.TypeUser, result.Offset, result.Index)
}

func (s *Store) WorkLatestPrompt(ctx context.Context, ref store.Ref) ([]store.Event, error) {
	return s.readWorkEvents(ctx, ref, "AND type = ? ORDER BY seq DESC LIMIT 1", engine.TypeUser)
}

func (s *Store) WorkRecentEvents(ctx context.Context, ref store.Ref, since time.Time) ([]store.Event, error) {
	return s.readWorkEvents(ctx, ref, "AND ts >= ? ORDER BY seq DESC LIMIT 128", since.UnixNano())
}

func (s *Store) readWorkEvents(ctx context.Context, ref store.Ref, filter string, args ...any) ([]store.Event, error) {
	rows, err := s.readDB.QueryContext(ctx, "SELECT "+eventColumns+" FROM events WHERE engine = ? AND native_id = ? "+filter,
		append([]any{ref.Engine, ref.NativeID}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Event
	for rows.Next() {
		_, e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		e.Event.Type = engine.NormalizeType(e.Event.Type)
		if ref.Machine == "" {
			ref.Machine = s.machine
		}
		e.Event.MessageID = store.NativeMessageIdentity(ref, e.Offset, e.Index)
		out = append(out, e)
	}
	return out, rows.Err()
}

// WorkCanonicalEvent locates a native observation after the ordinary merge.
func (s *Store) WorkCanonicalEvent(ctx context.Context, conversation, source string) (engine.Event, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT e.seq,e.event FROM conversation_sources src
		JOIN conversation_events e ON e.conversation = src.conversation AND e.identity = src.identity
		WHERE src.conversation = ? AND src.source = ? AND e.event <> ''`, conversation, source)
	if err != nil {
		return engine.Event{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return engine.Event{}, rows.Err()
	}
	item, err := scanConversationEvent(rows, conversation)
	return item.Event, err
}

func (s *Store) WorkCanonicalPair(ctx context.Context, conversation, callSource, resultSource string) (engine.Event, error) {
	call, err := s.WorkCanonicalEvent(ctx, conversation, callSource)
	if err != nil || call.Type != engine.TypeToolUse || call.CallID == "" || call.TurnID == "" || call.Imported {
		return engine.Event{}, err
	}
	result, err := s.WorkCanonicalEvent(ctx, conversation, resultSource)
	if err != nil || result.Type != engine.TypeToolResult || result.Imported || result.IsError ||
		result.TurnID != call.TurnID || result.CallID != call.CallID || result.Position <= call.Position {
		return engine.Event{}, err
	}
	return result, nil
}

// WorkCanonicalWorkerReceipt finds the unique worker result when neither native
// tool observation survived the merge as a source alias.
func (s *Store) WorkCanonicalWorkerReceipt(ctx context.Context, conversation, callSource, resultSource, receipt string) (engine.Event, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT e.seq,e.event FROM conversation_events e
		WHERE e.conversation = ? AND e.event <> '' AND json_extract(e.event,'$.type') = 'tool_result'
		AND instr(json_extract(e.event,'$.output'), ?) > 0
		AND EXISTS (SELECT 1 FROM conversation_sources worker WHERE worker.conversation = e.conversation
			AND worker.identity = e.identity AND substr(worker.source, 1, 2) = 'w/')
		AND NOT EXISTS (SELECT 1 FROM conversation_sources native WHERE native.conversation = e.conversation
			AND native.source IN (?, ?)) LIMIT 2`, conversation, receipt, callSource, resultSource)
	if err != nil {
		return engine.Event{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return engine.Event{}, rows.Err()
	}
	item, err := scanConversationEvent(rows, conversation)
	if err != nil || rows.Next() {
		return engine.Event{}, err
	}
	return item.Event, rows.Err()
}

// WorkManagedTurn verifies that the managed journal contributed the turn's user message.
func (s *Store) WorkManagedTurn(ctx context.Context, conversation, turn, managed string) (bool, error) {
	var matches bool
	err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_events e
		JOIN conversation_sources src ON src.conversation = e.conversation AND src.identity = e.identity
		WHERE e.conversation = ? AND e.event <> '' AND json_extract(e.event, '$.turn_id') = ?
		AND json_extract(e.event, '$.type') = 'user' AND substr(src.source, 1, length(?)) = ?)`,
		conversation, turn, "w/"+managed+"/", "w/"+managed+"/").Scan(&matches)
	return matches, err
}

// WorkRecentlyCompletedRefs bounds recovery after a dropped bus notification.
func (s *Store) WorkRecentlyCompletedRefs(ctx context.Context, since time.Time) ([]store.Ref, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT engine,native_id FROM sessions
		WHERE excluded = 0 AND cwd <> '' AND parent = '' AND owner = '' AND archived = 0
		AND updated >= ? AND state = ? AND engine IN ('codex','claude') ORDER BY updated DESC LIMIT 256`,
		since.UnixNano(), engine.StateDone)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var refs []store.Ref
	for rows.Next() {
		var ref store.Ref
		if err := rows.Scan(&ref.Engine, &ref.NativeID); err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}
