package local

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

// RecordManaged notes which managed session runs this native session, and its status.
func (s *Store) RecordManaged(ctx context.Context, key Key, managedID, status, reason, name string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (engine, native_id, managed_id, status, managed_reason, managed_title, row_dirty)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, 1)
		ON CONFLICT (engine, native_id) DO UPDATE SET managed_id = excluded.managed_id, status = excluded.status,
			managed_reason = excluded.managed_reason, managed_title = excluded.managed_title, row_dirty = row_dirty + 1
		WHERE sessions.managed_id <> excluded.managed_id OR sessions.status <> excluded.status
			OR sessions.managed_reason <> excluded.managed_reason OR sessions.managed_title <> excluded.managed_title`,
		key.Engine, key.NativeID, managedID, status, reason, name)
	return err
}

// SetTitle stores the chosen name separately from the next collected CLI title.
func (s *Store) SetTitle(ctx context.Context, key Key, title string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE sessions SET custom_title = ?, row_dirty = row_dirty + 1
		WHERE engine = ? AND native_id = ? AND excluded = 0 AND cwd <> ''`, title, key.Engine, key.NativeID)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 0 {
		return err
	}
	return ErrSessionNotCollected
}

// SetArchived puts a session away or brings it back and marks the row for upload, so the
// Sink sees the new flag. A session that was never collected cannot be archived here.
func (s *Store) SetArchived(ctx context.Context, key Key, archived bool) error {
	tag, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET archived = ?, row_dirty = row_dirty + 1 WHERE engine = ? AND native_id = ?`,
		archived, key.Engine, key.NativeID)
	if err != nil {
		return err
	}
	n, err := tag.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("no session %s:%s in the local store", key.Engine, key.NativeID)
	}
	return nil
}

// SetOwner marks a session's content as kept by a host, such as "senate", which calls
// it once it has the session's native ID. From then on the Sink gets the session's row
// and no events. What was uploaded before is removed through the outbox, which also
// covers the moments between the CLI starting and the host marking it. An empty owner
// gives the session back.
func (s *Store) SetOwner(ctx context.Context, engineID, nativeID, owner string) error {
	key := Key{engineID, nativeID}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var have string
		var oldGen int64
		err := tx.QueryRowContext(ctx, `SELECT owner, source_generation FROM sessions WHERE engine = ? AND native_id = ?`, engineID, nativeID).Scan(&have, &oldGen)
		if err == nil && have == owner {
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		hadRow := err == nil
		var newGen int64
		if owner != "" {
			if err = tx.QueryRowContext(ctx, `
				INSERT INTO sessions (engine, native_id, owner, row_dirty, source_generation) VALUES (?1, ?2, ?3, 1, 1)
				ON CONFLICT (engine, native_id) DO UPDATE SET owner = excluded.owner, row_dirty = row_dirty + 1, source_generation = source_generation + 1
				RETURNING source_generation`,
				engineID, nativeID, owner).Scan(&newGen); err != nil {
				return err
			}
			if hadRow {
				if _, err = tx.ExecContext(ctx, `UPDATE conversation_native SET source_generation = ?
					WHERE engine = ? AND native_id = ? AND source_generation = ?`,
					newGen, engineID, nativeID, oldGen); err != nil {
					return err
				}
			}
			return queueOwnerDelete(ctx, tx, key, newGen)
		}
		if err = tx.QueryRowContext(ctx, `
			INSERT INTO sessions (engine, native_id, owner, row_dirty, source_generation) VALUES (?1, ?2, '', 1, 1)
			ON CONFLICT (engine, native_id) DO UPDATE SET owner = '', row_dirty = row_dirty + 1, source_generation = source_generation + 1, uploaded_seq = 0
			RETURNING source_generation`,
			engineID, nativeID).Scan(&newGen); err != nil {
			return err
		}
		if hadRow {
			if _, err = tx.ExecContext(ctx, `UPDATE conversation_native SET source_generation = ?
				WHERE engine = ? AND native_id = ? AND source_generation = ?`,
				newGen, engineID, nativeID, oldGen); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `
			DELETE FROM outbox WHERE kind = 'delete' AND engine = ?1 AND native_id = ?2 AND owner_only = 1`,
			engineID, nativeID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `
			UPDATE outbox SET source_generation = MAX(source_generation, ?3)
			WHERE kind = 'delete' AND engine = ?1 AND native_id = ?2 AND owner_only = 0`,
			engineID, nativeID, newGen); err != nil {
			return err
		}
		if hadRow && have != "" {
			// Ownership returned to this machine after a takeover deleted the
			// remote session; re-queue known turns from summary-missing,
			// result_assets, and turn_completions (including upload_ref matches)
			// so gateway summaries and late-file recovery resume even if an
			// older daemon pruned summary-missing or managed_id moved on.
			nativeKey := engineID + ":" + nativeID
			uploadRef := store.Ref{Machine: s.machine, Engine: engineID, NativeID: nativeID}.String()
			var managedID string
			_ = tx.QueryRowContext(ctx, `SELECT managed_id FROM sessions WHERE engine = ? AND native_id = ?`, engineID, nativeID).Scan(&managedID)
			if _, err = tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision)
				SELECT DISTINCT session, turn_id, 'summary', ?1 FROM (
					SELECT session, turn_id FROM result_outbox
					WHERE kind = 'summary-missing' AND turn_id <> '' AND (
						session = ?2
						OR (?3 <> '' AND session = ?3)
						OR session IN (SELECT conversation FROM conversation_native WHERE engine = ?4 AND native_id = ?5)
						OR session IN (SELECT session FROM turn_completions WHERE source = '' AND upload_ref <> '' AND (upload_ref = ?6 OR upload_ref = machine || ':' || ?2))
					)
					UNION
					SELECT session, turn_id FROM result_assets
					WHERE turn_id <> '' AND (
						session = ?2
						OR (?3 <> '' AND session = ?3)
						OR session IN (SELECT conversation FROM conversation_native WHERE engine = ?4 AND native_id = ?5)
						OR session IN (SELECT session FROM turn_completions WHERE source = '' AND upload_ref <> '' AND (upload_ref = ?6 OR upload_ref = machine || ':' || ?2))
					)
					UNION
					SELECT session, turn_id FROM turn_completions
					WHERE source = '' AND upload_ref <> '' AND turn_id <> '' AND (
						upload_ref = ?6
						OR upload_ref = machine || ':' || ?2
						OR session = ?2
						OR (?3 <> '' AND session = ?3)
						OR session IN (SELECT conversation FROM conversation_native WHERE engine = ?4 AND native_id = ?5)
					)
				) AS src WHERE true
				ON CONFLICT(session,turn_id,kind) DO UPDATE SET revision=MAX(result_outbox.revision+1, excluded.revision)`,
				time.Now().UnixNano(), nativeKey, managedID, engineID, nativeID, uploadRef); err != nil {
				return err
			}
		}
		return nil
	})
}

const sessionColumns = `engine, native_id, cwd, parent, title, started, updated, model, effort, managed_id, state, status, owner, workspace, workspace_id, archived, coalesce(json_extract(meta, '$.parent_thread_id'), ''), coalesce(json_extract(meta, '$.agent_path'), ''), coalesce(json_extract(meta, '$.project_id'), ''), coalesce(json_extract(meta, '$.project_name'), ''), coalesce(json_extract(meta, '$.project_path'), ''), coalesce(json_extract(meta, '$.is_worktree'), 0), custom_title`

func (s *Store) scan(row scanner) (store.Session, error) {
	var out store.Session
	var started, updated int64
	var archived int
	err := row.Scan(&out.Engine, &out.NativeID, &out.CWD, &out.Parent, &out.Title, &started, &updated, &out.Model, &out.Effort, &out.ManagedID, &out.State, &out.Status, &out.Owner, &out.Workspace, &out.WorkspaceID, &archived, &out.ParentThreadID, &out.AgentPath, &out.ProjectID, &out.ProjectName, &out.ProjectPath, &out.IsWorktree, &out.CustomTitle)
	if err != nil {
		return out, err
	}
	out.Archived = archived != 0
	out.Machine = s.machine
	out.Address = out.Ref.String()
	if out.CustomTitle != "" {
		out.Title = out.CustomTitle
	}
	out.Status = store.NormalizeStatus(out.Status)
	out.Updated = fromNano(updated)
	if started != 0 {
		at := fromNano(started)
		out.Started = &at
	}
	return out, nil
}

// withStatus works out the status of a session that oneagent does not run.
func withStatus(row store.Session) store.Session {
	if row.Status == "" {
		row.Status = store.CollectedStatus(row.State, row.Updated, time.Now())
	}
	if row.Status == store.StatusIncomplete && row.IncompleteReason == "" {
		row.IncompleteReason = store.CollectedReason(row.State, row.Updated, time.Now())
	}
	return row
}

// ListSessions returns the collected sessions, newest first. The machine is ignored:
// everything here is this machine's.
func (s *Store) ListSessions(ctx context.Context, _ string, limit int) ([]store.Session, error) {
	query := `SELECT ` + sessionColumns + ` FROM sessions
		WHERE excluded = 0 AND cwd <> '' AND parent = '' ORDER BY updated DESC`
	args := []any{}
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []store.Session{}
	for rows.Next() {
		row, err := s.scan(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, withStatus(row))
	}
	return sessions, rows.Err()
}

// ListSessionsRefs returns the named collected sessions. A ref with no listed
// session is absent, not an error: the conversation may have been excluded or
// archived since the caller last saw it.
func (s *Store) ListSessionsRefs(ctx context.Context, refs []store.Ref) ([]store.Session, error) {
	sessions := make([]store.Session, 0, len(refs))
	for _, ref := range refs {
		if ref.NativeID == "" {
			continue
		}
		row, err := s.GetSession(ctx, ref)
		if errors.Is(err, ErrSessionNotCollected) {
			continue
		}
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, row)
	}
	return sessions, nil
}

// SearchSessions finds sessions whose title, message text or tool output contains
// the query, newest first. It is a linear scan; the index on (engine, native_id)
// keeps each session's events together.
func (s *Store) SearchSessions(ctx context.Context, opts store.SearchOptions) ([]store.Session, error) {
	query := `SELECT ` + sessionColumns + ` FROM sessions s
		WHERE excluded = 0 AND cwd <> '' AND parent = ''
		AND (? = '' OR engine = ?)
		AND (? = '' OR cwd = ? OR instr(cwd, ?) = 1)
		AND (instr(lower(COALESCE(NULLIF(managed_title, ''), NULLIF(custom_title, ''), title)), lower(?)) > 0 OR EXISTS (
			SELECT 1 FROM events e WHERE e.engine = s.engine AND e.native_id = s.native_id
			AND (instr(lower(e.text), lower(?)) > 0 OR instr(lower(e.output), lower(?)) > 0)))
		ORDER BY updated DESC`
	prefix := strings.TrimSuffix(opts.CWD, "/") + "/"
	if opts.CWD == "" {
		prefix = ""
	}
	args := []any{opts.Engine, opts.Engine, opts.CWD, opts.CWD, prefix, opts.Query, opts.Query, opts.Query}
	if opts.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, opts.Limit)
	}
	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []store.Session{}
	for rows.Next() {
		row, err := s.scan(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, withStatus(row))
	}
	return sessions, rows.Err()
}

// GetSession returns one collected session. The ref's machine is ignored.
func (s *Store) GetSession(ctx context.Context, ref store.Ref) (store.Session, error) {
	row, _, err := s.GetSessionWithGen(ctx, ref)
	return row, err
}

// GetSessionWithGen atomically returns one collected session alongside its
// current source_generation so callers do not race a concurrent SetOwner or
// replacement between separate reads.
func (s *Store) GetSessionWithGen(ctx context.Context, ref store.Ref) (store.Session, int64, error) {
	var out store.Session
	var started, updated, srcGen int64
	var archived int
	err := s.readDB.QueryRowContext(ctx, `SELECT `+sessionColumns+`, source_generation FROM sessions
		WHERE excluded = 0 AND cwd <> '' AND engine = ? AND native_id = ?`, ref.Engine, ref.NativeID).Scan(
		&out.Engine, &out.NativeID, &out.CWD, &out.Parent, &out.Title, &started, &updated, &out.Model, &out.Effort, &out.ManagedID, &out.State, &out.Status, &out.Owner, &out.Workspace, &out.WorkspaceID, &archived, &out.ParentThreadID, &out.AgentPath, &out.ProjectID, &out.ProjectName, &out.ProjectPath, &out.IsWorktree, &out.CustomTitle, &srcGen)
	if errors.Is(err, sql.ErrNoRows) {
		return out, 0, fmt.Errorf("%s:%s: %w", ref.Engine, ref.NativeID, ErrSessionNotCollected)
	}
	if err != nil {
		return out, 0, err
	}
	out.Archived = archived != 0
	if out.CustomTitle != "" {
		out.Title = out.CustomTitle
	}
	out.Machine = s.machine
	out.Address = out.Ref.String()
	out.Status = store.NormalizeStatus(out.Status)
	out.Updated = fromNano(updated)
	if started != 0 {
		at := fromNano(started)
		out.Started = &at
	}
	return withStatus(out), srcGen, nil
}
