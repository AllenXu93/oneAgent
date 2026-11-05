package engine

import (
	"database/sql"
	"net/url"

	_ "modernc.org/sqlite"
)

// openEngineDB opens one of a CLI's own SQLite files read-only, so a CLI that is running
// can keep writing it and sqlite shows its latest committed lines. A caller treats any
// error as "nothing to read".
func openEngineDB(path string) (*sql.DB, error) {
	query := url.Values{"mode": {"ro"}, "_pragma": {"busy_timeout(5000)"}}
	return sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?"+query.Encode())
}
