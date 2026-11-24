package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

const streamSchema = `
CREATE UNLOGGED TABLE IF NOT EXISTS live_stream_watches (
	node text NOT NULL, machine text NOT NULL, ref text NOT NULL, expires_at timestamptz NOT NULL,
	PRIMARY KEY (node, ref)
);
CREATE INDEX IF NOT EXISTS live_stream_watches_machine ON live_stream_watches (machine, expires_at);
CREATE UNLOGGED TABLE IF NOT EXISTS live_stream_drafts (
	ref text PRIMARY KEY, publisher text NOT NULL, body jsonb NOT NULL, expires_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS live_stream_drafts_publisher ON live_stream_drafts (publisher);
`

var notifyStream = "SELECT " + streamNotification("$1::text", "$2::text")

// A long key may exceed PostgreSQL's NOTIFY limit after JSON escaping. An
// empty notice requests a refresh of all active watches.
func streamNotification(kind, key string) string {
	return `pg_notify('oneagent_stream', CASE WHEN octet_length(` + key + `) < 1200
	THEN json_build_object('kind',` + kind + `,'key',` + key + `)::text ELSE '{}' END)`
}

func (s *Store) WatchStreams(ctx context.Context, notify func(store.StreamNotice)) error {
	// A dedicated connection leaves the pool available to requests and to the
	// listener's catch-up work.
	conn, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig.Copy())
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "LISTEN oneagent_stream"); err != nil {
		return err
	}
	notify(store.StreamNotice{})
	for ctx.Err() == nil {
		item, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		var notice store.StreamNotice
		if json.Unmarshal([]byte(item.Payload), &notice) == nil {
			notify(notice)
		}
	}
	return ctx.Err()
}

func (s *Store) SetLiveWatches(ctx context.Context, gateway string, refs []string) error {
	// Only notify machines where the set changed. Refreshing a lease generates
	// no notifications and keeps sessions watched after a long pause.
	_, err := s.pool.Exec(ctx, `
	WITH desired AS (
		SELECT ref, substring(ref from '^(.+):[^:]+:[^:]+$') AS machine FROM unnest($2::text[]) ref
	), added AS (
		INSERT INTO live_stream_watches(node, machine, ref, expires_at)
			SELECT $1, machine, ref, now()+interval '40 seconds' FROM desired
			ON CONFLICT(node,ref) DO UPDATE SET machine=excluded.machine, expires_at=excluded.expires_at
			RETURNING machine, ref
	), removed AS (
		DELETE FROM live_stream_watches w WHERE
			(w.node=$1 AND NOT EXISTS (SELECT 1 FROM desired d WHERE d.ref=w.ref))
			OR w.expires_at <= now() AND w.node<>$1
		RETURNING machine
	), changed AS (
		SELECT added.machine FROM added
			WHERE NOT EXISTS (SELECT 1 FROM live_stream_watches w WHERE w.node=$1 AND w.ref=added.ref AND w.machine=added.machine AND w.expires_at>now())
		UNION SELECT machine FROM removed
	)
	SELECT `+streamNotification("'demand'", "machine")+` FROM changed`, gateway, refs)
	return err
}

func (s *Store) LiveWatches(ctx context.Context, gateway, machine string) ([]store.LiveWatch, error) {
	rows, err := s.pool.Query(ctx, `SELECT ref, bool_or(node<>$2) FROM live_stream_watches
		WHERE machine=$1 AND expires_at>now() GROUP BY ref ORDER BY ref LIMIT 32`, machine, gateway)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[store.LiveWatch])
}

func (s *Store) PublishLiveDraft(ctx context.Context, publisher string, ref store.Ref, events []engine.Event) error {
	data, err := json.Marshal(events)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
	WITH changed AS (
		INSERT INTO live_stream_drafts(ref,publisher,body,expires_at) VALUES($1,$2,$3,now()+interval '2 minutes')
			ON CONFLICT(ref) DO UPDATE SET publisher=excluded.publisher,body=excluded.body,expires_at=excluded.expires_at
			RETURNING ref
	)
	SELECT `+streamNotification("'draft'", "ref")+` FROM changed`, ref.String(), publisher, data)
	return err
}

func (s *Store) LiveDraft(ctx context.Context, ref store.Ref) ([]engine.Event, error) {
	var data []byte
	err := s.pool.QueryRow(ctx, `SELECT body FROM live_stream_drafts
		WHERE ref=$1 AND expires_at>now()`, ref.String()).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var events []engine.Event
	err = json.Unmarshal(data, &events)
	return events, err
}

func (s *Store) ClearLiveDrafts(ctx context.Context, publisher string) error {
	_, err := s.pool.Exec(ctx, `
	WITH removed AS (
		DELETE FROM live_stream_drafts WHERE publisher=$1 OR expires_at<=now() RETURNING ref
	) SELECT `+streamNotification("'draft'", "ref")+` FROM removed`, publisher)
	return err
}

var _ store.StreamRelay = (*Store)(nil)
