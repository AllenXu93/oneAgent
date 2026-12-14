package local

import (
	"context"
	"database/sql"

	"github.com/AllenXu93/oneAgent/store"
)

// BackfillSessionMetadata queues existing rows once so the gateway receives
// corrected titles and activity without replaying their transcripts.
func (s *Store) BackfillSessionMetadata(ctx context.Context) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		added, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO machine(key, value) VALUES ('session_metadata_v1', '')`)
		if err != nil {
			return err
		}
		if n, err := added.RowsAffected(); err != nil || n == 0 {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE sessions SET row_dirty = row_dirty + 1 WHERE excluded = 0 AND cwd <> ''`)
		return err
	})
}

// Delete is a remote delete waiting in the outbox.
type Delete struct {
	ID int64
	Key
}

// Outbox returns the remote deletes to run, oldest first.
func (s *Store) Outbox(ctx context.Context) ([]Delete, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT id, engine, native_id FROM outbox WHERE kind = 'delete' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Delete
	for rows.Next() {
		var d Delete
		if err = rows.Scan(&d.ID, &d.Engine, &d.NativeID); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Deleted records that the Sink ran a delete. The delete took the session's row and
// events there, so the session starts again as unuploaded: anything uploaded between
// the delete being queued and run is gone too.
func (s *Store) Deleted(ctx context.Context, d Delete) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM outbox WHERE id = ?`, d.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE sessions SET uploaded_seq = 0, row_dirty = row_dirty + 1 WHERE engine = ? AND native_id = ?`, d.Engine, d.NativeID)
		return err
	})
}

// Dirty is a session with something to upload. Gen is the count of row changes the row
// was read at, and Uploaded the last event already sent.
type Dirty struct {
	Key
	Row      store.Session
	Uploaded int64
	Gen      int64
}

// Dirty returns the sessions whose row or events changed since they were uploaded. The
// row's status is the managed status only.
func (s *Store) Dirty(ctx context.Context) ([]Dirty, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT `+sessionColumns+`, uploaded_seq, row_dirty, managed_reason,
		COALESCE((SELECT MAX(ts) FROM events WHERE engine = sessions.engine AND native_id = sessions.native_id), 0) FROM sessions
		WHERE row_dirty > 0 AND excluded = 0 AND cwd <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Dirty
	for rows.Next() {
		var d Dirty
		var started, updated, activity int64
		var archived int
		r := &d.Row
		if err = rows.Scan(&r.Engine, &r.NativeID, &r.CWD, &r.Parent, &r.Title, &started, &updated, &r.Model, &r.Effort, &r.ManagedID, &r.State, &r.Status, &r.Owner, &r.Workspace, &r.WorkspaceID, &archived, &r.ParentThreadID, &r.AgentPath, &r.ProjectID, &r.ProjectName, &r.ProjectPath, &r.CustomTitle, &d.Uploaded, &d.Gen, &r.IncompleteReason, &activity); err != nil {
			return nil, err
		}
		r.Archived = archived != 0
		r.Machine, r.Address, r.Updated = s.machine, r.Ref.String(), fromNano(updated)
		r.Status = store.NormalizeStatus(r.Status)
		r.Activity = fromNano(activity)
		if started != 0 {
			at := fromNano(started)
			r.Started = &at
		}
		d.Key = Key{r.Engine, r.NativeID}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Uploaded records that events up to seq reached the Sink. With clean it also says the
// row did, and clears its changes unless more arrived since it was read.
func (s *Store) Uploaded(ctx context.Context, d Dirty, seq int64, clean bool) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE sessions SET uploaded_seq = max(uploaded_seq, ?3),
			row_dirty = CASE WHEN ?4 AND row_dirty = ?5 THEN 0 ELSE row_dirty END
		WHERE engine = ?1 AND native_id = ?2`, d.Engine, d.NativeID, seq, clean, d.Gen)
	return err
}
