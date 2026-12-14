package local

import (
	"context"
	"database/sql"
	"errors"
)

const reclaimCheckSchema = `
CREATE TABLE IF NOT EXISTS conversation_reclaim_checks (
	run_id TEXT PRIMARY KEY,
	tip INTEGER NOT NULL,
	log_size INTEGER NOT NULL,
	log_modified INTEGER NOT NULL,
	results_modified INTEGER NOT NULL
);
`

// ReclaimCheck is the collected position and worker log revision a settled
// conversation was last verified at. Reaching the same revision again means
// the expensive snapshot that would prove it can be skipped.
type ReclaimCheck struct {
	Tip             int64
	LogSize         int64
	LogModified     int64
	ResultsModified int64
}

func (s *Store) ReclaimCheck(ctx context.Context, runID string) (ReclaimCheck, bool, error) {
	var check ReclaimCheck
	err := s.readDB.QueryRowContext(ctx, `SELECT tip, log_size, log_modified, results_modified
		FROM conversation_reclaim_checks WHERE run_id=?`, runID).
		Scan(&check.Tip, &check.LogSize, &check.LogModified, &check.ResultsModified)
	if errors.Is(err, sql.ErrNoRows) {
		return ReclaimCheck{}, false, nil
	}
	return check, err == nil, err
}

func (s *Store) SaveReclaimCheck(ctx context.Context, runID string, check ReclaimCheck) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO conversation_reclaim_checks
		(run_id, tip, log_size, log_modified, results_modified) VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(run_id) DO UPDATE SET tip=excluded.tip, log_size=excluded.log_size,
		log_modified=excluded.log_modified, results_modified=excluded.results_modified`,
		runID, check.Tip, check.LogSize, check.LogModified, check.ResultsModified)
	return err
}

func (s *Store) DeleteReclaimCheck(ctx context.Context, runID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM conversation_reclaim_checks WHERE run_id=?`, runID)
	return err
}
