package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// Commit writes a step.
func (s *Store) Commit(ctx context.Context, key Key, step Step) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var prevCWD string
		if err := tx.QueryRowContext(ctx, `SELECT cwd FROM sessions WHERE engine = ? AND native_id = ?`, key.Engine, key.NativeID).Scan(&prevCWD); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := commitStep(ctx, tx, key, step); err != nil {
			return err
		}
		if prevCWD != "" && step.Meta.CWD != "" && filepath.Clean(prevCWD) != filepath.Clean(step.Meta.CWD) {
			return s.invalidateRelativeAssetsOnCWDChangeTx(ctx, tx, key, prevCWD)
		}
		return nil
	})
}

// SessionStep retains each file's checkpoint alongside the events it covers.
type SessionStep struct {
	Key  Key
	Step Step
}

// CommitBatch commits ordered steps from multiple sessions together.
func (s *Store) CommitBatch(ctx context.Context, steps []SessionStep) error {
	if len(steps) == 0 {
		return nil
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, item := range steps {
			if err := commitStep(ctx, tx, item.Key, item.Step); err != nil {
				return err
			}
		}
		return nil
	})
}

func commitStep(ctx context.Context, tx *sql.Tx, key Key, step Step) error {
	meta, err := json.Marshal(step.Meta)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
			INSERT INTO sessions (engine, native_id, path, size, mtime, read_offset, meta, excluded, cwd, parent, title, model, effort, state, started, updated, row_dirty, workspace, workspace_id, source_stamp, source_missing)
			VALUES (?1, ?2, ?3, CASE WHEN ?16 THEN ?4 ELSE 0 END, CASE WHEN ?16 THEN ?5 ELSE 0 END, ?6, ?7, 0, ?8, ?9, ?10, ?11, ?12, ?13, ?14, ?15, 1, ?17, ?18, COALESCE(?19, X''), 0)
			ON CONFLICT (engine, native_id) DO UPDATE SET
				path = excluded.path, read_offset = excluded.read_offset, meta = excluded.meta, excluded = 0,
				source_stamp = excluded.source_stamp, source_missing = 0,
				size = CASE WHEN ?16 THEN excluded.size ELSE sessions.size END,
				mtime = CASE WHEN ?16 THEN excluded.mtime ELSE sessions.mtime END,
				cwd = excluded.cwd, parent = excluded.parent, workspace = excluded.workspace, workspace_id = excluded.workspace_id, title = excluded.title,
				model = excluded.model, effort = excluded.effort,
				state = excluded.state, started = excluded.started, updated = excluded.updated,
				row_dirty = sessions.row_dirty + 1`,
		key.Engine, key.NativeID, step.Path, step.Size, nano(step.ModTime), step.Offset, string(meta),
		step.Meta.CWD, step.Parent, step.Meta.Title, step.Meta.Model, step.Meta.Effort, step.Meta.State,
		nano(step.Meta.Started), nano(step.Updated), step.Complete, step.Workspace, step.WorkspaceID, step.Stamp)
	if err != nil {
		return err
	}
	if len(step.Events) != 0 {
		insert, err := tx.PrepareContext(ctx, `
				INSERT INTO events (engine, native_id, file_offset, idx, ts, turn, turn_id, type, text, tool, call_id, kind, command, path, pattern, old_text, new_text, stream_id, input, output, output_bytes, is_error, summary, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, usage_id, native_message_id, client_message_id)
				VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14, ?15, ?16, ?17, ?18, ?19, ?20, ?21, ?22, ?23, ?24, ?25, ?26, ?27, ?28, ?29, ?30, ?31)
				ON CONFLICT (engine, native_id, file_offset, idx) DO NOTHING`)
		if err != nil {
			return err
		}
		defer insert.Close()
		for _, event := range step.Events {
			e := event.Event
			var usageModel string
			var inTokens, outTokens, cacheRead, cacheWrite int64
			if e.Usage != nil {
				usageModel, inTokens, outTokens, cacheRead, cacheWrite = e.Usage.Model, e.Usage.Input, e.Usage.Output, e.Usage.CacheRead, e.Usage.CacheWrite
			}
			if _, err = insert.ExecContext(ctx, key.Engine, key.NativeID, event.Offset, event.Index, nano(e.Time),
				e.Turn, e.TurnID, e.Type, e.Text, e.Tool, e.CallID, e.Kind, e.Command, e.Path, e.Pattern,
				e.OldText, e.NewText, e.StreamID, string(e.Input), e.Output, e.OutputBytes, e.IsError, e.Summary,
				usageModel, inTokens, outTokens, cacheRead, cacheWrite, e.UsageID, e.NativeMessageID, e.ClientMessageID); err != nil {
				return err
			}
		}
	}
	linked := false
	for _, link := range step.MessageLinks {
		result, err := tx.ExecContext(ctx, `UPDATE events SET client_message_id = ?
			WHERE engine = ? AND native_id = ? AND file_offset = ? AND idx = ?
			AND type = 'user' AND client_message_id = ''`,
			link.ClientMessageID, key.Engine, key.NativeID, link.Offset, link.Index)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		linked = linked || n > 0
	}
	if linked {
		_, err = tx.ExecContext(ctx, `UPDATE sessions SET client_message_revision = client_message_revision + 1
			WHERE engine = ? AND native_id = ?`, key.Engine, key.NativeID)
	}
	return err
}

// CommitReplacement atomically switches the native history. Parsing is done
// before taking the write lock; next reads the staged batches until io.EOF.
func (s *Store) CommitReplacement(ctx context.Context, key Key, next func() (Step, error)) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := backfillNativeAssetSourcesTx(ctx, tx, key, nil); err != nil {
			return err
		}
		snap, err := s.snapshotNativeAssetsTx(ctx, tx, key)
		if err != nil {
			return err
		}
		newGen, err := resetNativeMedia(ctx, tx, key, false)
		if err != nil {
			return err
		}
		if err := forget(ctx, tx, key, false, newGen); err != nil {
			return err
		}
		if err := bumpTurnSummariesTx(ctx, tx, key, s.machine); err != nil {
			return err
		}
		var newEvents []store.Event
		for {
			step, err := next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			if err = commitStep(ctx, tx, key, step); err != nil {
				return err
			}
			for _, ev := range step.Events {
				if eventMayHaveImage(ev.Event) {
					newEvents = append(newEvents, ev)
				}
			}
		}
		return remapNativeAssetsTx(ctx, tx, key, snap, newEvents)
	})
}

func bumpTurnSummariesTx(ctx context.Context, tx *sql.Tx, key Key, machine string) error {
	now := time.Now().UnixNano()
	ref := store.Ref{Machine: machine, Engine: key.Engine, NativeID: key.NativeID}
	// Bump any already-pending summary outbox rows for this session so an
	// in-flight upload holding the old revision cannot delete the refreshed job.
	if _, err := tx.ExecContext(ctx, `UPDATE result_outbox
		SET revision = MAX(revision + 1, ?1)
		WHERE kind = 'summary' AND (
			session = ?2
			OR session IN (SELECT managed_id FROM sessions WHERE engine = ?3 AND native_id = ?4 AND managed_id <> '')
			OR session IN (SELECT conversation FROM conversation_native WHERE engine = ?3 AND native_id = ?4)
		)`, now, key.Engine+":"+key.NativeID, key.Engine, key.NativeID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO result_outbox(session,turn_id,kind,revision)
		SELECT session,turn_id,'summary',MAX(finished, ?1) FROM turn_completions WHERE source='' AND upload_ref=?2
		ON CONFLICT(session,turn_id,kind) DO UPDATE SET revision=MAX(result_outbox.revision+1, excluded.revision)`,
		now, ref.String())
	return err
}

func resetNativeMedia(ctx context.Context, tx *sql.Tx, key Key, clearAssets bool) (int64, error) {
	ref := key.Engine + ":" + key.NativeID
	if _, err := tx.ExecContext(ctx, `DELETE FROM conversation_media WHERE ref = ?`, ref); err != nil {
		return 0, err
	}
	if clearAssets {
		if _, err := tx.ExecContext(ctx, `DELETE FROM result_assets WHERE session = ? AND artifact = 0`, ref); err != nil {
			return 0, err
		}
	}
	var newGen int64
	err := tx.QueryRowContext(ctx, `UPDATE sessions SET source_generation = source_generation + 1 WHERE engine = ? AND native_id = ? RETURNING source_generation`, key.Engine, key.NativeID).Scan(&newGen)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return newGen, err
}

// forget deletes a session's events and, when the session was ever stored, queues the
// same deletion for the Sink. A session that never got past a placeholder cannot have
// reached it.
func forget(ctx context.Context, tx *sql.Tx, key Key, clearConversation bool, beforeGen int64) error {
	var stored bool
	err := tx.QueryRowContext(ctx, `SELECT cwd <> '' FROM sessions WHERE engine = ? AND native_id = ?`, key.Engine, key.NativeID).Scan(&stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM events WHERE engine = ? AND native_id = ?`, key.Engine, key.NativeID); err != nil {
		return err
	}
	if clearConversation {
		if err = clearCollectedConversation(ctx, tx, key); err != nil {
			return err
		}
	}
	if stored {
		return queueDelete(ctx, tx, key, beforeGen)
	}
	// If a remote delete is already pending (for example a repeated Exclude
	// after cwd was cleared, or Exclude on a placeholder with an owner-only
	// delete), align its before-generation and clear owner_only so releasing
	// ownership later cannot cancel an explicit exclusion.
	_, err = tx.ExecContext(ctx, `UPDATE outbox SET source_generation = MAX(source_generation, ?3), owner_only = 0
		WHERE kind = 'delete' AND engine = ?1 AND native_id = ?2`,
		key.Engine, key.NativeID, beforeGen)
	return err
}

// queueDelete adds a remote delete unless one is already waiting: it covers everything
// uploaded so far, and the uploader runs the outbox before it uploads anything.
func queueDelete(ctx context.Context, tx *sql.Tx, key Key, beforeGen int64) error {
	res, err := tx.ExecContext(ctx, `
		UPDATE outbox SET source_generation = MAX(source_generation, ?3), owner_only = 0
		WHERE kind = 'delete' AND engine = ?1 AND native_id = ?2`,
		key.Engine, key.NativeID, beforeGen)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO outbox (kind, engine, native_id, source_generation, owner_only)
		VALUES ('delete', ?1, ?2, ?3, 0)`,
		key.Engine, key.NativeID, beforeGen)
	return err
}

// queueOwnerDelete records a remote delete caused solely by setting a non-empty
// session owner. If a replacement/exclusion delete is already queued, it keeps
// owner_only = 0 so releasing ownership later cannot cancel a real replacement.
func queueOwnerDelete(ctx context.Context, tx *sql.Tx, key Key, beforeGen int64) error {
	res, err := tx.ExecContext(ctx, `
		UPDATE outbox SET source_generation = MAX(source_generation, ?3)
		WHERE kind = 'delete' AND engine = ?1 AND native_id = ?2`,
		key.Engine, key.NativeID, beforeGen)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO outbox (kind, engine, native_id, source_generation, owner_only)
		VALUES ('delete', ?1, ?2, ?3, 1)`,
		key.Engine, key.NativeID, beforeGen)
	return err
}

// Replace starts a session over because its file was replaced: the events go, the Sink
// is told to drop them, and the file is read again from the start.
func (s *Store) Replace(ctx context.Context, key Key) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := backfillNativeAssetSourcesTx(ctx, tx, key, nil); err != nil {
			return err
		}
		newGen, err := resetNativeMedia(ctx, tx, key, false)
		if err != nil {
			return err
		}
		if err := forget(ctx, tx, key, true, newGen); err != nil {
			return err
		}
		if err := bumpTurnSummariesTx(ctx, tx, key, s.machine); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE sessions SET read_offset = 0, size = 0, mtime = 0, meta = '{}', excluded = 0, source_stamp = X'', source_missing = 0, row_dirty = row_dirty + 1
			WHERE engine = ? AND native_id = ?`, key.Engine, key.NativeID)
		return err
	})
}

// Exclude treats a session in an excluded directory like a replaced one, and keeps
// only enough to skip its file until it changes: the path, the stat, and the directory.
func (s *Store) Exclude(ctx context.Context, key Key, p Progress) error {
	meta, err := json.Marshal(engine.SessionMeta{CWD: p.Meta.CWD})
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		newGen, err := resetNativeMedia(ctx, tx, key, true)
		if err != nil {
			return err
		}
		if err := forget(ctx, tx, key, true, newGen); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO sessions (engine, native_id, path, size, mtime, meta, excluded) VALUES (?1, ?2, ?3, ?4, ?5, ?6, 1)
			ON CONFLICT (engine, native_id) DO UPDATE SET
				path = excluded.path, size = excluded.size, mtime = excluded.mtime, meta = excluded.meta, excluded = 1,
				read_offset = 0, cwd = '', title = '', model = '', effort = '', state = '', started = 0, row_dirty = 0, source_stamp = X'', source_missing = 0`,
			key.Engine, key.NativeID, p.Path, p.Size, nano(p.ModTime), string(meta))
		return err
	})
}
