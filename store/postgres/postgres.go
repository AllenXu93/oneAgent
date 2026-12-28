// Package postgres is the database that all machines share when no host provides
// its own backend.
package postgres

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// maxText leaves room for engine.Trim, which keeps up to 64 KiB of a message and
	// adds a marker.
	maxText = 128 << 10
	// commandTTL keeps a machine that comes back online from running old commands.
	commandTTL = "5 minutes"
)

// The lock lets several machines start at once: concurrent CREATE IF NOT EXISTS can
// fail on Postgres's catalog constraints.
const schema = `
SELECT pg_advisory_xact_lock(7501000);
CREATE TABLE IF NOT EXISTS handoff_documents (kind text NOT NULL, id text NOT NULL, body bytea NOT NULL, PRIMARY KEY(kind,id));
CREATE TABLE IF NOT EXISTS machines (
	machine   text PRIMARY KEY,
	last_seen timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS sessions (
	machine    text NOT NULL,
	engine     text NOT NULL,
	native_id  text NOT NULL,
	cwd        text NOT NULL,
	workspace  text NOT NULL DEFAULT '',
	workspace_id text NOT NULL DEFAULT '',
	title      text NOT NULL DEFAULT '',
	started_at timestamptz,
	updated_at timestamptz NOT NULL,
	managed_id text,
	status     text,
	PRIMARY KEY (machine, engine, native_id)
);
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS activity_at timestamptz;
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS custom_title text NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS incomplete_reason text NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS transcript_indexed boolean NOT NULL DEFAULT false;
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS state text NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS model text NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS effort text NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS owner text NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS workspace text NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS workspace_id text NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS archived boolean NOT NULL DEFAULT false;
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS parent text NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS parent_thread_id text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS sessions_children ON sessions (machine, engine, parent_thread_id, updated_at DESC) WHERE parent_thread_id <> '';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS agent_path text NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS project_id text NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS project_name text NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS is_worktree boolean NOT NULL DEFAULT false;
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS project_path text NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS events (
	id          bigserial PRIMARY KEY,
	machine     text NOT NULL,
	engine      text NOT NULL,
	native_id   text NOT NULL,
	file_offset bigint NOT NULL,
	idx         int NOT NULL,
	ts          timestamptz,
	type        text NOT NULL,
	body        text NOT NULL DEFAULT '',
	tool        text NOT NULL DEFAULT '',
	call_id     text NOT NULL DEFAULT '',
	input       text NOT NULL DEFAULT '',
	output      text NOT NULL DEFAULT '',
	source_generation bigint NOT NULL DEFAULT 0,
	UNIQUE (machine, engine, native_id, file_offset, idx)
);
ALTER TABLE events ADD COLUMN IF NOT EXISTS transcript_position int NOT NULL DEFAULT 0;
ALTER TABLE events ADD COLUMN IF NOT EXISTS transcript_turn_order int NOT NULL DEFAULT 0;
ALTER TABLE events ADD COLUMN IF NOT EXISTS transcript_turn_started timestamptz;
ALTER TABLE events ADD COLUMN IF NOT EXISTS transcript_turn_id text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS events_transcript_position ON events(machine,engine,native_id,transcript_position);
ALTER TABLE events ADD COLUMN IF NOT EXISTS output_bytes int NOT NULL DEFAULT 0;
ALTER TABLE events ADD COLUMN IF NOT EXISTS is_error boolean NOT NULL DEFAULT false;
ALTER TABLE events ADD COLUMN IF NOT EXISTS summary text NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN IF NOT EXISTS model text NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN IF NOT EXISTS input_tokens bigint NOT NULL DEFAULT 0;
ALTER TABLE events ADD COLUMN IF NOT EXISTS output_tokens bigint NOT NULL DEFAULT 0;
ALTER TABLE events ADD COLUMN IF NOT EXISTS cache_read_tokens bigint NOT NULL DEFAULT 0;
ALTER TABLE events ADD COLUMN IF NOT EXISTS cache_write_tokens bigint NOT NULL DEFAULT 0;
ALTER TABLE events ADD COLUMN IF NOT EXISTS usage_id text NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN IF NOT EXISTS turn int NOT NULL DEFAULT 0;
ALTER TABLE events ADD COLUMN IF NOT EXISTS turn_id text NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN IF NOT EXISTS kind text NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN IF NOT EXISTS command text NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN IF NOT EXISTS path text NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN IF NOT EXISTS pattern text NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN IF NOT EXISTS old_text text NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN IF NOT EXISTS new_text text NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN IF NOT EXISTS stream_id text NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN IF NOT EXISTS native_message_id text NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN IF NOT EXISTS parts jsonb NOT NULL DEFAULT 'null';
CREATE INDEX IF NOT EXISTS events_session_part ON events (machine,engine,native_id,id) WHERE parts <> 'null'::jsonb;
CREATE INDEX IF NOT EXISTS events_session ON events (machine, engine, native_id, id);
CREATE INDEX IF NOT EXISTS events_activity ON events (machine, engine, native_id, ts DESC) WHERE ts IS NOT NULL;
CREATE INDEX IF NOT EXISTS events_usage ON events (machine, engine, usage_id) WHERE usage_id <> '';
-- The usage report scans the priced rows of a time window and groups them;
-- covering the grouped columns keeps that scan off the full event table.
CREATE INDEX IF NOT EXISTS events_usage_cover ON events
	(ts, machine, engine, model, usage_id)
	INCLUDE (input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, id)
	WHERE input_tokens > 0 OR output_tokens > 0 OR cache_read_tokens > 0 OR cache_write_tokens > 0;
CREATE TABLE IF NOT EXISTS machine_info (
	machine    text PRIMARY KEY,
	info       jsonb NOT NULL,
	updated_at timestamptz NOT NULL DEFAULT now()
);
-- A workspace on the server has an ID of its own: several machines' workspaces
-- can be merged under it without changing what their registries call them.
CREATE TABLE IF NOT EXISTS workspaces (
	id         text PRIMARY KEY,
	name       text NOT NULL DEFAULT '',
	repo       text NOT NULL DEFAULT '',
	updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS workspace_members (
	machine      text NOT NULL,
	key          text NOT NULL,
	workspace_id text NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
	name         text NOT NULL DEFAULT '',
	path         text NOT NULL DEFAULT '',
	paths        jsonb NOT NULL DEFAULT '[]'::jsonb,
	updated_at   timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (machine, key)
);
CREATE TABLE IF NOT EXISTS workspace_mappings (
	machine text NOT NULL,
	key text NOT NULL,
	workspace_id text NOT NULL REFERENCES workspaces(id),
	PRIMARY KEY (machine, key),
	FOREIGN KEY (machine, key) REFERENCES workspace_members(machine, key) ON DELETE CASCADE
);
ALTER TABLE workspace_members ADD COLUMN IF NOT EXISTS paths jsonb NOT NULL DEFAULT '[]'::jsonb;
-- Every machine naming the same key reuses one server workspace; the lookup on
-- upload is what makes sessions group after a merge.
CREATE INDEX IF NOT EXISTS workspace_members_key ON workspace_members (key);
CREATE TABLE IF NOT EXISTS commands (
	id          bigserial PRIMARY KEY,
	machine     text NOT NULL,
	payload     jsonb NOT NULL,
	created_at  timestamptz NOT NULL DEFAULT now(),
	claimed_at  timestamptz,
	finished_at timestamptz,
	output      text NOT NULL DEFAULT '',
	error       text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS commands_pending ON commands (machine, id) WHERE claimed_at IS NULL;
-- Read marks belong to a session, not a device: every device signed in to this
-- gateway shows the same dot. A personal gateway has one reader.
CREATE TABLE IF NOT EXISTS session_flags (
	ref TEXT PRIMARY KEY, pinned BOOLEAN NOT NULL, pinned_at BIGINT NOT NULL,
	followed BOOLEAN NOT NULL, followed_at BIGINT NOT NULL
);
CREATE TABLE IF NOT EXISTS session_reads (
	machine   text NOT NULL,
	engine    text NOT NULL,
	native_id text NOT NULL,
	read_at   timestamptz NOT NULL,
	PRIMARY KEY (machine, engine, native_id)
);
`

// Store is a connection pool. It reconnects by itself after a network failure.
type Store struct {
	pool                  *pgxpool.Pool
	hasLegacyPrunedPending bool
}

// Open connects and creates any missing tables.
func Open(ctx context.Context, url string) (*Store, error) {
	if url == "" {
		return nil, errors.New("no database configured: set [database] url in config.toml or ONEAGENT_DATABASE_URL")
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	// Dates are grouped in the reporting machine's zone, the same way the local
	// store groups them, so a day's cost does not shift by the server's zone.
	if cfg.ConnConfig.RuntimeParams["timezone"] == "" && cfg.ConnConfig.RuntimeParams["TimeZone"] == "" {
		cfg.ConnConfig.RuntimeParams["timezone"] = localZone()
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if _, err = pool.Exec(ctx, schema+completionSchema+turnResultSchema+scheduleSchema+shareSchema+streamSchema); err != nil {
		pool.Close()
		return nil, err
	}
	var hasLegacyPrunedPending bool
	if err = pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_attribute
		WHERE attrelid = 'turn_image_pruned'::regclass
		  AND attname = 'pending_digest'
		  AND NOT attisdropped
	)`).Scan(&hasLegacyPrunedPending); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool, hasLegacyPrunedPending: hasLegacyPrunedPending}, nil
}

// Close releases the connections.
func (s *Store) Close() { s.pool.Close() }

// Postgres text rejects NUL and invalid UTF-8, and agent output can hold both.
func clean(text string) string {
	text = strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", ""), "�")
	if len(text) > maxText {
		text = strings.ToValidUTF8(text[:maxText], "") + "\n[truncated]"
	}
	return text
}

func nullTime(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	return &at
}

func itoa(n int) string {
	return string(rune('0' + n))
}

// localZone names this machine's time zone the way Postgres spells it. Go calls
// the system zone "Local" unless TZ says otherwise, so the name comes from TZ or
// from the zoneinfo link the system keeps. A name Postgres would reject (a POSIX
// TZ string such as "CST-8") is skipped: a bad parameter fails every connection.
func localZone() string {
	name := os.Getenv("TZ")
	if !strings.Contains(name, "/") {
		name = ""
		if target, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
			if i := strings.LastIndex(target, "/zoneinfo/"); i >= 0 {
				name = target[i+len("/zoneinfo/"):]
			}
		}
	}
	name = strings.TrimPrefix(strings.TrimPrefix(name, "posix/"), "right/")
	if name == "" || name == "Local" {
		return "UTC"
	}
	return name
}
