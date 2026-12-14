package local

import (
	"context"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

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
	rows, err := s.readDB.QueryContext(ctx, query, args...)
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
