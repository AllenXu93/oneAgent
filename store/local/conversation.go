package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// RFC3339 offsets and optional fractions do not sort lexically. SQLite's date
// functions round fractions to milliseconds, so convert whole seconds alone
// and use the padded nine-digit fraction as their exact tie breaker.
const eventTS = `coalesce(json_extract(event,'$.ts'),'0001-01-01T00:00:00Z')`
const eventZone = `(case when substr(` + eventTS + `,-1)='Z' then 'Z' else substr(` + eventTS + `,-6) end)`
const eventSecond = `strftime('%s',substr(` + eventTS + `,1,19)||` + eventZone + `) + 0`
const eventNano = `substr(substr(` + eventTS + `,21,max(0,length(` + eventTS + `)-20-length(` + eventZone + `)))||'000000000',1,9)`
const eventOrder = eventSecond + "," + eventNano + ",seq"
const conversationPosition = `coalesce(json_extract(event,'$.position'),seq)`
const eventMessageID = `coalesce(json_extract(event,'$.message_id'),'')`

const conversationSchema = `
CREATE TABLE IF NOT EXISTS conversation_events (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	conversation TEXT NOT NULL,
	identity TEXT NOT NULL,
	event TEXT NOT NULL,
	UNIQUE (conversation, identity)
);
CREATE INDEX IF NOT EXISTS conversation_events_read ON conversation_events (conversation, seq);
CREATE INDEX IF NOT EXISTS conversation_events_position ON conversation_events (conversation,` + conversationPosition + `,seq) WHERE event <> '';
-- Opening one turn by key must not scan the whole conversation. Canonical
-- rows always carry a turn id, so the expression index is the one lookup.
-- A vanished payload is stored as an empty string; JSON functions reject it,
-- so it stays out of the partial index.
CREATE INDEX IF NOT EXISTS conversation_events_turn ON conversation_events (conversation, json_extract(event, '$.turn_id')) WHERE event <> '';
CREATE INDEX IF NOT EXISTS conversation_events_message ON conversation_events(conversation,` + eventMessageID + `) WHERE event <> '';
CREATE INDEX IF NOT EXISTS conversation_events_time ON conversation_events(conversation,` + eventOrder + `) WHERE event <> '';
CREATE TABLE IF NOT EXISTS conversation_revisions (
	conversation TEXT PRIMARY KEY,
	revision INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS conversation_native (
	engine TEXT NOT NULL,
	native_id TEXT NOT NULL,
	conversation TEXT NOT NULL,
	source_generation INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (engine, native_id, conversation)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS conversation_sources (
	conversation TEXT NOT NULL,
	source TEXT NOT NULL,
	identity TEXT NOT NULL,
	PRIMARY KEY (conversation, source)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS conversation_source_identity ON conversation_sources (conversation, identity);
`

// ConversationEvent is an event as observed from one or both transcript sources.
type ConversationEvent struct {
	NativeLink *store.CompletionLink
	Sources    []string
	Event      engine.Event
}

type CursorEvent struct {
	Cursor int64
	Event  engine.Event
}

// CollectedEvents returns source positions along with the stored events.
func (s *Store) CollectedEvents(ctx context.Context, ref store.Ref) ([]store.Event, int64, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT `+eventColumns+` FROM events
		WHERE engine = ? AND native_id = ? ORDER BY seq`, ref.Engine, ref.NativeID)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var events []store.Event
	var cursor int64
	for rows.Next() {
		seq, event, err := scanEvent(rows)
		if err != nil {
			return nil, 0, err
		}
		event.Event.Type = engine.NormalizeType(event.Event.Type)
		source := ref
		if source.Machine == "" {
			source.Machine = s.machine
		}
		event.Event.MessageID = store.NativeMessageIdentity(source, event.Offset, event.Index)
		events = append(events, event)
		cursor = seq
	}
	return events, cursor, rows.Err()
}

var ErrConversationChanged = errors.New("collected transcript changed during reconciliation")

// PublishConversation assigns one durable sequence to both observations of
// an event. Source aliases keep that sequence when collection catches up.
//
// The events are canonicalized before they are stored: a turn id, a tool's
// Kind/Summary/arguments and a CallID for every call are fixed here, in the
// data layer, so a reader never has to know which CLI produced the transcript.
//
// changed reports whether the stored conversation differs from what was
// published before, so a caller can skip waking readers when a repeated
// reconcile found nothing new.
func (s *Store) PublishConversation(ctx context.Context, id string, ref store.Ref, native CollectedPosition, events []ConversationEvent) (changed bool, err error) {
	if ref.Machine == "" {
		ref.Machine = s.machine
	}
	events = canonicalConversation(ref, id, events)
	err = s.tx(ctx, func(tx *sql.Tx) error {
		replace := false
		var current CollectedPosition
		if ref.NativeID != "" {
			var previousGeneration int64
			if err := tx.QueryRowContext(ctx, collectedPositionQuery, ref.Engine, ref.NativeID).
				Scan(&current.Tip, &current.ClientMessageRevision, &current.Generation); err != nil {
				return err
			}
			if current != native {
				return ErrConversationChanged
			}
			err := tx.QueryRowContext(ctx, `SELECT source_generation FROM conversation_native
				WHERE engine = ? AND native_id = ? AND conversation = ?`, ref.Engine, ref.NativeID, id).Scan(&previousGeneration)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			replace = err == nil && previousGeneration != current.Generation
			if _, err = tx.ExecContext(ctx, `INSERT INTO conversation_native (engine, native_id, conversation, source_generation)
				VALUES (?, ?, ?, ?) ON CONFLICT (engine, native_id, conversation) DO UPDATE SET source_generation = excluded.source_generation
				WHERE source_generation <> excluded.source_generation`, ref.Engine, ref.NativeID, id, current.Generation); err != nil {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT source, identity FROM conversation_sources WHERE conversation = ?`, id)
		if err != nil {
			return err
		}
		sources := map[string]string{}
		for rows.Next() {
			var source, identity string
			if err = rows.Scan(&source, &identity); err != nil {
				_ = rows.Close()
				return err
			}
			sources[source] = identity
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return err
		}
		previous := make(map[string]bool, len(sources))
		for _, identity := range sources {
			previous[identity] = true
		}
		// An active session republishes the same thousands of events after each
		// new line. Read the stored payloads once and write only what changed,
		// instead of issuing one UPDATE per event in the transaction.
		stored := make(map[string]string, len(previous))
		cursors := make(map[string]int64)
		eventRows, err := tx.QueryContext(ctx, `SELECT seq, identity, event FROM conversation_events WHERE conversation = ?`, id)
		if err != nil {
			return err
		}
		for eventRows.Next() {
			var identity, payload string
			var cursor int64
			if err = eventRows.Scan(&cursor, &identity, &payload); err != nil {
				_ = eventRows.Close()
				return err
			}
			stored[identity] = payload
			if replace {
				cursors[identity] = cursor
			}
		}
		err = eventRows.Err()
		_ = eventRows.Close()
		if err != nil {
			return err
		}
		var links []store.CompletionLink
		// A replaced source generation may keep every payload identical yet
		// still move identities, so it is a change even before the loop runs.
		revised, reorder := replace, false
		changed = replace
		var lastCursor int64
		visible := make(map[string]bool, len(events))
		for _, item := range events {
			identity := ""
			for _, source := range item.Sources {
				if existing := sources[source]; existing != "" && !visible[existing] {
					identity = existing
					break
				}
			}
			// Preserve the common prefix cursors. A new or reordered event
			// reserves a fresh cursor for the remainder of a replacement.
			messageKey := identity
			if replace && (reorder || cursors[identity] <= lastCursor) {
				reorder = true
				identity = ""
			}
			lastCursor = cursors[identity]
			if identity == "" {
				identity = item.Sources[0]
				if replace {
					identity = fmt.Sprintf("generation/%d/%s", current.Generation, identity)
				}
				if visible[identity] {
					identity += "/split"
				}
			}
			if messageKey == "" {
				messageKey = identity
			}
			if item.Event.MessageID == "" {
				item.Event.MessageID = store.MessageIdentity(s.machine + "/" + messageKey)
			}
			payload, err := json.Marshal(item.Event)
			if err != nil {
				return err
			}
			if _, exists := stored[identity]; !exists {
				if _, err = tx.ExecContext(ctx, `INSERT INTO conversation_events (conversation, identity, event)
					VALUES (?, ?, ?)`, id, identity, string(payload)); err != nil {
					return err
				}
				changed = true
			} else if old, ok := stored[identity]; !ok || old != string(payload) {
				if _, err = tx.ExecContext(ctx, `UPDATE conversation_events SET event = ?
					WHERE conversation = ? AND identity = ?`, string(payload), id, identity); err != nil {
					return err
				}
				revised = true
				changed = true
			}
			if item.NativeLink != nil {
				links = append(links, *item.NativeLink)
			}
			visible[identity] = true
			for _, source := range item.Sources {
				if sources[source] == identity {
					continue
				}
				if _, err = tx.ExecContext(ctx, `INSERT INTO conversation_sources (conversation, source, identity)
					VALUES (?, ?, ?) ON CONFLICT (conversation, source) DO UPDATE SET identity = excluded.identity`,
					id, source, identity); err != nil {
					return err
				}
				sources[source] = identity
			}
		}
		// Store only positions verified against the native tip in this transaction.
		if len(links) > 0 {
			data, err := json.Marshal(links)
			if err != nil {
				return err
			}
			// CROSS JOIN keeps json_each on the outer side. With a plain JOIN the
			// planner drives from events, re-parsing every link for every event
			// of the session, which turns a publish into a multi-minute scan.
			_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO completion_event_links(seq,conversation,turn_id,turn)
				SELECT e.seq,?,j.value->>'turn_id',j.value->>'turn' FROM json_each(?) j CROSS JOIN events e
				ON e.engine=? AND e.native_id=? AND e.file_offset=j.value->>'offset' AND e.idx=j.value->>'index'`,
				id, string(data), ref.Engine, ref.NativeID)
			if err != nil {
				return err
			}
		}
		// Retain cursor assignments through a reparse, but clear vanished content.
		for identity := range previous {
			if visible[identity] || stored[identity] == "" {
				continue
			}
			if _, err = tx.ExecContext(ctx, `UPDATE conversation_events SET event = ''
				WHERE conversation = ? AND identity = ? AND event <> ''`, id, identity); err != nil {
				return err
			}
			revised = true
			changed = true
		}
		if revised {
			_, err = tx.ExecContext(ctx, `INSERT INTO conversation_revisions (conversation, revision) VALUES (?, 1)
				ON CONFLICT (conversation) DO UPDATE SET revision = revision + 1`, id)
			return err
		}
		return nil
	})
	return changed, err
}

func (s *Store) ConversationRevision(ctx context.Context, id string) (int64, error) {
	var revision int64
	err := s.readDB.QueryRowContext(ctx, `SELECT COALESCE((
		SELECT revision FROM conversation_revisions WHERE conversation = ?
	), 0)`, id).Scan(&revision)
	return revision, err
}

// ConversationVersion changes when the journal appends or rewrites an event.
type ConversationVersion struct {
	Revision int64
	Head     int64
}

func (s *Store) ConversationVersion(ctx context.Context, id string) (ConversationVersion, error) {
	var version ConversationVersion
	err := s.readDB.QueryRowContext(ctx, `SELECT
		coalesce((SELECT revision FROM conversation_revisions WHERE conversation = ?1), 0),
		coalesce((SELECT max(seq) FROM conversation_events WHERE conversation = ?1 AND event <> ''), 0)`,
		id).Scan(&version.Revision, &version.Head)
	return version, err
}

// canonicalConversation applies the one normalization every stored event goes
// through, without changing the caller's slice.
func canonicalConversation(ref store.Ref, id string, events []ConversationEvent) []ConversationEvent {
	flat := make([]engine.Event, len(events))
	anchors := make([]string, len(events))
	for i, item := range events {
		flat[i] = item.Event
		anchors[i] = flat[i].MessageID
		for _, source := range item.Sources {
			if native, ok := strings.CutPrefix(source, "n/"); ok {
				var offset int64
				var index int
				if n, _ := fmt.Sscanf(native, "%d/%d/", &offset, &index); n == 2 {
					anchors[i] = store.NativeMessageIdentity(ref, offset, index)
					break
				}
			}
		}
		if anchors[i] == "" && len(item.Sources) != 0 {
			anchors[i] = store.MessageIdentity(id + "/" + item.Sources[0])
		}
	}
	flat = engine.IndexTranscript(flat, anchors)
	out := make([]ConversationEvent, len(events))
	copy(out, events)
	for i := range out {
		out[i].Event = flat[i]
	}
	return out
}

// ConversationEvents reads the durable stream in delivery order.
func (s *Store) ConversationEvents(ctx context.Context, id string, after int64) ([]CursorEvent, error) {
	return s.ConversationWindow(ctx, id, after, 0)
}

// ConversationWindow can read just the latest events through the existing
// conversation/sequence index.
func (s *Store) ConversationWindow(ctx context.Context, id string, after int64, tail int) ([]CursorEvent, error) {
	return s.conversationWindow(ctx, id, after, 0, tail)
}

func (s *Store) ConversationWindowBefore(ctx context.Context, id string, before int64, tail int) ([]CursorEvent, error) {
	return s.conversationWindow(ctx, id, 0, before, tail)
}

// ConversationHead is the latest delivery cursor, which can belong to an event
// inserted earlier in transcript order.
func (s *Store) ConversationHead(ctx context.Context, id string) (int64, error) {
	var cursor int64
	err := s.readDB.QueryRowContext(ctx, `SELECT coalesce(max(seq),0)
		FROM conversation_events WHERE conversation = ? AND event <> ''`, id).Scan(&cursor)
	return cursor, err
}

func (s *Store) conversationWindow(ctx context.Context, id string, after, before int64, tail int) ([]CursorEvent, error) {
	if after > 0 {
		var belongs bool
		if err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_events
			WHERE seq = ? AND conversation = ?)`, after, id).Scan(&belongs); err != nil {
			return nil, err
		}
		if !belongs {
			return nil, store.ErrHistoryCursor
		}
	}
	query := `SELECT seq, event FROM conversation_events WHERE conversation = ? AND event <> ''`
	args := []any{id}
	// A first page can seek straight to the tail of the position index.
	// Adding seq > 0 makes SQLite walk the sequence index and sort the history.
	if after > 0 {
		query += ` AND seq > ?`
		args = append(args, after)
	}
	if before > 0 {
		var position int64
		err := s.readDB.QueryRowContext(ctx, `SELECT `+conversationPosition+` FROM conversation_events
			WHERE seq = ? AND conversation = ? AND event <> ''`, before, id).Scan(&position)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrHistoryCursor
		}
		if err != nil {
			return nil, err
		}
		query += ` AND (` + conversationPosition + `,seq) < (?,?)`
		args = append(args, position, before)
	}
	// The cursor acknowledges writes; the position determines what readers see.
	if tail > 0 {
		query = `SELECT seq, event FROM (` + query + `
			ORDER BY ` + conversationPosition + ` DESC, seq DESC LIMIT ?) ORDER BY ` + conversationPosition + `,seq`
		args = append(args, tail)
	} else {
		query += ` ORDER BY ` + conversationPosition + `,seq`
	}
	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CursorEvent
	for rows.Next() {
		item, err := scanConversationEvent(rows, id)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func scanConversationEvent(rows *sql.Rows, id string) (CursorEvent, error) {
	var item CursorEvent
	var raw []byte
	if err := rows.Scan(&item.Cursor, &raw); err != nil {
		return item, err
	}
	if err := json.Unmarshal(raw, &item.Event); err != nil {
		return item, err
	}
	if item.Event.MessageID == "" {
		// A row written before identities were assigned still needs a turn
		// key that does not depend on how a window was cut. The durable
		// sequence supplies one, and it stays the same across pages and
		// reparses because the row keeps its cursor.
		item.Event.MessageID = legacyConversationMessageID(id, item.Cursor)
	}
	return item, nil
}

// ConversationTurnIDAt reads a cursor's turn without loading its payload.
func (s *Store) ConversationTurnIDAt(ctx context.Context, id string, cursor int64) (string, error) {
	var turn string
	err := s.readDB.QueryRowContext(ctx, `SELECT coalesce(json_extract(event,'$.turn_id'),'') FROM conversation_events
		WHERE conversation=? AND seq=? AND event<>''`, id, cursor).Scan(&turn)
	if errors.Is(err, sql.ErrNoRows) {
		return "", store.ErrHistoryCursor
	}
	return turn, err
}

// ConversationTurn returns every event of one canonical turn, in order, and
// the turn's 1-based position among the session's turns. A key from a summary
// names the turn; the fold's row is then reachable even when it has aged out
// of the bounded window. Canonical rows always carry a turn id, so an ordinal
// key names no stored turn.
func (s *Store) ConversationTurn(ctx context.Context, id, key string) ([]CursorEvent, int, error) {
	// A client may hand back the summary's key or the bare turn id. An n:
	// key is a window ordinal, not a stored id, so it cannot be looked up.
	if strings.HasPrefix(key, "n:") {
		return nil, 0, store.ErrTurnNotFound
	}
	turn := strings.TrimPrefix(key, "id:")
	if turn == "" {
		return nil, 0, store.ErrTurnNotFound
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT seq, event FROM conversation_events
		WHERE conversation = ? AND event <> '' AND json_extract(event, '$.turn_id') =
			coalesce((SELECT json_extract(event, '$.turn_id') FROM conversation_events
				WHERE conversation = ? AND event <> '' AND `+eventMessageID+` = ?
				AND ? LIKE 'history_%' LIMIT 1), ?)
		ORDER BY `+conversationPosition+`,seq`, id, id, strings.TrimPrefix(turn, "history_"), turn, turn)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []CursorEvent
	for rows.Next() {
		item, err := scanConversationEvent(rows, id)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, item)
	}
	if err = rows.Err(); err != nil {
		return nil, 0, err
	}
	// Release the read connection before the next lookup so concurrent turns
	// cannot pin every connection in the pool while waiting for another.
	_ = rows.Close()
	if len(out) == 0 {
		return nil, 0, store.ErrTurnNotFound
	}
	if order := out[0].Event.TurnOrder; order > 0 {
		return out, order, nil
	}
	var before int
	if err = s.readDB.QueryRowContext(ctx, `SELECT COUNT(DISTINCT json_extract(event, '$.turn_id'))
		FROM conversation_events WHERE conversation = ? AND event <> '' AND seq < ?`,
		id, out[0].Cursor).Scan(&before); err != nil {
		return nil, 0, err
	}
	return out, before + 1, nil
}

// clearCollectedConversation drops a collected-only payload when its original
// archive is removed. The row still reserves its previously issued cursor.
func clearCollectedConversation(ctx context.Context, tx *sql.Tx, key Key) error {
	result, err := tx.ExecContext(ctx, `UPDATE conversation_events AS e SET event = ''
		WHERE e.event <> '' AND e.conversation IN (
			SELECT conversation FROM conversation_native WHERE engine = ? AND native_id = ?
		) AND NOT EXISTS (
			SELECT 1 FROM conversation_sources s WHERE s.conversation = e.conversation
			AND s.identity = e.identity AND s.source LIKE 'w/%'
		)`, key.Engine, key.NativeID)
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil || changed == 0 {
		return err
	}
	// Removing a native payload can change an older turn without moving
	// the head when later worker events remain in the journal.
	_, err = tx.ExecContext(ctx, `INSERT INTO conversation_revisions (conversation, revision)
		SELECT conversation, 1 FROM conversation_native WHERE engine = ? AND native_id = ?
		ON CONFLICT (conversation) DO UPDATE SET revision = revision + 1`, key.Engine, key.NativeID)
	return err
}

func (s *Store) CollectedTip(ctx context.Context, ref store.Ref) (int64, error) {
	var seq int64
	err := s.readDB.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM events
		WHERE engine = ? AND native_id = ?`, ref.Engine, ref.NativeID).Scan(&seq)
	return seq, err
}

// CollectedPosition identifies the native events and any receipt-only updates.
type CollectedPosition struct {
	Tip                   int64
	ClientMessageRevision int64
	Generation            int64
}

const collectedPositionQuery = `SELECT
	COALESCE((SELECT MAX(seq) FROM events WHERE engine = ?1 AND native_id = ?2), 0),
	COALESCE((SELECT client_message_revision FROM sessions WHERE engine = ?1 AND native_id = ?2), 0),
	COALESCE((SELECT source_generation FROM sessions WHERE engine = ?1 AND native_id = ?2), 0)`

func (s *Store) CollectedPosition(ctx context.Context, ref store.Ref) (CollectedPosition, error) {
	var pos CollectedPosition
	err := s.readDB.QueryRowContext(ctx, collectedPositionQuery, ref.Engine, ref.NativeID).
		Scan(&pos.Tip, &pos.ClientMessageRevision, &pos.Generation)
	return pos, err
}
