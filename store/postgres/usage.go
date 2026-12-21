package postgres

import (
	"context"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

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
		WHERE coalesce(s.owner, '') = ''
		AND (e.input_tokens > 0 OR e.output_tokens > 0 OR e.cache_read_tokens > 0 OR e.cache_write_tokens > 0)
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
