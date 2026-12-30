package local

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"

	"github.com/AllenXu93/oneAgent/store"
)

// ChatRefs is only a prefilter. Never return local text or tool payloads to a
// remote reader. The caller must verify matches against its own visible chat.
func ChatRefs(ctx context.Context, dir, machine, query string, allowed map[store.Ref]bool, limit int) ([]store.Ref, error) {
	// Do not initialize schemas or trigger collection while the daemon writes.
	path := (&url.URL{Path: filepath.Join(dir, FileName)}).EscapedPath()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(3000)")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT engine,native_id FROM events WHERE type IN ('user','assistant') AND instr(lower(text),lower(?))>0 ORDER BY seq DESC`, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[store.Ref]bool{}
	var refs []store.Ref
	for rows.Next() {
		r := store.Ref{Machine: machine}
		if err := rows.Scan(&r.Engine, &r.NativeID); err != nil {
			return nil, err
		}
		if seen[r] || !allowed[r] {
			continue
		}
		seen[r] = true
		refs = append(refs, r)
		if len(refs) >= limit {
			break
		}
	}
	return refs, rows.Err()
}
