// Package local is a machine's own database: the sessions and events collected from the
// CLIs' files, and what has not reached the Sink yet. It is SQLite in WAL mode (pure Go,
// no cgo), so a daemon can write while commands read.
//
// Three kinds of caller use it. The collector records how far each file has been read.
// The uploader takes what is new since the last upload. Readers list and read sessions.
package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// FileName is the database's name inside the state directory.
const FileName = "oneagent.db"

var ErrSessionNotCollected = errors.New("session is not available in the local store")

// A row of sessions with an empty cwd is a placeholder: the host or the daemon knows
// the session, but its file has not been read far enough to say where it ran. Readers
// and the uploader leave it out.
//
// row_dirty counts changes to a session's row. The uploader notes the count it read and
// clears it only if it is still that count, so a change made during an upload is not lost.
const schema = `
CREATE TABLE IF NOT EXISTS sessions (
	engine       TEXT NOT NULL,
	native_id    TEXT NOT NULL,
	path         TEXT NOT NULL DEFAULT '',
	size         INTEGER NOT NULL DEFAULT 0,
	mtime        INTEGER NOT NULL DEFAULT 0,
	read_offset  INTEGER NOT NULL DEFAULT 0,
	source_stamp BLOB NOT NULL DEFAULT X'',
	source_missing INTEGER NOT NULL DEFAULT 0,
	source_generation INTEGER NOT NULL DEFAULT 0,
	meta         TEXT NOT NULL DEFAULT '{}',
	excluded     INTEGER NOT NULL DEFAULT 0,
	cwd          TEXT NOT NULL DEFAULT '',
	parent       TEXT NOT NULL DEFAULT '',
	workspace    TEXT NOT NULL DEFAULT '',
	workspace_id TEXT NOT NULL DEFAULT '',
	archived     INTEGER NOT NULL DEFAULT 0,
	title        TEXT NOT NULL DEFAULT '',
	model        TEXT NOT NULL DEFAULT '',
	effort       TEXT NOT NULL DEFAULT '',
	state        TEXT NOT NULL DEFAULT '',
	started      INTEGER NOT NULL DEFAULT 0,
	updated      INTEGER NOT NULL DEFAULT 0,
	managed_id   TEXT NOT NULL DEFAULT '',
	status       TEXT NOT NULL DEFAULT '',
	owner        TEXT NOT NULL DEFAULT '',
	uploaded_seq INTEGER NOT NULL DEFAULT 0,
	row_dirty    INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (engine, native_id)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS events (
	seq          INTEGER PRIMARY KEY AUTOINCREMENT,
	engine       TEXT NOT NULL,
	native_id    TEXT NOT NULL,
	file_offset  INTEGER NOT NULL,
	idx          INTEGER NOT NULL,
	ts           INTEGER NOT NULL DEFAULT 0,
	turn         INTEGER NOT NULL DEFAULT 0,
	turn_id      TEXT NOT NULL DEFAULT '',
	type         TEXT NOT NULL,
	text         TEXT NOT NULL DEFAULT '',
	tool         TEXT NOT NULL DEFAULT '',
	call_id      TEXT NOT NULL DEFAULT '',
	kind         TEXT NOT NULL DEFAULT '',
	command      TEXT NOT NULL DEFAULT '',
	path         TEXT NOT NULL DEFAULT '',
	pattern      TEXT NOT NULL DEFAULT '',
	old_text     TEXT NOT NULL DEFAULT '',
	new_text     TEXT NOT NULL DEFAULT '',
	stream_id    TEXT NOT NULL DEFAULT '',
	input        TEXT NOT NULL DEFAULT '',
	output       TEXT NOT NULL DEFAULT '',
	output_bytes INTEGER NOT NULL DEFAULT 0,
	is_error     INTEGER NOT NULL DEFAULT 0,
	summary      TEXT NOT NULL DEFAULT '',
	model        TEXT NOT NULL DEFAULT '',
	input_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens INTEGER NOT NULL DEFAULT 0,
	cache_write_tokens INTEGER NOT NULL DEFAULT 0,
	usage_id     TEXT NOT NULL DEFAULT '',
	native_message_id TEXT NOT NULL DEFAULT '',
	UNIQUE (engine, native_id, file_offset, idx)
);
CREATE INDEX IF NOT EXISTS events_session ON events (engine, native_id, seq);
CREATE TABLE IF NOT EXISTS outbox (
	id        INTEGER PRIMARY KEY AUTOINCREMENT,
	kind      TEXT NOT NULL,
	engine    TEXT NOT NULL,
	native_id TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS machine (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL,
	dirty INTEGER NOT NULL DEFAULT 0
);
`

// Store is safe for concurrent use. Writes from several goroutines and processes wait
// for each other.
type Store struct {
	db      *sql.DB
	machine string
}

// Key identifies a session on this machine.
type Key struct {
	Engine   string
	NativeID string
}

// Open opens the database in dir, creating it if needed. Machine names the sessions it
// returns.
func Open(dir, machine string) (*Store, error) {
	path := (&url.URL{Path: filepath.Join(dir, FileName)}).EscapedPath()
	query := url.Values{"_pragma": {"busy_timeout(10000)", "journal_mode(WAL)", "synchronous(NORMAL)"}, "_txlock": {"immediate"}}
	db, err := sql.Open("sqlite", "file:"+path+"?"+query.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	if err = execSchema(db, schema+conversationSchema+conversationMediaSchema+workerArchiveSchema+completionSchema+clientCacheSchema+turnResultSchema+sendReceiptSchema+workspaceOverrideSchema+reclaimCheckSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	// A database written before workspaces or archives existed gets the columns here.
	if err = ensureColumn(db, "sessions", "workspace", "TEXT NOT NULL DEFAULT ''"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	if err = ensureColumn(db, "sessions", "workspace_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	if err = ensureColumn(db, "sessions", "archived", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	if err = ensureColumn(db, "sessions", "parent", "TEXT NOT NULL DEFAULT ''"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	for _, column := range [][2]string{
		{"source_stamp", "BLOB NOT NULL DEFAULT X''"},
		{"source_missing", "INTEGER NOT NULL DEFAULT 0"},
		{"source_generation", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err = ensureColumn(db, "sessions", column[0], column[1]); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("open local store %s: %w", path, err)
		}
	}
	if err = ensureColumn(db, "conversation_native", "source_generation", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	for _, column := range [][2]string{
		{"model", "TEXT NOT NULL DEFAULT ''"},
		{"input_tokens", "INTEGER NOT NULL DEFAULT 0"},
		{"output_tokens", "INTEGER NOT NULL DEFAULT 0"},
		{"cache_read_tokens", "INTEGER NOT NULL DEFAULT 0"},
		{"cache_write_tokens", "INTEGER NOT NULL DEFAULT 0"},
		{"usage_id", "TEXT NOT NULL DEFAULT ''"},
		{"turn", "INTEGER NOT NULL DEFAULT 0"},
		{"turn_id", "TEXT NOT NULL DEFAULT ''"},
		{"kind", "TEXT NOT NULL DEFAULT ''"},
		{"command", "TEXT NOT NULL DEFAULT ''"},
		{"path", "TEXT NOT NULL DEFAULT ''"},
		{"pattern", "TEXT NOT NULL DEFAULT ''"},
		{"old_text", "TEXT NOT NULL DEFAULT ''"},
		{"new_text", "TEXT NOT NULL DEFAULT ''"},
		{"stream_id", "TEXT NOT NULL DEFAULT ''"},
		{"native_message_id", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err = ensureColumn(db, "events", column[0], column[1]); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("open local store %s: %w", path, err)
		}
	}
	// The cost report looks a repeated call up by its id; an old database gets the
	// index only now that the column exists.
	if err = execSchema(db, `CREATE INDEX IF NOT EXISTS events_usage ON events (engine, usage_id) WHERE usage_id <> ''`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	// The usage report reads only rows with tokens and groups them by the
	// hour. Covering those columns keeps the scan from reading the transcript
	// text of every event, which on a long history is seconds of work.
	if err = execSchema(db, `CREATE INDEX IF NOT EXISTS events_usage_cover ON events
		(ts, engine, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, usage_id, seq)
		WHERE input_tokens > 0 OR output_tokens > 0 OR cache_read_tokens > 0 OR cache_write_tokens > 0`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	// The session list asks for the newest event of every session at once; this
	// index lets each MAX(ts) seek instead of scanning that session's events.
	if err = execSchema(db, `CREATE INDEX IF NOT EXISTS events_latest ON events (engine, native_id, ts)`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	// The session list wants the rows it shows in updated order. The daemon
	// rebuilds that list on every change, so the sort it used to do over the
	// whole table is on the hot path; the partial index holds exactly the listed
	// rows in the order the query asks for. A fixture older than the list query
	// itself has no updated column, and is left without the index rather than
	// failing to open.
	if hasUpdated, err := hasColumn(db, "sessions", "updated"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	} else if hasUpdated {
		if err = execSchema(db, `CREATE INDEX IF NOT EXISTS sessions_list ON sessions (updated DESC)
			WHERE excluded = 0 AND cwd <> '' AND parent = ''`); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("open local store %s: %w", path, err)
		}
	}
	return &Store{db: db, machine: machine}, nil
}

// execSchema runs DDL that may race another process opening the same file at
// the same moment. The busy timeout does not always cover schema changes, so a
// brief retry turns that race into a wait instead of an error.
func execSchema(db *sql.DB, query string) error {
	var err error
	for attempt := 0; attempt < 400; attempt++ {
		if _, err = db.Exec(query); err == nil {
			return nil
		}
		if !strings.Contains(err.Error(), "database is locked") && !strings.Contains(err.Error(), "SQLITE_BUSY") {
			return err
		}
		time.Sleep(25 * time.Millisecond)
	}
	return err
}

// hasColumn reports whether table already has column.
func hasColumn(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, primary int
		var name, kind string
		var dflt sql.NullString
		if err = rows.Scan(&cid, &name, &kind, &notNull, &dflt, &primary); err != nil {
			return false, err
		}
		if name == column {
			return true, rows.Err()
		}
	}
	return false, rows.Err()
}

// ensureColumn adds a column that an older schema lacks. SQLite has no ADD COLUMN IF
// NOT EXISTS, so the current columns are read first.
func ensureColumn(db *sql.DB, table, column, decl string) error {
	exists, err := hasColumn(db, table, column)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	err = execSchema(db, `ALTER TABLE `+table+` ADD COLUMN `+column+` `+decl)
	// Another process opening the same old database may have added it between the read
	// above and this ALTER, and that is the outcome we wanted.
	if err != nil && strings.Contains(err.Error(), "duplicate column name") {
		return nil
	}
	return err
}

// Close releases the database.
func (s *Store) Close() { _ = s.db.Close() }

func nano(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func fromNano(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}

// tx runs fn in a write transaction.
func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Progress is how far one session's file has been read.
type Progress struct {
	Path string
	// Size and ModTime are the file as it was when it was last read to its end. A file
	// that still matches them has nothing new.
	Size    int64
	ModTime time.Time
	// Offset is where reading goes on, in the file's decompressed bytes.
	Offset     int64
	Meta       engine.SessionMeta
	Excluded   bool
	Stamp      []byte
	Missing    bool
	Generation int64
	// Workspace and WorkspaceID are what the row recorded, so a changed
	// registry can be noticed even when the file itself did not change.
	Workspace   string
	WorkspaceID string
}

// Progress returns what is known of every session file, in one query.
func (s *Store) Progress(ctx context.Context) (map[Key]Progress, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT engine, native_id, path, size, mtime, read_offset, meta, excluded, workspace, workspace_id, source_stamp, source_missing, source_generation FROM sessions WHERE path <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[Key]Progress{}
	for rows.Next() {
		var key Key
		var p Progress
		var mtime int64
		var meta string
		if err = rows.Scan(&key.Engine, &key.NativeID, &p.Path, &p.Size, &mtime, &p.Offset, &meta, &p.Excluded, &p.Workspace, &p.WorkspaceID, &p.Stamp, &p.Missing, &p.Generation); err != nil {
			return nil, err
		}
		p.ModTime = fromNano(mtime)
		if err = json.Unmarshal([]byte(meta), &p.Meta); err != nil {
			return nil, fmt.Errorf("meta of session %s:%s: %w", key.Engine, key.NativeID, err)
		}
		out[key] = p
	}
	return out, rows.Err()
}

// ProgressOf returns what is known of a single session file. Reading one key
// avoids loading every session's metadata to answer a per-session question.
func (s *Store) ProgressOf(ctx context.Context, key Key) (Progress, bool, error) {
	var p Progress
	var mtime int64
	var meta string
	err := s.db.QueryRowContext(ctx, `SELECT path, size, mtime, read_offset, meta, excluded, workspace, workspace_id, source_stamp, source_missing, source_generation
		FROM sessions WHERE engine=? AND native_id=? AND path <> ''`, key.Engine, key.NativeID).
		Scan(&p.Path, &p.Size, &mtime, &p.Offset, &meta, &p.Excluded, &p.Workspace, &p.WorkspaceID, &p.Stamp, &p.Missing, &p.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return p, false, nil
	}
	if err != nil {
		return p, false, err
	}
	p.ModTime = fromNano(mtime)
	if err = json.Unmarshal([]byte(meta), &p.Meta); err != nil {
		return p, false, fmt.Errorf("meta of session %s:%s: %w", key.Engine, key.NativeID, err)
	}
	return p, true, nil
}

// SaveNativeStamp upgrades a checkpoint without dirtying a session's summary.
func (s *Store) SaveNativeStamp(ctx context.Context, key Key, stamp []byte) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET source_stamp = ?, source_missing = 0 WHERE engine = ? AND native_id = ?`, stamp, key.Engine, key.NativeID)
	return err
}

// MarkMissingNativeSource retains collected history when its file disappears.
func (s *Store) MarkMissingNativeSource(ctx context.Context, key Key) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET source_missing = 1 WHERE engine = ? AND native_id = ? AND path <> '' AND source_missing = 0`, key.Engine, key.NativeID)
	return err
}

// MarkMissingNativeSources also covers files removed while the daemon was stopped.
func (s *Store) MarkMissingNativeSources(ctx context.Context, engine string, active map[Key]bool) error {
	rows, err := s.db.QueryContext(ctx, `SELECT native_id FROM sessions WHERE engine = ? AND path <> '' AND source_missing = 0`, engine)
	if err != nil {
		return err
	}
	var missing []Key
	for rows.Next() {
		key := Key{Engine: engine}
		if err = rows.Scan(&key.NativeID); err != nil {
			_ = rows.Close()
			return err
		}
		if !active[key] {
			missing = append(missing, key)
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}
	for _, key := range missing {
		if err := s.MarkMissingNativeSource(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

// Step is one batch of a file: the events read, and where reading has got to. The
// events and the offset are written in one transaction, so a crash repeats a batch at
// worst, and events are keyed by position, so a repeat adds nothing.
type Step struct {
	Path   string
	Offset int64
	Meta   engine.SessionMeta
	// Parent names the session this file is part of, when it is not a session of
	// its own. See engine.SessionFile.Parent.
	Parent string
	// Workspace is the named workspace of Meta.CWD, when one holds it.
	Workspace string
	// WorkspaceID is that workspace's cross-machine identity.
	WorkspaceID string
	// Updated is the file's modification time.
	Updated time.Time
	Events  []store.Event
	// Complete says the file was read to its end as it was at Size and ModTime. Until
	// then a restart carries on from Offset.
	Complete bool
	Size     int64
	ModTime  time.Time
	Stamp    []byte
}

// Commit writes a step.
func (s *Store) Commit(ctx context.Context, key Key, step Step) error {
	return s.tx(ctx, func(tx *sql.Tx) error { return commitStep(ctx, tx, key, step) })
}

func commitStep(ctx context.Context, tx *sql.Tx, key Key, step Step) error {
	meta, err := json.Marshal(step.Meta)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
			INSERT INTO sessions (engine, native_id, path, size, mtime, read_offset, meta, excluded, cwd, parent, title, model, effort, state, started, updated, row_dirty, workspace, workspace_id, source_stamp, source_missing)
			VALUES (?1, ?2, ?3, CASE WHEN ?16 THEN ?4 ELSE 0 END, CASE WHEN ?16 THEN ?5 ELSE 0 END, ?6, ?7, 0, ?8, ?9, ?10, ?11, ?12, ?13, ?14, ?15, 1, ?17, ?18, COALESCE(?19, X''), 0)
			ON CONFLICT (engine, native_id) DO UPDATE SET
				path = excluded.path, read_offset = excluded.read_offset, meta = excluded.meta, excluded = 0,
				source_stamp = excluded.source_stamp, source_missing = 0,
				size = CASE WHEN ?16 THEN excluded.size ELSE sessions.size END,
				mtime = CASE WHEN ?16 THEN excluded.mtime ELSE sessions.mtime END,
				cwd = excluded.cwd, parent = excluded.parent, workspace = excluded.workspace, workspace_id = excluded.workspace_id, title = excluded.title,
				model = excluded.model, effort = excluded.effort,
				state = excluded.state, started = excluded.started, updated = excluded.updated,
				row_dirty = sessions.row_dirty + 1`,
		key.Engine, key.NativeID, step.Path, step.Size, nano(step.ModTime), step.Offset, string(meta),
		step.Meta.CWD, step.Parent, step.Meta.Title, step.Meta.Model, step.Meta.Effort, step.Meta.State,
		nano(step.Meta.Started), nano(step.Updated), step.Complete, step.Workspace, step.WorkspaceID, step.Stamp)
	if err != nil {
		return err
	}
	if len(step.Events) == 0 {
		return nil
	}
	insert, err := tx.PrepareContext(ctx, `
			INSERT INTO events (engine, native_id, file_offset, idx, ts, turn, turn_id, type, text, tool, call_id, kind, command, path, pattern, old_text, new_text, stream_id, input, output, output_bytes, is_error, summary, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, usage_id, native_message_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (engine, native_id, file_offset, idx) DO NOTHING`)
	if err != nil {
		return err
	}
	defer insert.Close()
	for _, event := range step.Events {
		e := event.Event
		var usageModel string
		var inTokens, outTokens, cacheRead, cacheWrite int64
		if e.Usage != nil {
			usageModel, inTokens, outTokens, cacheRead, cacheWrite = e.Usage.Model, e.Usage.Input, e.Usage.Output, e.Usage.CacheRead, e.Usage.CacheWrite
		}
		if _, err = insert.ExecContext(ctx, key.Engine, key.NativeID, event.Offset, event.Index, nano(e.Time),
			e.Turn, e.TurnID, e.Type, e.Text, e.Tool, e.CallID, e.Kind, e.Command, e.Path, e.Pattern,
			e.OldText, e.NewText, e.StreamID, string(e.Input), e.Output, e.OutputBytes, e.IsError, e.Summary,
			usageModel, inTokens, outTokens, cacheRead, cacheWrite, e.UsageID, e.NativeMessageID); err != nil {
			return err
		}
	}
	return nil
}

// CommitReplacement atomically switches the native history. Parsing is done
// before taking the write lock; next reads the staged batches until io.EOF.
func (s *Store) CommitReplacement(ctx context.Context, key Key, next func() (Step, error)) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := forget(ctx, tx, key, false); err != nil {
			return err
		}
		if err := resetNativeMedia(ctx, tx, key); err != nil {
			return err
		}
		ref := store.Ref{Machine: s.machine, Engine: key.Engine, NativeID: key.NativeID}
		if _, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision)
			SELECT session,turn_id,'summary',finished FROM turn_completions WHERE source='' AND upload_ref=?
			ON CONFLICT DO NOTHING`, ref.String()); err != nil {
			return err
		}
		for {
			step, err := next()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if err = commitStep(ctx, tx, key, step); err != nil {
				return err
			}
		}
	})
}

func resetNativeMedia(ctx context.Context, tx *sql.Tx, key Key) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM conversation_media WHERE ref = ?`, key.Engine+":"+key.NativeID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE sessions SET source_generation = source_generation + 1 WHERE engine = ? AND native_id = ?`, key.Engine, key.NativeID)
	return err
}

// forget deletes a session's events and, when the session was ever stored, queues the
// same deletion for the Sink. A session that never got past a placeholder cannot have
// reached it.
func forget(ctx context.Context, tx *sql.Tx, key Key, clearConversation bool) error {
	var stored bool
	err := tx.QueryRowContext(ctx, `SELECT cwd <> '' FROM sessions WHERE engine = ? AND native_id = ?`, key.Engine, key.NativeID).Scan(&stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM events WHERE engine = ? AND native_id = ?`, key.Engine, key.NativeID); err != nil {
		return err
	}
	if clearConversation {
		if err = clearCollectedConversation(ctx, tx, key); err != nil {
			return err
		}
	}
	if stored {
		return queueDelete(ctx, tx, key)
	}
	return nil
}

// queueDelete adds a remote delete unless one is already waiting: it covers everything
// uploaded so far, and the uploader runs the outbox before it uploads anything.
func queueDelete(ctx context.Context, tx *sql.Tx, key Key) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO outbox (kind, engine, native_id)
		SELECT 'delete', ?1, ?2
		WHERE NOT EXISTS (SELECT 1 FROM outbox WHERE kind = 'delete' AND engine = ?1 AND native_id = ?2)`,
		key.Engine, key.NativeID)
	return err
}

// Replace starts a session over because its file was replaced: the events go, the Sink
// is told to drop them, and the file is read again from the start.
func (s *Store) Replace(ctx context.Context, key Key) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := forget(ctx, tx, key, true); err != nil {
			return err
		}
		if err := resetNativeMedia(ctx, tx, key); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			UPDATE sessions SET read_offset = 0, size = 0, mtime = 0, meta = '{}', excluded = 0, source_stamp = X'', source_missing = 0, row_dirty = row_dirty + 1
			WHERE engine = ? AND native_id = ?`, key.Engine, key.NativeID)
		return err
	})
}

// Exclude treats a session in an excluded directory like a replaced one, and keeps
// only enough to skip its file until it changes: the path, the stat, and the directory.
func (s *Store) Exclude(ctx context.Context, key Key, p Progress) error {
	meta, err := json.Marshal(engine.SessionMeta{CWD: p.Meta.CWD})
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := forget(ctx, tx, key, true); err != nil {
			return err
		}
		if err := resetNativeMedia(ctx, tx, key); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO sessions (engine, native_id, path, size, mtime, meta, excluded) VALUES (?1, ?2, ?3, ?4, ?5, ?6, 1)
			ON CONFLICT (engine, native_id) DO UPDATE SET
				path = excluded.path, size = excluded.size, mtime = excluded.mtime, meta = excluded.meta, excluded = 1,
				read_offset = 0, cwd = '', title = '', model = '', effort = '', state = '', started = 0, row_dirty = 0, source_stamp = X'', source_missing = 0`,
			key.Engine, key.NativeID, p.Path, p.Size, nano(p.ModTime), string(meta))
		return err
	})
}

// RecordManaged notes which managed session runs this native session, and its status.
func (s *Store) RecordManaged(ctx context.Context, key Key, managedID, status string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (engine, native_id, managed_id, status, row_dirty) VALUES (?1, ?2, ?3, ?4, 1)
		ON CONFLICT (engine, native_id) DO UPDATE SET managed_id = excluded.managed_id, status = excluded.status, row_dirty = row_dirty + 1
		WHERE sessions.managed_id <> excluded.managed_id OR sessions.status <> excluded.status`,
		key.Engine, key.NativeID, managedID, status)
	return err
}

// SetArchived puts a session away or brings it back and marks the row for upload, so the
// Sink sees the new flag. A session that was never collected cannot be archived here.
func (s *Store) SetArchived(ctx context.Context, key Key, archived bool) error {
	tag, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET archived = ?, row_dirty = row_dirty + 1 WHERE engine = ? AND native_id = ?`,
		archived, key.Engine, key.NativeID)
	if err != nil {
		return err
	}
	n, err := tag.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("no session %s:%s in the local store", key.Engine, key.NativeID)
	}
	return nil
}

// SetOwner marks a session's content as kept by a host, such as "senate", which calls
// it once it has the session's native ID. From then on the Sink gets the session's row
// and no events. What was uploaded before is removed through the outbox, which also
// covers the moments between the CLI starting and the host marking it. An empty owner
// gives the session back.
func (s *Store) SetOwner(ctx context.Context, engineID, nativeID, owner string) error {
	key := Key{engineID, nativeID}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var have string
		err := tx.QueryRowContext(ctx, `SELECT owner FROM sessions WHERE engine = ? AND native_id = ?`, engineID, nativeID).Scan(&have)
		if err == nil && have == owner {
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err = tx.ExecContext(ctx, `
			INSERT INTO sessions (engine, native_id, owner, row_dirty) VALUES (?1, ?2, ?3, 1)
			ON CONFLICT (engine, native_id) DO UPDATE SET owner = excluded.owner, row_dirty = row_dirty + 1`,
			engineID, nativeID, owner); err != nil {
			return err
		}
		if owner != "" {
			return queueDelete(ctx, tx, key)
		}
		return nil
	})
}

const sessionColumns = `engine, native_id, cwd, parent, title, started, updated, model, effort, managed_id, state, status, owner, workspace, workspace_id, archived, coalesce(json_extract(meta, '$.parent_thread_id'), ''), coalesce(json_extract(meta, '$.agent_path'), ''), coalesce(json_extract(meta, '$.project_id'), ''), coalesce(json_extract(meta, '$.project_name'), ''), coalesce(json_extract(meta, '$.project_path'), '')`

type scanner interface{ Scan(...any) error }

func (s *Store) scan(row scanner) (store.Session, error) {
	var out store.Session
	var started, updated int64
	var archived int
	err := row.Scan(&out.Engine, &out.NativeID, &out.CWD, &out.Parent, &out.Title, &started, &updated, &out.Model, &out.Effort, &out.ManagedID, &out.State, &out.Status, &out.Owner, &out.Workspace, &out.WorkspaceID, &archived, &out.ParentThreadID, &out.AgentPath, &out.ProjectID, &out.ProjectName, &out.ProjectPath)
	if err != nil {
		return out, err
	}
	out.Archived = archived != 0
	out.Machine = s.machine
	out.Address = out.Ref.String()
	out.Status = store.NormalizeStatus(out.Status)
	out.Updated = fromNano(updated)
	if started != 0 {
		at := fromNano(started)
		out.Started = &at
	}
	return out, nil
}

// withStatus works out the status of a session that oneagent does not run.
func withStatus(row store.Session) store.Session {
	if row.Status == "" {
		row.Status = store.CollectedStatus(row.State, row.Updated, time.Now())
	}
	if row.Status == store.StatusIncomplete && row.IncompleteReason == "" {
		row.IncompleteReason = store.CollectedReason(row.State, row.Updated, time.Now())
	}
	return row
}

// ListSessions returns the collected sessions, newest first. The machine is ignored:
// everything here is this machine's.
func (s *Store) ListSessions(ctx context.Context, _ string, limit int) ([]store.Session, error) {
	query := `SELECT ` + sessionColumns + ` FROM sessions
		WHERE excluded = 0 AND cwd <> '' AND parent = '' ORDER BY updated DESC`
	args := []any{}
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []store.Session{}
	for rows.Next() {
		row, err := s.scan(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, withStatus(row))
	}
	return sessions, rows.Err()
}

// ListSessionsRefs returns the named collected sessions. A ref with no listed
// session is absent, not an error: the conversation may have been excluded or
// archived since the caller last saw it.
func (s *Store) ListSessionsRefs(ctx context.Context, refs []store.Ref) ([]store.Session, error) {
	sessions := make([]store.Session, 0, len(refs))
	for _, ref := range refs {
		if ref.NativeID == "" {
			continue
		}
		row, err := s.GetSession(ctx, ref)
		if errors.Is(err, ErrSessionNotCollected) {
			continue
		}
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, row)
	}
	return sessions, nil
}

// SearchSessions finds sessions whose title, message text or tool output contains
// the query, newest first. It is a linear scan; the index on (engine, native_id)
// keeps each session's events together.
func (s *Store) SearchSessions(ctx context.Context, opts store.SearchOptions) ([]store.Session, error) {
	query := `SELECT ` + sessionColumns + ` FROM sessions s
		WHERE excluded = 0 AND cwd <> '' AND parent = ''
		AND (? = '' OR engine = ?)
		AND (? = '' OR cwd = ? OR instr(cwd, ?) = 1)
		AND (instr(lower(title), lower(?)) > 0 OR EXISTS (
			SELECT 1 FROM events e WHERE e.engine = s.engine AND e.native_id = s.native_id
			AND (instr(lower(e.text), lower(?)) > 0 OR instr(lower(e.output), lower(?)) > 0)))
		ORDER BY updated DESC`
	prefix := strings.TrimSuffix(opts.CWD, "/") + "/"
	if opts.CWD == "" {
		prefix = ""
	}
	args := []any{opts.Engine, opts.Engine, opts.CWD, opts.CWD, prefix, opts.Query, opts.Query, opts.Query}
	if opts.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, opts.Limit)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []store.Session{}
	for rows.Next() {
		row, err := s.scan(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, withStatus(row))
	}
	return sessions, rows.Err()
}

// GetSession returns one collected session. The ref's machine is ignored.
func (s *Store) GetSession(ctx context.Context, ref store.Ref) (store.Session, error) {
	row, err := s.scan(s.db.QueryRowContext(ctx, `SELECT `+sessionColumns+` FROM sessions
		WHERE excluded = 0 AND cwd <> '' AND engine = ? AND native_id = ?`, ref.Engine, ref.NativeID))
	if errors.Is(err, sql.ErrNoRows) {
		return row, fmt.Errorf("%s:%s: %w", ref.Engine, ref.NativeID, ErrSessionNotCollected)
	}
	return withStatus(row), err
}

const eventColumns = `seq, ts, turn, turn_id, type, text, tool, call_id, kind, command, path, pattern, old_text, new_text, stream_id, input, output, output_bytes, is_error, summary, file_offset, idx, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, usage_id, native_message_id`

func scanEvent(rows *sql.Rows) (seq int64, event store.Event, err error) {
	var ts int64
	var input string
	var model string
	var inTokens, outTokens, cacheRead, cacheWrite int64
	e := &event.Event
	err = rows.Scan(&seq, &ts, &e.Turn, &e.TurnID, &e.Type, &e.Text, &e.Tool, &e.CallID, &e.Kind,
		&e.Command, &e.Path, &e.Pattern, &e.OldText, &e.NewText, &e.StreamID,
		&input, &e.Output, &e.OutputBytes, &e.IsError, &e.Summary, &event.Offset, &event.Index,
		&model, &inTokens, &outTokens, &cacheRead, &cacheWrite, &e.UsageID, &e.NativeMessageID)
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
	rows, err := s.db.QueryContext(ctx, query, args...)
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
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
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

// Delete is a remote delete waiting in the outbox.
type Delete struct {
	ID int64
	Key
}

// Outbox returns the remote deletes to run, oldest first.
func (s *Store) Outbox(ctx context.Context) ([]Delete, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, engine, native_id FROM outbox WHERE kind = 'delete' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Delete
	for rows.Next() {
		var d Delete
		if err = rows.Scan(&d.ID, &d.Engine, &d.NativeID); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Deleted records that the Sink ran a delete. The delete took the session's row and
// events there, so the session starts again as unuploaded: anything uploaded between
// the delete being queued and run is gone too.
func (s *Store) Deleted(ctx context.Context, d Delete) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM outbox WHERE id = ?`, d.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE sessions SET uploaded_seq = 0, row_dirty = row_dirty + 1 WHERE engine = ? AND native_id = ?`, d.Engine, d.NativeID)
		return err
	})
}

// Dirty is a session with something to upload. Gen is the count of row changes the row
// was read at, and Uploaded the last event already sent.
type Dirty struct {
	Key
	Row      store.Session
	Uploaded int64
	Gen      int64
}

// Dirty returns the sessions whose row or events changed since they were uploaded. The
// row's status is the managed status only.
func (s *Store) Dirty(ctx context.Context) ([]Dirty, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+sessionColumns+`, uploaded_seq, row_dirty FROM sessions
		WHERE row_dirty > 0 AND excluded = 0 AND cwd <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Dirty
	for rows.Next() {
		var d Dirty
		var started, updated int64
		var archived int
		r := &d.Row
		if err = rows.Scan(&r.Engine, &r.NativeID, &r.CWD, &r.Parent, &r.Title, &started, &updated, &r.Model, &r.Effort, &r.ManagedID, &r.State, &r.Status, &r.Owner, &r.Workspace, &r.WorkspaceID, &archived, &r.ParentThreadID, &r.AgentPath, &r.ProjectID, &r.ProjectName, &r.ProjectPath, &d.Uploaded, &d.Gen); err != nil {
			return nil, err
		}
		r.Archived = archived != 0
		r.Machine, r.Address, r.Updated = s.machine, r.Ref.String(), fromNano(updated)
		r.Status = store.NormalizeStatus(r.Status)
		if started != 0 {
			at := fromNano(started)
			r.Started = &at
		}
		d.Key = Key{r.Engine, r.NativeID}
		out = append(out, d)
	}
	return out, rows.Err()
}

// EventsAfter returns up to limit events of a session after an event sequence number,
// and the last one's number.
func (s *Store) EventsAfter(ctx context.Context, key Key, after int64, limit int) ([]store.Event, int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+eventColumns+` FROM events
		WHERE engine = ? AND native_id = ? AND seq > ? ORDER BY seq LIMIT ?`, key.Engine, key.NativeID, after, limit)
	if err != nil {
		return nil, after, err
	}
	defer rows.Close()
	var events []store.Event
	last := after
	for rows.Next() {
		seq, event, err := scanEvent(rows)
		if err != nil {
			return nil, after, err
		}
		events = append(events, event)
		last = seq
	}
	return events, last, rows.Err()
}

// Uploaded records that events up to seq reached the Sink. With clean it also says the
// row did, and clears its changes unless more arrived since it was read.
func (s *Store) Uploaded(ctx context.Context, d Dirty, seq int64, clean bool) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE sessions SET uploaded_seq = max(uploaded_seq, ?3),
			row_dirty = CASE WHEN ?4 AND row_dirty = ?5 THEN 0 ELSE row_dirty END
		WHERE engine = ?1 AND native_id = ?2`, d.Engine, d.NativeID, seq, clean, d.Gen)
	return err
}

const infoKey = "info"

// MachineInfo returns the most recent local inventory, including after upload.
func (s *Store) MachineInfo(ctx context.Context) (store.MachineInfo, bool, error) {
	var info store.MachineInfo
	var data []byte
	err := s.db.QueryRowContext(ctx, `SELECT value FROM machine WHERE key = ?`, infoKey).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return info, false, nil
	}
	if err != nil {
		return info, false, err
	}
	err = json.Unmarshal(data, &info)
	return info, err == nil, err
}

// SetInfo records what this machine reports about itself, and marks it for upload when
// it differs from the last report.
func (s *Store) SetInfo(ctx context.Context, info store.MachineInfo) error {
	info.Updated = time.Time{}
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO machine (key, value, dirty) VALUES (?1, ?2, 1)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, dirty = 1 WHERE machine.value <> excluded.value`, infoKey, string(data))
	return err
}

// PendingInfo returns the machine report if it has not been uploaded. The text is what
// InfoUploaded takes back.
func (s *Store) PendingInfo(ctx context.Context) (info store.MachineInfo, text string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT value FROM machine WHERE key = ? AND dirty = 1`, infoKey).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return info, "", nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(text), &info)
	}
	return info, text, err
}

// InfoUploaded records that the report PendingInfo gave reached the Sink.
func (s *Store) InfoUploaded(ctx context.Context, text string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE machine SET dirty = 0 WHERE key = ? AND value = ?`, infoKey, text)
	return err
}

// Usage aggregates usage-event tokens by hour. The grouping and sums run in SQL;
// pricing happens in the caller, the way read-time cost lookup does. Hours are
// UTC because rates can change by time of day; the caller groups them into the
// local days, weeks and months a report shows.
//
// A row's project is the session's named workspace, the same name the desktop
// groups sessions by; a session outside every registered workspace has none.
//
// A call a resumed or forked session copied into another file is stored twice
// with the same usage id. Only the first copy counts, so the cost is that of the
// calls actually made.
func (s *Store) Usage(ctx context.Context, opts store.UsageOptions) ([]store.UsageRow, error) {
	// Calls over the long-context threshold are grouped apart from the rest of
	// the hour so the caller can price them at the tier rate. OpenAI's
	// threshold is exclusive of 272000; xAI's includes 200000. The model test
	// matches the ids pricing resolves to grok-4.5, 4.6, 4.7, and build-fast.
	query := `SELECT e.ts / 3600000000000, e.engine, e.model,
		((lower(e.model) LIKE '%grok-4.%' AND (e.input_tokens + e.cache_read_tokens + e.cache_write_tokens) >= 200000)
		 OR (e.input_tokens + e.cache_read_tokens + e.cache_write_tokens) > 272000),
		coalesce(s.workspace, ''),
		count(*), sum(e.input_tokens), sum(e.output_tokens),
		sum(e.cache_read_tokens), sum(e.cache_write_tokens)
		FROM events e
		LEFT JOIN sessions s ON s.engine = e.engine AND s.native_id = e.native_id
		WHERE (e.input_tokens > 0 OR e.output_tokens > 0 OR e.cache_read_tokens > 0 OR e.cache_write_tokens > 0)
		AND (e.usage_id = '' OR e.seq = (SELECT min(d.seq) FROM events d
			WHERE d.engine = e.engine AND d.usage_id = e.usage_id AND d.usage_id <> ''))`
	var args []any
	if !opts.From.IsZero() {
		query += ` AND e.ts >= ?`
		args = append(args, nano(opts.From))
	}
	if !opts.To.IsZero() {
		query += ` AND e.ts < ?`
		args = append(args, nano(opts.To))
	}
	if opts.Engine != "" {
		query += ` AND e.engine = ?`
		args = append(args, opts.Engine)
	}
	if opts.Session != "" {
		args = append(args, opts.Session)
		if opts.Children {
			query += ` AND (e.native_id = ? OR e.native_id IN (SELECT c.native_id FROM sessions c
				WHERE c.engine = e.engine AND c.parent = ?))`
			args = append(args, opts.Session)
		} else {
			query += ` AND e.native_id = ?`
		}
	}
	query += ` GROUP BY 1, e.engine, e.model, 4, 5 ORDER BY 1`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.UsageRow
	for rows.Next() {
		var r store.UsageRow
		var hour int64
		if err = rows.Scan(&hour, &r.Engine, &r.Model, &r.LongContext, &r.Project, &r.Calls, &r.Input, &r.Output, &r.CacheRead, &r.CacheWrite); err != nil {
			return nil, err
		}
		r.Time = time.Unix(hour*3600, 0).UTC()
		if r.Model == "" {
			r.Model = "unknown"
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
