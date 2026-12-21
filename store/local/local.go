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
	"errors"
	"fmt"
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
	client_message_revision INTEGER NOT NULL DEFAULT 0,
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
	client_message_id TEXT NOT NULL DEFAULT '',
	UNIQUE (engine, native_id, file_offset, idx)
);
CREATE INDEX IF NOT EXISTS events_session ON events (engine, native_id, seq);
CREATE TABLE IF NOT EXISTS outbox (
	id        INTEGER PRIMARY KEY AUTOINCREMENT,
	kind      TEXT NOT NULL,
	engine    TEXT NOT NULL,
	native_id TEXT NOT NULL,
	source_generation INTEGER NOT NULL DEFAULT 0,
	owner_only INTEGER NOT NULL DEFAULT 0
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
	readDB  *sql.DB
	machine string
	dir     string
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
	// One writer connection per process. Writers wait in database/sql's
	// context-aware queue instead of racing each other for SQLite's writer
	// lock and surfacing SQLITE_BUSY. The busy timeout still covers another
	// process holding the same database.
	db.SetMaxOpenConns(1)
	if err = execSchema(db, schema+desktopSchema+conversationSchema+conversationMediaSchema+workerArchiveSchema+completionSchema+clientCacheSchema+turnResultSchema+sendReceiptSchema+workspaceOverrideSchema+reclaimCheckSchema); err != nil {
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
		{"custom_title", "TEXT NOT NULL DEFAULT ''"},
		{"managed_title", "TEXT NOT NULL DEFAULT ''"},
		{"managed_reason", "TEXT NOT NULL DEFAULT ''"},
		{"source_stamp", "BLOB NOT NULL DEFAULT X''"},
		{"source_missing", "INTEGER NOT NULL DEFAULT 0"},
		{"source_generation", "INTEGER NOT NULL DEFAULT 0"},
		{"client_message_revision", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err = ensureColumn(db, "sessions", column[0], column[1]); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("open local store %s: %w", path, err)
		}
	}
	if err = ensureColumn(db, "outbox", "source_generation", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	if err = migrateOutboxOwnerOnly(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	if err = ensureColumn(db, "conversation_native", "source_generation", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	if err = ensureColumn(db, "conversation_native", "root_created", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	if err = ensureColumn(db, "result_blobs", "validated", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	if err = ensureColumn(db, "result_assets", "source", "TEXT NOT NULL DEFAULT ''"); err != nil {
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
		{"client_message_id", "TEXT NOT NULL DEFAULT ''"},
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
	// Give readers their own pool. In WAL mode they can read committed rows
	// while a writer holds SQLite's lock, but they cannot use a connection
	// drawn from a pool full of writers waiting for that lock.
	readQuery := url.Values{"mode": {"ro"}, "_pragma": {"busy_timeout(10000)"}}
	readDB, err := sql.Open("sqlite", "file:"+path+"?"+readQuery.Encode())
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	readDB.SetMaxOpenConns(8)
	st := &Store{db: db, readDB: readDB, machine: machine, dir: dir}
	if err = st.migrateLegacyOutboxDeletes(context.Background()); err != nil {
		_ = readDB.Close()
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	if err = st.backfillLegacyAssetSources(context.Background()); err != nil {
		_ = readDB.Close()
		_ = db.Close()
		return nil, fmt.Errorf("open local store %s: %w", path, err)
	}
	return st, nil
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

func migrateOutboxOwnerOnly(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.Query(`PRAGMA table_info(outbox)`)
	if err != nil {
		return err
	}
	hasOwnerOnly := false
	for rows.Next() {
		var cid, notNull, primary int
		var name, kind string
		var dflt sql.NullString
		if err = rows.Scan(&cid, &name, &kind, &notNull, &dflt, &primary); err != nil {
			_ = rows.Close()
			return err
		}
		if name == "owner_only" {
			hasOwnerOnly = true
		}
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if !hasOwnerOnly {
		if _, err = tx.Exec(`ALTER TABLE outbox ADD COLUMN owner_only INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	var migrated bool
	if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM result_outbox WHERE session='' AND turn_id='' AND kind='outbox-owner-only-v2')`).Scan(&migrated); err != nil {
		return err
	}
	if hasOwnerOnly && migrated {
		return tx.Commit()
	}
	// Older test fixtures may predate sessions.owner/excluded/cwd/read_offset/
	// source_generation/uploaded_seq; only backfill owner_only when sessions
	// carries those columns.
	sRows, err := tx.Query(`PRAGMA table_info(sessions)`)
	if err != nil {
		return err
	}
	sessCols := map[string]bool{}
	for sRows.Next() {
		var cid, notNull, primary int
		var name, kind string
		var dflt sql.NullString
		if err = sRows.Scan(&cid, &name, &kind, &notNull, &dflt, &primary); err != nil {
			_ = sRows.Close()
			return err
		}
		sessCols[name] = true
	}
	if err = sRows.Err(); err != nil {
		_ = sRows.Close()
		return err
	}
	_ = sRows.Close()
	if sessCols["owner"] && sessCols["excluded"] && sessCols["cwd"] && sessCols["read_offset"] && sessCols["source_generation"] && sessCols["uploaded_seq"] {
		// 1. Mark legacy pre-upgrade pure owner-takeover deletes while leaving
		// explicit Replace (even if already re-collected before sync) and
		// Exclude deletes as owner_only = 0:
		// - Pre-branch DBs (commit 69f3b63 and earlier) lack outbox.source_generation
		//   (so outbox.source_generation = 0), and SetOwner never incremented
		//   sessions.source_generation while Replace always incremented it (>= 1)
		//   and deleted all events. Thus for outbox.source_generation = 0, a row
		//   is pure SetOwner iff sessions.source_generation = 0 or uploaded events
		//   at seq <= uploaded_seq still exist.
		// - Intermediate DBs with outbox.source_generation > 0: outbox.gen = 1
		//   and sessions.gen = 1 cannot have run both SetOwner and Replace; or
		//   uploaded events at seq <= uploaded_seq prove Replace did not run.
		if _, err = tx.Exec(`UPDATE outbox SET owner_only = 1
			WHERE kind = 'delete' AND owner_only = 0 AND EXISTS (
				SELECT 1 FROM sessions s
				WHERE s.engine = outbox.engine AND s.native_id = outbox.native_id
				  AND s.owner <> '' AND s.excluded = 0
				  AND (
					  (outbox.source_generation = 0 AND s.source_generation = 0)
					  OR (outbox.source_generation = 1 AND s.source_generation = 1)
					  OR (s.uploaded_seq > 0 AND EXISTS (
						  SELECT 1 FROM events e
						  WHERE e.engine = s.engine AND e.native_id = s.native_id AND e.seq <= s.uploaded_seq
					  ))
				  )
			)`); err != nil {
			return err
		}
		// 2. Drop leftover pure owner-takeover deletes where SetOwner("")
		// already ran before upgrade:
		// - Pre-branch DBs (outbox.source_generation = 0): Replace always bumped
		//   sessions.source_generation >= 1 and deleted uploaded events, so
		//   sessions.source_generation = 0 (or surviving seq <= uploaded_seq)
		//   exact-identifies a released SetOwner delete without touching Replace.
		// - Intermediate pre-owner_only DBs (outbox.source_generation > 0 and
		//   strictly less than sessions.source_generation while owner = ''):
		//   fail safe against wiping gateway-only history when collected events
		//   or placeholder state remain.
		if _, err = tx.Exec(`DELETE FROM outbox
			WHERE kind = 'delete' AND owner_only = 0 AND EXISTS (
				SELECT 1 FROM sessions s
				WHERE s.engine = outbox.engine AND s.native_id = outbox.native_id
				  AND s.owner = '' AND s.excluded = 0
				  AND (
					  (outbox.source_generation = 0 AND (
						  s.source_generation = 0
						  OR (s.uploaded_seq > 0 AND EXISTS (
							  SELECT 1 FROM events e
							  WHERE e.engine = s.engine AND e.native_id = s.native_id AND e.seq <= s.uploaded_seq
						  ))
					  ))
					  OR (outbox.source_generation > 0 AND outbox.source_generation < s.source_generation
						  AND (s.cwd = '' OR s.read_offset > 0 OR EXISTS (
							  SELECT 1 FROM events e WHERE e.engine = s.engine AND e.native_id = s.native_id
						  ))
					  )
				  )
			)`); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(`INSERT INTO result_outbox(session, turn_id, kind, revision) VALUES('', '', 'outbox-owner-only-v2', 1)
		ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	return tx.Commit()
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
func (s *Store) Close() {
	_ = s.readDB.Close()
	_ = s.db.Close()
}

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

type MessageLink struct {
	Offset          int64
	Index           int
	ClientMessageID string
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
	Updated      time.Time
	Events       []store.Event
	MessageLinks []MessageLink
	// Complete says the file was read to its end as it was at Size and ModTime. Until
	// then a restart carries on from Offset.
	Complete bool
	Size     int64
	ModTime  time.Time
	Stamp    []byte
}

type scanner interface{ Scan(...any) error }
