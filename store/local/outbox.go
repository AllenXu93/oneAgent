package local

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AllenXu93/oneAgent/pkg/turnresult"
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

// migrateLegacyOutboxDeletes upgrades pre-generation delete rows (source_generation = 0)
// created by older daemons to fenced generation deletes so a delayed retry cannot
// wipe a session uploaded after the delete ran.
func (s *Store) migrateLegacyOutboxDeletes(ctx context.Context) error {
	var hasLegacy bool
	if err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM outbox WHERE kind = 'delete' AND source_generation = 0)`).Scan(&hasLegacy); err != nil || !hasLegacy {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id, engine, native_id FROM outbox WHERE kind = 'delete' AND source_generation = 0 ORDER BY id`)
		if err != nil {
			return err
		}
		var legacy []Delete
		for rows.Next() {
			var d Delete
			if err = rows.Scan(&d.ID, &d.Engine, &d.NativeID); err != nil {
				_ = rows.Close()
				return err
			}
			legacy = append(legacy, d)
		}
		if err = rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		for _, d := range legacy {
			var oldGen int64
			err := tx.QueryRowContext(ctx, `SELECT source_generation FROM sessions WHERE engine = ? AND native_id = ?`, d.Engine, d.NativeID).Scan(&oldGen)
			var newGen int64
			if errors.Is(err, sql.ErrNoRows) {
				newGen = 1
			} else if err != nil {
				return err
			} else {
				newGen = max(oldGen+1, 1)
				if _, err := tx.ExecContext(ctx, `UPDATE sessions SET source_generation = ? WHERE engine = ? AND native_id = ?`, newGen, d.Engine, d.NativeID); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE conversation_native SET source_generation = ? WHERE engine = ? AND native_id = ? AND source_generation = ?`,
					newGen, d.Engine, d.NativeID, oldGen); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE outbox SET source_generation = ? WHERE id = ? AND source_generation = 0`, newGen, d.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

// NativeUploadState atomically inspects a native session's current generation,
// owner, exclusion flag, and whether a remote delete is still pending in outbox.
func (s *Store) NativeUploadState(ctx context.Context, ref store.Ref) (gen int64, owner string, excluded bool, pendingDelete bool, err error) {
	if ref.NativeID == "" {
		return 0, "", false, false, nil
	}
	var excl int
	err = s.readDB.QueryRowContext(ctx, `SELECT s.source_generation, s.owner, s.excluded,
		EXISTS(SELECT 1 FROM outbox o WHERE o.kind = 'delete' AND o.engine = s.engine AND o.native_id = s.native_id)
		FROM sessions s WHERE s.engine = ? AND s.native_id = ?`, ref.Engine, ref.NativeID).Scan(&gen, &owner, &excl, &pendingDelete)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, false, ErrConversationChanged
	}
	return gen, owner, excl != 0, pendingDelete, err
}

// RebaseGeneration reconciles a session's local source_generation against a
// higher remote generation (for example after restoring an older local SQLite
// backup) using CAS on expectedGen without queuing a destructive remote delete
// or resetting uploaded_seq. When the remote session's authoritative owner
// differs from local state (either actively owned elsewhere or explicitly
// released on the gateway), local state adopts the remote owner and clears
// row_dirty so an older backup never revokes an active takeover or reactivates
// a released takeover; otherwise local generation advances strictly above
// remoteGen (remoteGen + 1) so delayed pre-restore requests are fenced out.
func (s *Store) RebaseGeneration(ctx context.Context, key Key, expectedGen, remoteGen int64, remoteOwner string, remoteOwnerKnown bool) (nextGen int64, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var curGen int64
		var curOwner string
		qerr := tx.QueryRowContext(ctx, `SELECT source_generation, owner FROM sessions WHERE engine = ? AND native_id = ?`,
			key.Engine, key.NativeID).Scan(&curGen, &curOwner)
		if errors.Is(qerr, sql.ErrNoRows) || (qerr == nil && curGen != expectedGen) {
			return ErrConversationChanged
		}
		if qerr != nil {
			return qerr
		}
		if remoteGen <= curGen {
			return ErrConversationChanged
		}
		if remoteOwner != "" && curOwner != remoteOwner {
			nextGen = remoteGen
			if _, err := tx.ExecContext(ctx, `UPDATE sessions SET owner = ?, source_generation = ?, row_dirty = 0 WHERE engine = ? AND native_id = ?`,
				remoteOwner, nextGen, key.Engine, key.NativeID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE conversation_native SET source_generation = ? WHERE engine = ? AND native_id = ? AND source_generation = ?`,
				nextGen, key.Engine, key.NativeID, curGen); err != nil {
				return err
			}
			return nil
		}
		if remoteOwnerKnown && remoteOwner == "" && curOwner != "" {
			nextGen = max(curGen+1, remoteGen+1)
			if _, err := tx.ExecContext(ctx, `UPDATE sessions SET owner = '', source_generation = ?, uploaded_seq = 0, row_dirty = row_dirty + 1 WHERE engine = ? AND native_id = ?`,
				nextGen, key.Engine, key.NativeID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE conversation_native SET source_generation = ? WHERE engine = ? AND native_id = ? AND source_generation = ?`,
				nextGen, key.Engine, key.NativeID, curGen); err != nil {
				return err
			}
			return bumpTurnSummariesTx(ctx, tx, key, s.machine)
		}
		nextGen = max(curGen+1, remoteGen+1)
		if _, err := tx.ExecContext(ctx, `UPDATE sessions SET source_generation = ?, row_dirty = row_dirty + 1 WHERE engine = ? AND native_id = ?`,
			nextGen, key.Engine, key.NativeID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE conversation_native SET source_generation = ? WHERE engine = ? AND native_id = ? AND source_generation = ?`,
			nextGen, key.Engine, key.NativeID, curGen); err != nil {
			return err
		}
		return nil
	})
	return nextGen, err
}

// RebaseOutboxDelete advances a pending delete outbox row (and its session
// generation when lagging) above a higher remote generation so a restored
// backup, repeated Exclude, or --reparse can supersede remote state cleanly.
// If the session is not excluded and the remote session's authoritative owner
// differs from local state (actively taken over or already released at the
// higher generation), the stale outbox delete is discarded and local state
// adopts the remote owner instead of wiping or revoking remote ownership.
func (s *Store) RebaseOutboxDelete(ctx context.Context, d Delete, remoteGen int64, remoteOwner string, remoteOwnerKnown bool) error {
	realigned := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var curOutboxGen int64
		var ownerOnly int
		err := tx.QueryRowContext(ctx, `SELECT source_generation, owner_only FROM outbox WHERE id = ?`, d.ID).Scan(&curOutboxGen, &ownerOnly)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && curOutboxGen != d.BeforeGeneration) {
			return ErrConversationChanged
		}
		if err != nil {
			return err
		}
		var curGen int64
		var curOwner string
		var excluded int
		sessErr := tx.QueryRowContext(ctx, `SELECT source_generation, owner, excluded FROM sessions WHERE engine = ? AND native_id = ?`,
			d.Engine, d.NativeID).Scan(&curGen, &curOwner, &excluded)
		if sessErr != nil && !errors.Is(sessErr, sql.ErrNoRows) {
			return sessErr
		}
		if sessErr == nil && curGen > d.BeforeGeneration {
			// A newer local state transition (such as SetOwner("")) already
			// advanced the session past this outbox delete. Keep the outbox
			// row aligned with curGen without reverting local ownership.
			if _, err := tx.ExecContext(ctx, `UPDATE outbox SET source_generation = MAX(source_generation, ?) WHERE id = ? AND source_generation = ?`,
				curGen, d.ID, d.BeforeGeneration); err != nil {
				return err
			}
			realigned = true
			return nil
		}
		if sessErr == nil && excluded == 0 && curGen <= remoteGen && remoteOwner != "" && (curOwner != remoteOwner || ownerOnly != 0) {
			if _, err := tx.ExecContext(ctx, `DELETE FROM outbox WHERE id = ? AND source_generation = ?`, d.ID, d.BeforeGeneration); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE sessions SET owner = ?, source_generation = MAX(source_generation, ?), row_dirty = 0
				WHERE engine = ? AND native_id = ?`,
				remoteOwner, remoteGen, d.Engine, d.NativeID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE conversation_native SET source_generation = MAX(source_generation, ?)
				WHERE engine = ? AND native_id = ? AND source_generation = ?`,
				remoteGen, d.Engine, d.NativeID, curGen); err != nil {
				return err
			}
			return nil
		}
		if sessErr == nil && excluded == 0 && curGen <= remoteGen && remoteOwnerKnown && remoteOwner == "" && curOwner != "" {
			nextGen := max(curGen+1, remoteGen+1)
			if ownerOnly != 0 {
				if _, err := tx.ExecContext(ctx, `DELETE FROM outbox WHERE id = ? AND source_generation = ?`, d.ID, d.BeforeGeneration); err != nil {
					return err
				}
			} else {
				if _, err := tx.ExecContext(ctx, `UPDATE outbox SET source_generation = ? WHERE id = ? AND source_generation = ?`,
					nextGen, d.ID, d.BeforeGeneration); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE sessions SET owner = '', source_generation = ?, uploaded_seq = 0, row_dirty = row_dirty + 1
				WHERE engine = ? AND native_id = ?`,
				nextGen, d.Engine, d.NativeID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE conversation_native SET source_generation = ?
				WHERE engine = ? AND native_id = ? AND source_generation = ?`,
				nextGen, d.Engine, d.NativeID, curGen); err != nil {
				return err
			}
			return bumpTurnSummariesTx(ctx, tx, d.Key, s.machine)
		}
		nextGen := max(d.BeforeGeneration+1, remoteGen+1)
		if sessErr == nil {
			if curGen >= nextGen {
				nextGen = curGen
			} else {
				if _, err := tx.ExecContext(ctx, `UPDATE sessions SET source_generation = ?, uploaded_seq = 0,
					row_dirty = CASE WHEN excluded = 0 THEN row_dirty + 1 ELSE row_dirty END
					WHERE engine = ? AND native_id = ?`,
					nextGen, d.Engine, d.NativeID); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE conversation_native SET source_generation = ? WHERE engine = ? AND native_id = ? AND source_generation = ?`,
					nextGen, d.Engine, d.NativeID, curGen); err != nil {
					return err
				}
				if err := bumpTurnSummariesTx(ctx, tx, d.Key, s.machine); err != nil {
					return err
				}
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE outbox SET source_generation = ? WHERE id = ? AND source_generation = ?`,
			nextGen, d.ID, d.BeforeGeneration)
		return err
	})
	if err == nil && realigned {
		return ErrConversationChanged
	}
	return err
}

// Delete is a remote delete waiting in the outbox.
type Delete struct {
	ID int64
	Key
	BeforeGeneration int64
	OwnerOnly        bool
	Owner            string
}

// OutboxPending reports whether d is still queued in outbox at the exact
// BeforeGeneration and owner_only snapshot previously read by Outbox.
func (s *Store) OutboxPending(ctx context.Context, d Delete) (bool, error) {
	ownerOnly := 0
	if d.OwnerOnly {
		ownerOnly = 1
	}
	var ok bool
	err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM outbox o
		LEFT JOIN sessions s ON s.engine = o.engine AND s.native_id = o.native_id
		WHERE o.id = ? AND o.kind = 'delete' AND o.source_generation = ? AND o.owner_only = ?
		  AND (? = 0 OR COALESCE(s.owner, '') = ?)
	)`, d.ID, d.BeforeGeneration, ownerOnly, ownerOnly, d.Owner).Scan(&ok)
	return ok, err
}

// Outbox returns the remote deletes to run, oldest first.
func (s *Store) Outbox(ctx context.Context) ([]Delete, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT o.id, o.engine, o.native_id, o.source_generation, o.owner_only, COALESCE(s.owner, '')
		FROM outbox o
		LEFT JOIN sessions s ON s.engine = o.engine AND s.native_id = o.native_id
		WHERE o.kind = 'delete'
		ORDER BY o.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Delete
	for rows.Next() {
		var d Delete
		var ownerOnly int
		if err = rows.Scan(&d.ID, &d.Engine, &d.NativeID, &d.BeforeGeneration, &ownerOnly, &d.Owner); err != nil {
			return nil, err
		}
		d.OwnerOnly = ownerOnly != 0
		out = append(out, d)
	}
	return out, rows.Err()
}

// Deleted records that the Sink ran a delete. The delete took the session's row and
// events there, so the session starts again as unuploaded: anything uploaded between
// the delete being queued and run is gone too.
func (s *Store) Deleted(ctx context.Context, d Delete) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM outbox WHERE id = ? AND source_generation = ?`, d.ID, d.BeforeGeneration)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			// A newer replacement bumped this outbox row's generation while the
			// older delete was in flight; keep it queued for the next pass.
			return nil
		}
		_, err = tx.ExecContext(ctx, `UPDATE sessions SET uploaded_seq = 0,
			row_dirty = CASE WHEN excluded = 0 THEN row_dirty + 1 ELSE row_dirty END
			WHERE engine = ? AND native_id = ?`, d.Engine, d.NativeID)
		return err
	})
}

// Dirty is a session with something to upload. Gen is the count of row changes the row
// was read at, and Uploaded the last event already sent.
type Dirty struct {
	Key
	Row       store.Session
	Uploaded  int64
	Gen       int64
	SourceGen int64
}

const dirtySessions = `SELECT ` + sessionColumns + `, uploaded_seq, row_dirty, source_generation, managed_reason,
		COALESCE((SELECT MAX(ts) FROM events WHERE engine = sessions.engine AND native_id = sessions.native_id), 0) FROM sessions
		WHERE row_dirty > 0 AND excluded = 0 AND cwd <> ''`

func (s *Store) scanDirty(row scanner) (Dirty, error) {
	var d Dirty
	var started, updated, activity int64
	var archived int
	r := &d.Row
	if err := row.Scan(&r.Engine, &r.NativeID, &r.CWD, &r.Parent, &r.Title, &started, &updated, &r.Model, &r.Effort, &r.ManagedID, &r.State, &r.Status, &r.Owner, &r.Workspace, &r.WorkspaceID, &archived, &r.ParentThreadID, &r.AgentPath, &r.ProjectID, &r.ProjectName, &r.ProjectPath, &r.IsWorktree, &r.CustomTitle, &d.Uploaded, &d.Gen, &d.SourceGen, &r.IncompleteReason, &activity); err != nil {
		return d, err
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
	return d, nil
}

// Dirty returns the sessions whose row or events changed since they were uploaded. The
// row's status is the managed status only.
func (s *Store) Dirty(ctx context.Context) ([]Dirty, error) {
	rows, err := s.readDB.QueryContext(ctx, dirtySessions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Dirty
	for rows.Next() {
		d, err := s.scanDirty(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DirtySession returns a fresh Dirty snapshot for one session if it is still
// dirty and eligible for upload.
func (s *Store) DirtySession(ctx context.Context, key Key) (Dirty, bool, error) {
	d, err := s.scanDirty(s.readDB.QueryRowContext(ctx, dirtySessions+` AND engine = ? AND native_id = ?`, key.Engine, key.NativeID))
	if errors.Is(err, sql.ErrNoRows) {
		return d, false, nil
	}
	return d, err == nil, err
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

// UploadedWithImageBackfill atomically advances the session's upload cursor
// and enqueues image-history backfill when required (either because a
// concurrent repair bumped image-history-gen while a missing image was uploaded,
// or because an old gateway replica was observed during an active image repair
// pass). Doing both in one SQLite transaction ensures the upload cursor never
// advances without durably queuing the follow-up repair.
func (s *Store) UploadedWithImageBackfill(ctx context.Context, d Dirty, seq int64, clean, sentMissing bool, beforeGen int64, hadOldReplica bool, expectedNativeGen int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if expectedNativeGen >= 0 {
			var curGen int64
			err := tx.QueryRowContext(ctx, `SELECT source_generation FROM sessions WHERE engine = ? AND native_id = ?`, d.Engine, d.NativeID).Scan(&curGen)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && curGen != expectedNativeGen) {
				return ErrConversationChanged
			}
			if err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE sessions SET uploaded_seq = max(uploaded_seq, ?3),
				row_dirty = CASE WHEN ?4 AND row_dirty = ?5 THEN 0 ELSE row_dirty END
			WHERE engine = ?1 AND native_id = ?2`, d.Engine, d.NativeID, seq, clean, d.Gen); err != nil {
			return err
		}
		key := d.Engine + ":" + d.NativeID
		needBump := false
		if sentMissing {
			var afterGen int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM result_outbox WHERE session=? AND turn_id='' AND kind='image-history-gen'),0)`, key).Scan(&afterGen); err != nil {
				return err
			}
			if afterGen != beforeGen {
				needBump = true
			}
		}
		if !needBump && hadOldReplica {
			var pending bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM result_outbox WHERE session='' AND turn_id='' AND kind='image-repair-pending' AND revision>=?)`,
				turnresult.ImageValidationVersion).Scan(&pending); err != nil {
				return err
			}
			if pending {
				needBump = true
			}
		}
		if needBump {
			return bumpImageHistoryTx(ctx, tx, key)
		}
		return nil
	})
}
