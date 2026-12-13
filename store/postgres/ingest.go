package postgres

import (
	"context"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/jackc/pgx/v5"
)

// WriteBatch stores a session's metadata and new events in one transaction, so the
// caller can advance its offset only after a commit. A retry after a lost
// acknowledgement changes nothing, because events are keyed by file position.
func (s *Store) WriteBatch(ctx context.Context, row store.Session, events []store.Event) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	_, err = tx.Exec(ctx, `
		INSERT INTO sessions (machine, engine, native_id, cwd, parent, title, started_at, updated_at, state, model, effort, managed_id, status, owner, workspace, workspace_id, archived, parent_thread_id, agent_path, project_id, project_name, project_path, custom_title, activity_at, incomplete_reason)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, NULLIF($12::text, ''), NULLIF($13::text, ''), $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $25, $26)
		ON CONFLICT (machine, engine, native_id) DO UPDATE SET
			cwd = EXCLUDED.cwd,
			parent = EXCLUDED.parent,
			parent_thread_id = EXCLUDED.parent_thread_id,
			agent_path = EXCLUDED.agent_path,
			project_id = EXCLUDED.project_id,
			project_name = EXCLUDED.project_name,
			project_path = EXCLUDED.project_path,
			workspace = EXCLUDED.workspace,
			workspace_id = EXCLUDED.workspace_id,
			archived = EXCLUDED.archived,
			state = EXCLUDED.state,
			model = EXCLUDED.model,
			effort = EXCLUDED.effort,
			managed_id = EXCLUDED.managed_id,
			status = EXCLUDED.status,
			incomplete_reason = EXCLUDED.incomplete_reason,
			owner = EXCLUDED.owner,
			title = CASE WHEN EXCLUDED.title <> '' AND ($24 OR sessions.title = '' OR sessions.title = sessions.cwd)
				THEN EXCLUDED.title ELSE sessions.title END,
			custom_title = CASE WHEN $24 OR EXCLUDED.custom_title <> '' THEN EXCLUDED.custom_title ELSE sessions.custom_title END,
			activity_at = COALESCE(EXCLUDED.activity_at, sessions.activity_at),
			started_at = COALESCE(sessions.started_at, EXCLUDED.started_at),
			updated_at = GREATEST(sessions.updated_at, EXCLUDED.updated_at)`,
		row.Machine, row.Engine, row.NativeID, clean(row.CWD), clean(row.Parent), clean(row.Title), row.Started, row.Updated, row.State,
		clean(row.Model), clean(row.Effort), row.ManagedID, row.Status, clean(row.Owner), clean(row.Workspace), clean(row.WorkspaceID), row.Archived, clean(row.ParentThreadID), clean(row.AgentPath), clean(row.ProjectID), clean(row.ProjectName), clean(row.ProjectPath), clean(row.CustomTitle), row.TitleSynced, nullTime(row.Activity), clean(row.IncompleteReason))
	if err != nil {
		return err
	}
	if err = syncWorkspace(ctx, tx, row.Machine, row.WorkspaceID, row.Workspace, row.CWD, nil); err != nil {
		return err
	}
	batch := &pgx.Batch{}
	for _, event := range events {
		e := event.Event
		usage := []any{"", int64(0), int64(0), int64(0), int64(0)}
		if e.Usage != nil {
			usage = []any{e.Usage.Model, e.Usage.Input, e.Usage.Output, e.Usage.CacheRead, e.Usage.CacheWrite}
		}
		batch.Queue(`
			INSERT INTO events (machine, engine, native_id, file_offset, idx, ts, turn, turn_id, type, body, tool, call_id, kind, command, path, pattern, old_text, new_text, stream_id, input, output, output_bytes, is_error, summary, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, usage_id, native_message_id, parts)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, COALESCE($32::jsonb, 'null'::jsonb))
			ON CONFLICT (machine, engine, native_id, file_offset, idx) DO UPDATE
			SET parts=EXCLUDED.parts WHERE EXCLUDED.parts <> 'null'::jsonb AND events.parts IS DISTINCT FROM EXCLUDED.parts`,
			append(append([]any{
				row.Machine, row.Engine, row.NativeID, event.Offset, event.Index, nullTime(e.Time), e.Turn, clean(e.TurnID), e.Type,
				clean(e.Text), clean(e.Tool), clean(e.CallID), clean(e.Kind), clean(e.Command), clean(e.Path), clean(e.Pattern),
				clean(e.OldText), clean(e.NewText), clean(e.StreamID), clean(string(e.Input)), clean(e.Output), e.OutputBytes, e.IsError, clean(e.Summary),
			}, append(usage, e.UsageID)...), clean(e.NativeMessageID), e.Parts)...)
	}
	if batch.Len() > 0 {
		if err = tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE sessions SET transcript_indexed=false
			WHERE machine=$1 AND engine=$2 AND native_id=$3 AND transcript_indexed`, row.Machine, row.Engine, row.NativeID); err != nil {
			return err
		}
	}
	kind := "transcript"
	for _, event := range events {
		if len(event.Event.Parts) > 0 {
			kind = "revision"
			break
		}
	}
	if _, err = tx.Exec(ctx, notifyStream, kind, row.Ref.String()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeleteSession removes a session and its events. The session was excluded, or its
// file was replaced.
func (s *Store) DeleteSession(ctx context.Context, ref store.Ref) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// Use the same lock order as ingest and transcript-index rebuilds.
	if _, err = tx.Exec(ctx, `SELECT 1 FROM sessions WHERE machine=$1 AND engine=$2 AND native_id=$3 FOR UPDATE`,
		ref.Machine, ref.Engine, ref.NativeID); err != nil {
		return err
	}
	for _, table := range []string{"events", "turn_images", "turn_result_summaries", "sessions"} {
		if _, err = tx.Exec(ctx, "DELETE FROM "+table+" WHERE machine = $1 AND engine = $2 AND native_id = $3", ref.Machine, ref.Engine, ref.NativeID); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, notifyStream, "transcript", ref.String()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
