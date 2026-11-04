// Package store is the Postgres database that all machines share.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AllenXu93/oneAgent/engine"
)

const (
	maxText = 64 << 10
	// commandTTL keeps a machine that comes back online from running old commands.
	commandTTL = "5 minutes"
	// OfflineAfter is how long a machine may go without a heartbeat.
	OfflineAfter = time.Minute
)

// The lock lets several machines start at once: concurrent CREATE IF NOT EXISTS can
// fail on Postgres's catalog constraints.
const schema = `
SELECT pg_advisory_xact_lock(7501000);
CREATE TABLE IF NOT EXISTS machines (
	machine   text PRIMARY KEY,
	last_seen timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS sessions (
	machine    text NOT NULL,
	engine     text NOT NULL,
	native_id  text NOT NULL,
	cwd        text NOT NULL,
	title      text NOT NULL DEFAULT '',
	started_at timestamptz,
	updated_at timestamptz NOT NULL,
	managed_id text,
	status     text,
	PRIMARY KEY (machine, engine, native_id)
);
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
CREATE INDEX IF NOT EXISTS events_session ON events (machine, engine, native_id, id);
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
`

// Ref names a session across machines, written machine:engine:native_id.
type Ref struct {
	Machine  string `json:"machine"`
	Engine   string `json:"engine"`
	NativeID string `json:"native_id"`
}

func (r Ref) String() string { return r.Machine + ":" + r.Engine + ":" + r.NativeID }

// ParseRef splits from the right, since a machine name may hold a colon.
func ParseRef(text string) (Ref, error) {
	last := strings.LastIndex(text, ":")
	if last > 0 {
		middle := strings.LastIndex(text[:last], ":")
		if middle > 0 && last < len(text)-1 && middle < last-1 {
			return Ref{Machine: text[:middle], Engine: text[middle+1 : last], NativeID: text[last+1:]}, nil
		}
	}
	return Ref{}, fmt.Errorf("远程 Session 的写法是 machine:engine:native_id，收到 %q", text)
}

// Session is a session row. Status is the managed status when oneagent runs the
// session, otherwise active or quiet from how recently its file changed.
type Session struct {
	Ref
	Address   string     `json:"address"`
	CWD       string     `json:"cwd"`
	Title     string     `json:"title,omitempty"`
	Started   *time.Time `json:"started_at,omitempty"`
	Updated   time.Time  `json:"updated_at"`
	ManagedID string     `json:"managed_id,omitempty"`
	Status    string     `json:"status"`
}

// Event is an event with its position in the session's file.
type Event struct {
	Offset int64
	Index  int
	Event  engine.Event
}

// Store is a connection pool. It reconnects by itself after a network failure.
type Store struct {
	pool *pgxpool.Pool
}

// Open connects and creates any missing tables.
func Open(ctx context.Context, url string) (*Store, error) {
	if url == "" {
		return nil, errors.New("没有配置数据库：设置 config.toml 的 [database] url 或 ONEAGENT_DATABASE_URL")
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if _, err = pool.Exec(ctx, schema); err != nil {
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
		text = strings.ToValidUTF8(text[:maxText], "") + "\n[已截断]"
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
func (s *Store) WriteBatch(ctx context.Context, row Session, events []Event) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	_, err = tx.Exec(ctx, `
		INSERT INTO sessions (machine, engine, native_id, cwd, title, started_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (machine, engine, native_id) DO UPDATE SET
			cwd = EXCLUDED.cwd,
			title = CASE WHEN sessions.title = '' THEN EXCLUDED.title ELSE sessions.title END,
			started_at = COALESCE(sessions.started_at, EXCLUDED.started_at),
			updated_at = GREATEST(sessions.updated_at, EXCLUDED.updated_at)`,
		row.Machine, row.Engine, row.NativeID, clean(row.CWD), clean(row.Title), row.Started, row.Updated)
	if err != nil {
		return err
	}
	batch := &pgx.Batch{}
	for _, event := range events {
		e := event.Event
		batch.Queue(`
			INSERT INTO events (machine, engine, native_id, file_offset, idx, ts, type, body, tool, call_id, input, output)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			ON CONFLICT (machine, engine, native_id, file_offset, idx) DO NOTHING`,
			row.Machine, row.Engine, row.NativeID, event.Offset, event.Index, nullTime(e.Time), e.Type,
			clean(e.Text), clean(e.Tool), clean(e.CallID), clean(string(e.Input)), clean(e.Output))
	}
	if batch.Len() > 0 {
		if err = tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// DeleteSession removes a session and its events. The session was excluded, or its
// file was replaced.
func (s *Store) DeleteSession(ctx context.Context, ref Ref) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, table := range []string{"events", "sessions"} {
		if _, err = tx.Exec(ctx, "DELETE FROM "+table+" WHERE machine = $1 AND engine = $2 AND native_id = $3", ref.Machine, ref.Engine, ref.NativeID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// SetManaged records that oneagent runs this session, and its current status.
func (s *Store) SetManaged(ctx context.Context, ref Ref, managedID, status string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE sessions SET managed_id = $4, status = $5
		WHERE machine = $1 AND engine = $2 AND native_id = $3
			AND (managed_id IS DISTINCT FROM $4 OR status IS DISTINCT FROM $5)`,
		ref.Machine, ref.Engine, ref.NativeID, managedID, status)
	return err
}

// Heartbeat marks the machine online.
func (s *Store) Heartbeat(ctx context.Context, machine string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO machines (machine, last_seen) VALUES ($1, now())
		ON CONFLICT (machine) DO UPDATE SET last_seen = now()`, machine)
	return err
}

// Online reports whether the machine has sent a recent heartbeat.
func (s *Store) Online(ctx context.Context, machine string) (bool, error) {
	var online bool
	err := s.pool.QueryRow(ctx, `SELECT last_seen > now() - make_interval(secs => $2) FROM machines WHERE machine = $1`,
		machine, OfflineAfter.Seconds()).Scan(&online)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return online, err
}

const sessionColumns = `machine, engine, native_id, cwd, title, started_at, updated_at, COALESCE(managed_id, ''),
	COALESCE(status, CASE WHEN updated_at > now() - interval '10 minutes' THEN 'active' ELSE 'quiet' END)`

func scanSession(row pgx.Row) (Session, error) {
	var out Session
	err := row.Scan(&out.Machine, &out.Engine, &out.NativeID, &out.CWD, &out.Title, &out.Started, &out.Updated, &out.ManagedID, &out.Status)
	out.Address = out.Ref.String()
	return out, err
}

// ListSessions returns sessions, newest first, optionally for one machine.
func (s *Store) ListSessions(ctx context.Context, machine string, limit int) ([]Session, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+sessionColumns+` FROM sessions
		WHERE $1 = '' OR machine = $1 ORDER BY updated_at DESC LIMIT $2`, machine, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []Session{}
	for rows.Next() {
		session, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

// GetSession returns one session.
func (s *Store) GetSession(ctx context.Context, ref Ref) (Session, error) {
	session, err := scanSession(s.pool.QueryRow(ctx, `SELECT `+sessionColumns+` FROM sessions
		WHERE machine = $1 AND engine = $2 AND native_id = $3`, ref.Machine, ref.Engine, ref.NativeID))
	if errors.Is(err, pgx.ErrNoRows) {
		return session, fmt.Errorf("数据库里没有 Session %s", ref)
	}
	return session, err
}

// ReadEvents returns events after a cursor, or only the last tail of them, in order,
// and the cursor to continue from.
func (s *Store) ReadEvents(ctx context.Context, ref Ref, after int64, tail int) ([]engine.Event, int64, error) {
	limit := "ORDER BY id"
	args := []any{ref.Machine, ref.Engine, ref.NativeID, after}
	if tail > 0 {
		limit = "ORDER BY id DESC LIMIT $5"
		args = append(args, tail)
	}
	rows, err := s.pool.Query(ctx, `SELECT id, ts, type, body, tool, call_id, input, output FROM events
		WHERE machine = $1 AND engine = $2 AND native_id = $3 AND id > $4 `+limit, args...)
	if err != nil {
		return nil, after, err
	}
	defer rows.Close()
	events := []engine.Event{}
	next := after
	for rows.Next() {
		var id int64
		var at *time.Time
		var e engine.Event
		var input string
		if err = rows.Scan(&id, &at, &e.Type, &e.Text, &e.Tool, &e.CallID, &input, &e.Output); err != nil {
			return nil, after, err
		}
		if at != nil {
			e.Time = *at
		}
		// Clipping can cut the JSON, and a RawMessage must stay valid to be encoded.
		if input != "" && json.Valid([]byte(input)) {
			e.Input = json.RawMessage(input)
		}
		events = append(events, e)
		if id > next {
			next = id
		}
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

// Enqueue adds a command for a machine's daemon.
func (s *Store) Enqueue(ctx context.Context, machine string, payload any) (int64, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return 0, err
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
	_, err := s.pool.Exec(ctx, `UPDATE commands SET finished_at = now(), output = $2, error = $3 WHERE id = $1`, id, clean(output), clean(failure))
	return err
}

// Result returns a command's result, with done false until it has finished.
func (s *Store) Result(ctx context.Context, id int64) (output, failure string, done bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT output, error, finished_at IS NOT NULL FROM commands WHERE id = $1`, id).Scan(&output, &failure, &done)
	return output, failure, done, err
}
