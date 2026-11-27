// Package postgres is the database that all machines share when no host provides
// its own backend.
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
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
	UNIQUE (machine, engine, native_id, file_offset, idx)
);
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
	pool *pgxpool.Pool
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
	return &Store{pool: pool}, nil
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

// WriteBatch stores a session's metadata and new events in one transaction, so the
// caller can advance its offset only after a commit. A retry after a lost
// acknowledgement changes nothing, because events are keyed by file position.
func (s *Store) WriteBatch(ctx context.Context, row store.Session, events []store.Event) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	_, err = tx.Exec(ctx, `
		INSERT INTO sessions (machine, engine, native_id, cwd, parent, title, started_at, updated_at, state, model, effort, managed_id, status, owner, workspace, workspace_id, archived, parent_thread_id, agent_path, project_id, project_name, project_path)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, NULLIF($12::text, ''), NULLIF($13::text, ''), $14, $15, $16, $17, $18, $19, $20, $21, $22)
		ON CONFLICT (machine, engine, native_id) DO UPDATE SET
			cwd = EXCLUDED.cwd,
			parent = EXCLUDED.parent,
			parent_thread_id = EXCLUDED.parent_thread_id,
			agent_path = EXCLUDED.agent_path,
			project_id = EXCLUDED.project_id,
			project_name = EXCLUDED.project_name,
			project_path = EXCLUDED.project_path,
			workspace = EXCLUDED.workspace,
			workspace_id = EXCLUDED.workspace_id,
			archived = EXCLUDED.archived,
			state = EXCLUDED.state,
			model = EXCLUDED.model,
			effort = EXCLUDED.effort,
			managed_id = EXCLUDED.managed_id,
			status = EXCLUDED.status,
			owner = EXCLUDED.owner,
			title = CASE WHEN sessions.title = '' THEN EXCLUDED.title ELSE sessions.title END,
			started_at = COALESCE(sessions.started_at, EXCLUDED.started_at),
			updated_at = GREATEST(sessions.updated_at, EXCLUDED.updated_at)`,
		row.Machine, row.Engine, row.NativeID, clean(row.CWD), clean(row.Parent), clean(row.Title), row.Started, row.Updated, row.State,
		clean(row.Model), clean(row.Effort), row.ManagedID, row.Status, clean(row.Owner), clean(row.Workspace), clean(row.WorkspaceID), row.Archived, clean(row.ParentThreadID), clean(row.AgentPath), clean(row.ProjectID), clean(row.ProjectName), clean(row.ProjectPath))
	if err != nil {
		return err
	}
	if err = syncWorkspace(ctx, tx, row.Machine, row.WorkspaceID, row.Workspace, row.CWD, nil); err != nil {
		return err
	}
	batch := &pgx.Batch{}
	for _, event := range events {
		e := event.Event
		usage := []any{"", int64(0), int64(0), int64(0), int64(0)}
		if e.Usage != nil {
			usage = []any{e.Usage.Model, e.Usage.Input, e.Usage.Output, e.Usage.CacheRead, e.Usage.CacheWrite}
		}
		batch.Queue(`
			INSERT INTO events (machine, engine, native_id, file_offset, idx, ts, turn, turn_id, type, body, tool, call_id, kind, command, path, pattern, old_text, new_text, stream_id, input, output, output_bytes, is_error, summary, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, usage_id, native_message_id, parts)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, COALESCE($32::jsonb, 'null'::jsonb))
			ON CONFLICT (machine, engine, native_id, file_offset, idx) DO UPDATE
			SET parts=EXCLUDED.parts WHERE EXCLUDED.parts <> 'null'::jsonb AND events.parts IS DISTINCT FROM EXCLUDED.parts`,
			append(append([]any{
				row.Machine, row.Engine, row.NativeID, event.Offset, event.Index, nullTime(e.Time), e.Turn, clean(e.TurnID), e.Type,
				clean(e.Text), clean(e.Tool), clean(e.CallID), clean(e.Kind), clean(e.Command), clean(e.Path), clean(e.Pattern),
				clean(e.OldText), clean(e.NewText), clean(e.StreamID), clean(string(e.Input)), clean(e.Output), e.OutputBytes, e.IsError, clean(e.Summary),
			}, append(usage, e.UsageID)...), clean(e.NativeMessageID), e.Parts)...)
	}
	if batch.Len() > 0 {
		if err = tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
	}
	kind := "transcript"
	for _, event := range events {
		if len(event.Event.Parts) > 0 {
			kind = "revision"
			break
		}
	}
	if _, err = tx.Exec(ctx, notifyStream, kind, row.Ref.String()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeleteSession removes a session and its events. The session was excluded, or its
// file was replaced.
func (s *Store) DeleteSession(ctx context.Context, ref store.Ref) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, table := range []string{"events", "turn_images", "turn_result_summaries", "sessions"} {
		if _, err = tx.Exec(ctx, "DELETE FROM "+table+" WHERE machine = $1 AND engine = $2 AND native_id = $3", ref.Machine, ref.Engine, ref.NativeID); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, notifyStream, "transcript", ref.String()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// WriteMachine stores what a machine reports about itself.
func (s *Store) WriteMachine(ctx context.Context, machine string, info store.MachineInfo) error {
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, `
		INSERT INTO machine_info (machine, info) VALUES ($1, $2::jsonb)
		ON CONFLICT (machine) DO UPDATE SET info = EXCLUDED.info, updated_at = now()`, machine, string(data)); err != nil {
		return err
	}
	// The report names the registry even for a workspace with no session yet, so
	// the app can merge it before anything runs there.
	for _, w := range info.Workspaces {
		if err = syncWorkspace(ctx, tx, machine, w.Key, w.Name, w.Path, w.Paths); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// syncWorkspace records one machine workspace in its server workspace. The
// server ID is stable per key, but a key already merged into another workspace
// keeps that one, so a repeat report does not split it apart again.
func syncWorkspace(ctx context.Context, tx pgx.Tx, machine, key, name, path string, paths []string) error {
	if machine == "" || key == "" {
		return nil
	}
	id := ""
	err := tx.QueryRow(ctx, `SELECT workspace_id FROM workspace_members WHERE key = $1 LIMIT 1`, key).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		id, err = store.WorkspaceIDFor(key), nil
	}
	if err != nil {
		return err
	}
	if name == "" {
		name = key
	}
	if _, err = tx.Exec(ctx, `
		INSERT INTO workspaces (id, name, repo) VALUES ($1, $2, $3)
		ON CONFLICT (id) DO NOTHING`, id, clean(name), store.WorkspaceRepo(key)); err != nil {
		return err
	}
	pathsJSON := "[]"
	if len(paths) > 0 {
		cleaned := make([]string, 0, len(paths))
		for _, p := range paths {
			if cp := clean(p); cp != "" {
				cleaned = append(cleaned, cp)
			}
		}
		if encoded, err := json.Marshal(cleaned); err == nil {
			pathsJSON = string(encoded)
		}
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO workspace_members (machine, key, workspace_id, name, path, paths)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb)
		ON CONFLICT (machine, key) DO UPDATE SET
			workspace_id = EXCLUDED.workspace_id,
			name = CASE WHEN EXCLUDED.name = '' THEN workspace_members.name ELSE EXCLUDED.name END,
			path = CASE WHEN EXCLUDED.path = '' THEN workspace_members.path ELSE EXCLUDED.path END,
			paths = CASE WHEN jsonb_array_length(EXCLUDED.paths) = 0 THEN workspace_members.paths ELSE EXCLUDED.paths END,
			updated_at = now()`, machine, key, id, clean(name), clean(path), pathsJSON)
	return err
}

func (s *Store) WorkspaceGroups(ctx context.Context) ([]store.WorkspaceGroup, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT w.id, w.name, w.repo, m.machine, m.key, m.name, m.path, m.paths
		FROM workspaces w
		LEFT JOIN workspace_members m ON m.workspace_id = w.id
		ORDER BY w.name, w.id, m.machine, m.key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.WorkspaceGroup{}
	index := map[string]int{}
	for rows.Next() {
		var id, name, repo string
		var machine, key, memberName, memberPath *string
		var memberPaths []byte
		if err = rows.Scan(&id, &name, &repo, &machine, &key, &memberName, &memberPath, &memberPaths); err != nil {
			return nil, err
		}
		i, ok := index[id]
		if !ok {
			i = len(out)
			index[id] = i
			out = append(out, store.WorkspaceGroup{ID: id, Name: name, Repo: repo, Members: []store.WorkspaceRef{}})
		}
		if machine != nil && key != nil {
			var parsedPaths []string
			if len(memberPaths) > 0 {
				_ = json.Unmarshal(memberPaths, &parsedPaths)
			}
			out[i].Members = append(out[i].Members, store.WorkspaceRef{
				Machine: *machine, Key: *key, Name: deref(memberName), Path: deref(memberPath), Paths: parsedPaths,
			})
		}
	}
	return out, rows.Err()
}

func (s *Store) MergeWorkspaces(ctx context.Context, ids []string, name string) (store.WorkspaceGroup, error) {
	ids = distinctIDs(ids)
	if len(ids) < 2 {
		return store.WorkspaceGroup{}, errors.New("merge needs at least two workspaces")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return store.WorkspaceGroup{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	parent := map[string]string{}
	rows, err := tx.Query(ctx, `SELECT id, name, repo FROM workspaces WHERE id = ANY($1)`, ids)
	if err != nil {
		return store.WorkspaceGroup{}, err
	}
	for rows.Next() {
		var id, name, repo string
		if err = rows.Scan(&id, &name, &repo); err != nil {
			rows.Close()
			return store.WorkspaceGroup{}, err
		}
		parent[id] = repo
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return store.WorkspaceGroup{}, err
	}
	target := ids[0]
	targetRepo, ok := parent[target]
	if !ok {
		return store.WorkspaceGroup{}, fmt.Errorf("workspace %s not found", target)
	}
	for _, id := range ids[1:] {
		repo, ok := parent[id]
		if !ok {
			return store.WorkspaceGroup{}, fmt.Errorf("workspace %s not found", id)
		}
		if repo != targetRepo {
			return store.WorkspaceGroup{}, fmt.Errorf("workspace %s has git address %q, %s has %q", id, repo, target, targetRepo)
		}
	}
	if _, err = tx.Exec(ctx, `
		UPDATE workspace_members SET workspace_id = $1, updated_at = now()
		WHERE workspace_id = ANY($2)`, target, ids[1:]); err != nil {
		return store.WorkspaceGroup{}, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM workspaces WHERE id = ANY($1)`, ids[1:]); err != nil {
		return store.WorkspaceGroup{}, err
	}
	if name != "" {
		if _, err = tx.Exec(ctx, `UPDATE workspaces SET name = $2, updated_at = now() WHERE id = $1`, target, clean(name)); err != nil {
			return store.WorkspaceGroup{}, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return store.WorkspaceGroup{}, err
	}
	return s.readWorkspaceGroup(ctx, target)
}

func (s *Store) readWorkspaceGroup(ctx context.Context, id string) (store.WorkspaceGroup, error) {
	var g store.WorkspaceGroup
	if err := s.pool.QueryRow(ctx, `SELECT id, name, repo FROM workspaces WHERE id = $1`, id).Scan(&g.ID, &g.Name, &g.Repo); err != nil {
		return g, err
	}
	rows, err := s.pool.Query(ctx, `SELECT machine, key, name, path, paths FROM workspace_members WHERE workspace_id = $1 ORDER BY machine, key`, id)
	if err != nil {
		return g, err
	}
	defer rows.Close()
	g.Members = []store.WorkspaceRef{}
	for rows.Next() {
		var member store.WorkspaceRef
		var memberPaths []byte
		if err = rows.Scan(&member.Machine, &member.Key, &member.Name, &member.Path, &memberPaths); err != nil {
			return g, err
		}
		if len(memberPaths) > 0 {
			_ = json.Unmarshal(memberPaths, &member.Paths)
		}
		g.Members = append(g.Members, member)
	}
	return g, rows.Err()
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func distinctIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// ReadMachine returns what a machine last reported.
func (s *Store) ReadMachine(ctx context.Context, machine string) (store.MachineInfo, error) {
	var info store.MachineInfo
	var data []byte
	var updated time.Time
	err := s.pool.QueryRow(ctx, `SELECT info::text, updated_at FROM machine_info WHERE machine = $1`, machine).Scan(&data, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return info, fmt.Errorf("no information for machine %s: its daemon has not reported yet", machine)
	}
	if err == nil {
		err = json.Unmarshal(data, &info)
	}
	info.Updated = updated.UTC()
	return info, err
}

// Heartbeat marks the machine online.
func (s *Store) Heartbeat(ctx context.Context, machine string) error {
	_, err := s.pool.Exec(ctx, `
		WITH stale_results AS (
			DELETE FROM commands WHERE machine=$1 AND payload->>'kind'='turn_result'
			AND created_at < now()-interval '5 minutes'
		)
		INSERT INTO machines (machine, last_seen) VALUES ($1, now())
		ON CONFLICT (machine) DO UPDATE SET last_seen = now()`, machine)
	return err
}

// Online reports whether the machine has sent a recent heartbeat.
func (s *Store) Online(ctx context.Context, machine string) (bool, error) {
	var online bool
	err := s.pool.QueryRow(ctx, `SELECT last_seen > now() - make_interval(secs => $2) FROM machines WHERE machine = $1`,
		machine, store.OfflineAfter.Seconds()).Scan(&online)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return online, err
}

// Machines lists every machine that has sent a heartbeat, most recently seen
// first.
func (s *Store) Machines(ctx context.Context) ([]store.MachineStatus, error) {
	rows, err := s.pool.Query(ctx, `SELECT machine, last_seen,
		last_seen > now() - make_interval(secs => $1) FROM machines ORDER BY last_seen DESC`,
		store.OfflineAfter.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.MachineStatus
	for rows.Next() {
		var m store.MachineStatus
		if err = rows.Scan(&m.Machine, &m.LastSeen, &m.Online); err != nil {
			return nil, err
		}
		m.LastSeen = m.LastSeen.UTC()
		out = append(out, m)
	}
	return out, rows.Err()
}

// The status of a session nobody manages is worked out after the query, from its state.
const sessionColumns = `machine, engine, native_id, cwd, parent, title, started_at, updated_at, COALESCE(managed_id, ''), state, COALESCE(status, ''), model, effort, owner, workspace, workspace_id, archived, parent_thread_id, agent_path, project_id, project_name, project_path`

func scanSession(row pgx.Row) (store.Session, error) {
	var out store.Session
	err := row.Scan(&out.Machine, &out.Engine, &out.NativeID, &out.CWD, &out.Parent, &out.Title, &out.Started, &out.Updated, &out.ManagedID, &out.State, &out.Status, &out.Model, &out.Effort, &out.Owner, &out.Workspace, &out.WorkspaceID, &out.Archived, &out.ParentThreadID, &out.AgentPath, &out.ProjectID, &out.ProjectName, &out.ProjectPath)
	out.Address = out.Ref.String()
	out.Status = store.NormalizeStatus(out.Status)
	if out.Status == "" {
		out.Status = store.CollectedStatus(out.State, out.Updated, time.Now())
	}
	if out.Status == store.StatusIncomplete && out.IncompleteReason == "" {
		out.IncompleteReason = store.CollectedReason(out.State, out.Updated, time.Now())
	}
	return out, err
}

// ListSessions returns sessions, newest first, optionally for one machine.
func (s *Store) ListSessions(ctx context.Context, machine string, limit int) ([]store.Session, error) {
	query := `SELECT ` + sessionColumns + ` FROM sessions
		WHERE parent = '' AND ($1 = '' OR machine = $1) ORDER BY updated_at DESC`
	args := []any{machine}
	if limit > 0 {
		query += ` LIMIT $2`
		args = append(args, limit)
	}
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []store.Session{}
	for rows.Next() {
		session, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	s.placeWorkspaces(ctx, sessions)
	return sessions, nil
}

// SearchSessions finds sessions whose title, message text or tool output contains
// the query, newest first.
func (s *Store) SearchSessions(ctx context.Context, opts store.SearchOptions) ([]store.Session, error) {
	prefix := ""
	if opts.CWD != "" {
		prefix = strings.TrimSuffix(opts.CWD, "/") + "/"
	}
	query := `SELECT ` + sessionColumns + ` FROM sessions s
		WHERE parent = ''
		AND ($1 = '' OR machine = $1)
		AND ($2 = '' OR engine = $2)
		AND ($3 = '' OR cwd = $3 OR left(cwd, length($4)) = $4)
		AND (strpos(lower(title), lower($5)) > 0 OR EXISTS (
			SELECT 1 FROM events e
			WHERE e.machine = s.machine AND e.engine = s.engine AND e.native_id = s.native_id
			AND (strpos(lower(e.body), lower($5)) > 0 OR strpos(lower(e.output), lower($5)) > 0)))
		ORDER BY updated_at DESC`
	args := []any{opts.Machine, opts.Engine, opts.CWD, prefix, opts.Query}
	if opts.Limit > 0 {
		query += fmt.Sprintf(` LIMIT $%d`, len(args)+1)
		args = append(args, opts.Limit)
	}
	return s.querySessions(ctx, query, args)
}

// QuerySessions filters and limits in the database, so a list of a few rows from a large
// fleet stays small. The active clause is store.Session.IsActive over stored columns:
// a stored status wins, and a session without one takes its status from its state.
func (s *Store) QuerySessions(ctx context.Context, q store.SessionQuery) ([]store.Session, int, error) {
	var args []any
	arg := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	where := `parent = ''`
	if q.Machine != "" {
		where += ` AND machine = ` + arg(q.Machine)
	}
	if q.Engine != "" {
		where += ` AND engine = ` + arg(q.Engine)
	}
	if q.CWD != "" {
		dir := path.Clean(q.CWD)
		where += ` AND (cwd = ` + arg(dir) + ` OR starts_with(cwd, ` + arg(strings.TrimSuffix(dir, "/")+"/") + `))`
	}
	if q.Workspace != "" {
		where += ` AND workspace = ` + arg(q.Workspace)
	}
	if q.WorkspaceID != "" {
		where += ` AND workspace_id = ` + arg(q.WorkspaceID)
	}
	if q.Managed {
		where += ` AND managed_id IS NOT NULL`
	}
	switch {
	case q.ParentThreadID != "":
		where += ` AND parent_thread_id = ` + arg(q.ParentThreadID)
	case q.Archived:
		where += ` AND archived`
	default:
		where += ` AND NOT archived`
	}
	if q.Active {
		where += ` AND (status = ANY(` + arg(store.StoredWords(store.StatusInProgress)) + `)
			OR (state = ` + arg(engine.StateAsking) + ` AND (COALESCE(status, '') = '' OR status = ANY(` + arg(store.StoredWords(store.StatusIncomplete)) + `)))
			OR (COALESCE(status, '') = '' AND state = ` + arg(engine.StateRunning) + `)
			OR (COALESCE(status, '') = '' AND state = ` + arg(engine.StateOpen) + ` AND updated_at >= ` + arg(time.Now().Add(-store.ActiveWindow)) + `))`
	}
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM sessions WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	query := `SELECT ` + sessionColumns + ` FROM sessions WHERE ` + where + ` ORDER BY updated_at DESC`
	if q.Limit > 0 {
		query += ` LIMIT ` + arg(q.Limit)
	}
	sessions, err := s.querySessions(ctx, query, args)
	return sessions, total, err
}

// querySessions runs a query that selects sessionColumns.
func (s *Store) querySessions(ctx context.Context, query string, args []any) ([]store.Session, error) {
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []store.Session{}
	for rows.Next() {
		session, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	s.placeWorkspaces(ctx, sessions)
	return sessions, nil
}

// memberPath is one machine workspace's directory, for placing a row whose
// upload did not name its workspace.
type memberPath struct {
	key  string
	name string
	path string
}

// placeWorkspaces groups a row by the workspace its directory belongs to when
// the row predates the daemon that reported one: an older upload has no
// workspace columns, and the phone would show the session under a directory.
func (s *Store) placeWorkspaces(ctx context.Context, sessions []store.Session) {
	missing := false
	for i := range sessions {
		if sessions[i].WorkspaceID == "" && sessions[i].CWD != "" {
			missing = true
			break
		}
	}
	if !missing {
		return
	}
	rows, err := s.pool.Query(ctx, `SELECT machine, key, name, path FROM workspace_members WHERE path <> ''`)
	if err != nil {
		return
	}
	byMachine := map[string][]memberPath{}
	for rows.Next() {
		var machine string
		var member memberPath
		if err = rows.Scan(&machine, &member.key, &member.name, &member.path); err != nil {
			rows.Close()
			return
		}
		byMachine[machine] = append(byMachine[machine], member)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return
	}
	// The deepest directory wins, so a workspace inside another one keeps its
	// own sessions.
	for _, members := range byMachine {
		sort.Slice(members, func(a, b int) bool { return len(members[a].path) > len(members[b].path) })
	}
	for i := range sessions {
		row := &sessions[i]
		if row.WorkspaceID != "" {
			continue
		}
		for _, member := range byMachine[row.Machine] {
			if store.UnderDir(row.CWD, member.path) {
				row.WorkspaceID = member.key
				if row.Workspace == "" {
					row.Workspace = member.name
				}
				break
			}
		}
	}
}

// GetSession returns one session.
func (s *Store) GetSession(ctx context.Context, ref store.Ref) (store.Session, error) {
	session, err := scanSession(s.pool.QueryRow(ctx, `SELECT `+sessionColumns+` FROM sessions
		WHERE machine = $1 AND engine = $2 AND native_id = $3`, ref.Machine, ref.Engine, ref.NativeID))
	if errors.Is(err, pgx.ErrNoRows) {
		return session, fmt.Errorf("no session %s in the database", ref)
	}
	return session, err
}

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

// Enqueue adds a command for a machine's daemon.
func (s *Store) Enqueue(ctx context.Context, machine string, payload any) (int64, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	if command, ok := payload.(store.Command); ok && command.RequestKey != "" {
		return s.enqueueOnce(ctx, machine, command.RequestKey, data)
	}
	var id int64
	err = s.pool.QueryRow(ctx, `INSERT INTO commands (machine, payload) VALUES ($1, $2::jsonb) RETURNING id`, machine, string(data)).Scan(&id)
	return id, err
}

// Claim takes the machine's oldest pending command, if any. A claimed command is never
// retried: running an agent task twice is worse than reporting it as unknown.
func (s *Store) Claim(ctx context.Context, machine string) (int64, []byte, error) {
	var id int64
	var payload []byte
	err := s.pool.QueryRow(ctx, `
		UPDATE commands SET claimed_at = now() WHERE id = (
			SELECT id FROM commands
			WHERE machine = $1 AND claimed_at IS NULL AND created_at > now() - interval '`+commandTTL+`'
			ORDER BY id FOR UPDATE SKIP LOCKED LIMIT 1)
		RETURNING id, payload::text`, machine).Scan(&id, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, nil
	}
	return id, payload, err
}

// Finish records a command's result.
func (s *Store) Finish(ctx context.Context, id int64, output, failure string) error {
	raw := strings.ToValidUTF8(strings.ReplaceAll(output, "\x00", ""), "�")
	_, err := s.pool.Exec(ctx, `UPDATE commands SET finished_at = now(),
		output = CASE WHEN payload->>'kind' IN ('handoff-scan','handoff-capture') THEN $4 ELSE $2 END,
		error = $3 WHERE id = $1`, id, clean(output), clean(failure), raw)
	return err
}

// Result returns a command's result, with done false until it has finished.
func (s *Store) Result(ctx context.Context, id int64) (output, failure string, done bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT output, error, finished_at IS NOT NULL FROM commands WHERE id = $1`, id).Scan(&output, &failure, &done)
	return output, failure, done, err
}

func (s *Store) DiscardQueueRead(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM commands WHERE id = $1 AND payload->>'kind' = 'queue'`, id)
	return err
}

// Usage aggregates usage-event tokens by hour across every machine the database
// holds, so a caller can price each call with the rates of its date and time.
// Grouping and sums run in SQL; pricing happens in the caller.
//
// A row's project is the session's named workspace, the same name the desktop
// groups sessions by; a session outside every registered workspace has none.
//
// A call a resumed or forked session copied into another file is stored twice
// with the same usage id. Only the first copy counts.
func (s *Store) Usage(ctx context.Context, opts store.UsageOptions) ([]store.UsageRow, error) {
	// Calls over the long-context threshold are grouped apart from the rest of
	// the hour so the caller can price them at the tier rate. OpenAI's
	// threshold is exclusive of 272000; xAI's includes 200000. The model test
	// matches the ids pricing resolves to grok-4.5, 4.6, 4.7, and build-fast.
	query := `SELECT (floor(extract(epoch FROM e.ts) / 3600)::bigint * 3600), e.machine, e.engine, e.model,
		((lower(e.model) LIKE '%grok-4.%' AND (e.input_tokens + e.cache_read_tokens + e.cache_write_tokens) >= 200000)
		 OR (e.input_tokens + e.cache_read_tokens + e.cache_write_tokens) > 272000),
		coalesce(s.workspace, ''),
		count(*), sum(e.input_tokens), sum(e.output_tokens),
		sum(e.cache_read_tokens), sum(e.cache_write_tokens)
		FROM events e
		LEFT JOIN sessions s ON s.machine = e.machine AND s.engine = e.engine AND s.native_id = e.native_id
		WHERE (e.input_tokens > 0 OR e.output_tokens > 0 OR e.cache_read_tokens > 0 OR e.cache_write_tokens > 0)
		AND (e.usage_id = '' OR e.id = (SELECT min(d.id) FROM events d
			WHERE d.machine = e.machine AND d.engine = e.engine AND d.usage_id = e.usage_id AND d.usage_id <> ''))`
	var args []any
	if !opts.From.IsZero() {
		args = append(args, opts.From)
		query += ` AND e.ts >= $` + itoa(len(args))
	}
	if !opts.To.IsZero() {
		args = append(args, opts.To)
		query += ` AND e.ts < $` + itoa(len(args))
	}
	if opts.Engine != "" {
		args = append(args, opts.Engine)
		query += ` AND e.engine = $` + itoa(len(args))
	}
	if opts.Machine != "" {
		args = append(args, opts.Machine)
		query += ` AND e.machine = $` + itoa(len(args))
	}
	if opts.Session != "" {
		args = append(args, opts.Session)
		slot := `$` + itoa(len(args))
		if opts.Children {
			query += ` AND (e.native_id = ` + slot + ` OR e.native_id IN (SELECT c.native_id FROM sessions c
				WHERE c.machine = e.machine AND c.engine = e.engine AND c.parent = ` + slot + `))`
		} else {
			query += ` AND e.native_id = ` + slot
		}
	}
	query += ` GROUP BY 1, 2, 3, 4, 5, 6 ORDER BY 1`
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.UsageRow
	for rows.Next() {
		var r store.UsageRow
		var sec *int64
		if err = rows.Scan(&sec, &r.Machine, &r.Engine, &r.Model, &r.LongContext, &r.Project, &r.Calls, &r.Input, &r.Output, &r.CacheRead, &r.CacheWrite); err != nil {
			return nil, err
		}
		if sec != nil {
			r.Time = time.Unix(*sec, 0).UTC()
		}
		if r.Model == "" {
			r.Model = "unknown"
		}
		out = append(out, r)
	}
	return out, rows.Err()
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
