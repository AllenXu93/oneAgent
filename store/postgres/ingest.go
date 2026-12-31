package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/jackc/pgx/v5"
)

func cleanParts(parts []engine.MessagePart) []engine.MessagePart {
	if len(parts) == 0 {
		return parts
	}
	var out []engine.MessagePart
	for i, p := range parts {
		ct := clean(p.Text)
		cid := clean(p.AttachmentID)
		cs := clean(p.Status)
		drop := p.Type == "text" && p.Text != "" && ct == ""
		if drop || ct != p.Text || cid != p.AttachmentID || cs != p.Status {
			if out == nil {
				out = make([]engine.MessagePart, 0, len(parts))
				out = append(out, parts[:i]...)
			}
		}
		if out != nil {
			if drop {
				continue
			}
			p.Text = ct
			p.AttachmentID = cid
			p.Status = cs
			out = append(out, p)
		}
	}
	if out != nil {
		return out
	}
	return parts
}

func cleanEventForCompare(e engine.Event) engine.Event {
	e.Seq = 0
	e.DeltaSnapshot = false
	e.Imported = false
	e.TurnID = clean(e.TurnID)
	e.Text = clean(e.Text)
	e.Tool = clean(e.Tool)
	e.CallID = clean(e.CallID)
	e.Kind = clean(e.Kind)
	e.Command = clean(e.Command)
	e.Path = clean(e.Path)
	e.Pattern = clean(e.Pattern)
	e.OldText = clean(e.OldText)
	e.NewText = clean(e.NewText)
	e.StreamID = clean(e.StreamID)
	e.Input = json.RawMessage(clean(string(e.Input)))
	e.Output = clean(e.Output)
	e.Summary = clean(e.Summary)
	e.NativeMessageID = clean(e.NativeMessageID)
	return e
}

// WriteBatch stores a session's metadata and new events in one transaction, so the
// caller can advance its offset only after a commit. A retry after a lost
// acknowledgement changes nothing, because events are keyed by file position.
func (s *Store) WriteBatch(ctx context.Context, row store.Session, events []store.Event) error {
	_, err := s.WriteBatchWithRevision(ctx, row, events)
	return err
}

// WriteBatchWithRevision stores a session's metadata and events and reports
// whether any existing event was modified in place (or carries image parts) so
// live stream subscribers receive a revision notification.
func (s *Store) WriteBatchWithRevision(ctx context.Context, row store.Session, events []store.Event) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 7501002)), set_config('oneagent.summary_writer', 'v2', true)`, row.Ref.String()); err != nil {
		return false, err
	}
	var floor int64
	if err := tx.QueryRow(ctx, `SELECT min_generation FROM session_generation_floors
		WHERE machine = $1 AND engine = $2 AND native_id = $3`,
		row.Machine, row.Engine, row.NativeID).Scan(&floor); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	var existingGen int64
	var existingOwner, existingCWD string
	prevErr := tx.QueryRow(ctx, `SELECT source_generation, owner, cwd FROM sessions
		WHERE machine = $1 AND engine = $2 AND native_id = $3`,
		row.Machine, row.Engine, row.NativeID).Scan(&existingGen, &existingOwner, &existingCWD)
	if prevErr != nil && !errors.Is(prevErr, pgx.ErrNoRows) {
		return false, prevErr
	}
	remoteGen := floor
	if prevErr == nil && existingGen > remoteGen {
		remoteGen = existingGen
	}
	if row.SourceGeneration < remoteGen {
		return false, &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: existingOwner, OwnerKnown: prevErr == nil}
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO sessions (machine, engine, native_id, cwd, parent, title, started_at, updated_at, state, model, effort, managed_id, status, owner, workspace, workspace_id, archived, parent_thread_id, agent_path, project_id, project_name, project_path, custom_title, activity_at, incomplete_reason, source_generation, is_worktree)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, NULLIF($12::text, ''), NULLIF($13::text, ''), $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $25, $26, $27, $28)
		ON CONFLICT (machine, engine, native_id) DO UPDATE SET
			cwd = CASE WHEN EXCLUDED.cwd = '' THEN sessions.cwd ELSE EXCLUDED.cwd END,
			parent = EXCLUDED.parent,
			parent_thread_id = EXCLUDED.parent_thread_id,
			agent_path = EXCLUDED.agent_path,
			project_id = EXCLUDED.project_id,
			project_name = EXCLUDED.project_name,
			project_path = EXCLUDED.project_path,
			is_worktree = CASE WHEN EXCLUDED.cwd = '' THEN sessions.is_worktree ELSE EXCLUDED.is_worktree END,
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
			updated_at = GREATEST(sessions.updated_at, EXCLUDED.updated_at),
			source_generation = GREATEST(sessions.source_generation, EXCLUDED.source_generation)
		WHERE EXCLUDED.source_generation >= sessions.source_generation`,
		row.Machine, row.Engine, row.NativeID, clean(row.CWD), clean(row.Parent), clean(row.Title), row.Started, row.Updated, row.State,
		clean(row.Model), clean(row.Effort), row.ManagedID, row.Status, clean(row.Owner), clean(row.Workspace), clean(row.WorkspaceID), row.Archived, clean(row.ParentThreadID), clean(row.AgentPath), clean(row.ProjectID), clean(row.ProjectName), clean(row.ProjectPath), clean(row.CustomTitle), row.TitleSynced, nullTime(row.Activity), clean(row.IncompleteReason), row.SourceGeneration, row.IsWorktree)
	if err != nil {
		return false, err
	}
	if err = syncWorkspace(ctx, tx, row.Machine, row.WorkspaceID, row.Workspace, row.CWD, nil); err != nil {
		return false, err
	}
	cleanRowOwner := clean(row.Owner)
	revised := prevErr == nil && existingOwner != cleanRowOwner
	cleanRowCWD := clean(row.CWD)
	normRowCWD := ""
	if cleanRowCWD != "" {
		normRowCWD = filepath.Clean(cleanRowCWD)
	} else if prevErr == nil && existingCWD != "" {
		normRowCWD = filepath.Clean(existingCWD)
	}
	cwdChanged := prevErr == nil && existingCWD != "" && cleanRowCWD != "" && filepath.Clean(existingCWD) != normRowCWD
	type existingEventRow struct {
		sourceGen int64
		ev        engine.Event
	}
	existingByPos := map[[2]int64]existingEventRow{}
	if prevErr == nil && len(events) > 0 {
		minOff, maxOff := events[0].Offset, events[0].Offset
		for _, ev := range events[1:] {
			minOff = min(minOff, ev.Offset)
			maxOff = max(maxOff, ev.Offset)
		}
		rows, qerr := tx.Query(ctx, `SELECT file_offset, idx, source_generation, ts, turn, turn_id, type, body, tool, call_id, kind, command, path, pattern, old_text, new_text, stream_id, input, output, output_bytes, is_error, summary, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, usage_id, native_message_id, parts
			FROM events
			WHERE machine = $1 AND engine = $2 AND native_id = $3 AND file_offset >= $4 AND file_offset <= $5`,
			row.Machine, row.Engine, row.NativeID, minOff, maxOff)
		if qerr != nil {
			return false, qerr
		}
		for rows.Next() {
			var off int64
			var idx int
			var srcGen int64
			var at *time.Time
			var ev engine.Event
			var input, model string
			var inTok, outTok, cacheRead, cacheWrite int64
			if serr := rows.Scan(&off, &idx, &srcGen, &at, &ev.Turn, &ev.TurnID, &ev.Type, &ev.Text, &ev.Tool, &ev.CallID, &ev.Kind,
				&ev.Command, &ev.Path, &ev.Pattern, &ev.OldText, &ev.NewText, &ev.StreamID,
				&input, &ev.Output, &ev.OutputBytes, &ev.IsError, &ev.Summary,
				&model, &inTok, &outTok, &cacheRead, &cacheWrite, &ev.UsageID, &ev.NativeMessageID, &ev.Parts); serr != nil {
				rows.Close()
				return false, serr
			}
			if at != nil {
				ev.Time = *at
			}
			if input != "" {
				ev.Input = json.RawMessage(input)
			}
			if model != "" || inTok > 0 || outTok > 0 || cacheRead > 0 || cacheWrite > 0 {
				ev.Usage = &engine.TokenUsage{Model: model, Input: inTok, Output: outTok, CacheRead: cacheRead, CacheWrite: cacheWrite}
			}
			existingByPos[[2]int64{off, int64(idx)}] = existingEventRow{sourceGen: srcGen, ev: ev}
		}
		if rerr := rows.Err(); rerr != nil {
			rows.Close()
			return false, rerr
		}
		rows.Close()
	}
	var images store.CWDImageChanges
	if normRowCWD != "" {
		// Before promoting staged uploads for normRowCWD into turn_images, park
		// any displaced active row owned by a different turn OR whose bytes are
		// still referenced by another turn's ready summary.
		dispRows, derr := tx.Query(ctx, `SELECT i.turn_id, i.id, i.source_generation, COALESCE(i.digest,''), i.asset, i.bound_cwd, i.summary_revision, s.turn_id, COALESCE(s.digest,'')
			FROM turn_images i
			JOIN turn_image_cwd_staging s
			  ON s.machine=i.machine AND s.engine=i.engine AND s.native_id=i.native_id AND s.id=i.id
			WHERE s.machine=$1 AND s.engine=$2 AND s.native_id=$3
			  AND s.bound_cwd=$4 AND s.source_generation=$5
			  AND i.digest IS NOT NULL AND i.digest <> ''
			  AND (
			      (i.turn_id <> '' AND s.turn_id <> '' AND i.turn_id <> s.turn_id)
			      OR i.digest <> COALESCE(s.digest, '')
			  )
			  AND (
			      s.source_generation > i.source_generation
			      OR (s.source_generation = i.source_generation
			          AND (s.summary_revision >= i.summary_revision
			               OR (s.turn_id <> '' AND i.turn_id = '')
			               OR (s.turn_id <> '' AND i.turn_id <> s.turn_id AND s.summary_revision > 0)))
			  )`,
			row.Machine, row.Engine, row.NativeID, normRowCWD, row.SourceGeneration)
		if derr != nil {
			return false, derr
		}
		type displacedRow struct {
			turnID, id, digest, boundCWD string
			gen, rev                     int64
			asset                        []byte
			newTurnID, newDigest         string
		}
		var displaced []displacedRow
		for dispRows.Next() {
			var dr displacedRow
			if serr := dispRows.Scan(&dr.turnID, &dr.id, &dr.gen, &dr.digest, &dr.asset, &dr.boundCWD, &dr.rev, &dr.newTurnID, &dr.newDigest); serr != nil {
				dispRows.Close()
				return false, serr
			}
			displaced = append(displaced, dr)
		}
		if derr = dispRows.Err(); derr != nil {
			dispRows.Close()
			return false, derr
		}
		dispRows.Close()
		for _, dr := range displaced {
			if perr := parkDisplacedTurnImage(ctx, tx, row.Ref, dr.newTurnID, dr.turnID, dr.id, dr.gen, dr.digest, dr.newDigest, dr.asset, dr.boundCWD, dr.rev, normRowCWD); perr != nil {
				return false, perr
			}
		}
		// Promote any staged image uploads that match this commit's exact
		// generation and working directory, then prune obsolete staged rows
		// while preserving any deleted staged row still referenced as ready by
		// a stored turn summary in turn_image_pruned_candidates.
		if _, err = tx.Exec(ctx, `INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest,source_generation,bound_cwd,summary_revision)
			SELECT machine,engine,native_id,id,turn_id,asset,digest,source_generation,bound_cwd,summary_revision
			FROM turn_image_cwd_staging
			WHERE machine = $1 AND engine = $2 AND native_id = $3 AND bound_cwd = $4 AND source_generation = $5
			ON CONFLICT (machine,engine,native_id,id) DO UPDATE SET
				turn_id = CASE WHEN EXCLUDED.source_generation > turn_images.source_generation THEN EXCLUDED.turn_id
				               WHEN EXCLUDED.turn_id = '' THEN CASE
				                   WHEN turn_images.digest IS NULL OR turn_images.digest = EXCLUDED.digest THEN turn_images.turn_id
				                   ELSE ''
				               END
				               ELSE EXCLUDED.turn_id END,
				asset = EXCLUDED.asset,
				digest = EXCLUDED.digest,
				source_generation = EXCLUDED.source_generation,
				bound_cwd = EXCLUDED.bound_cwd,
				summary_revision = CASE
					WHEN EXCLUDED.source_generation > turn_images.source_generation THEN EXCLUDED.summary_revision
					WHEN EXCLUDED.turn_id = '' AND turn_images.turn_id <> '' AND (turn_images.digest IS NULL OR turn_images.digest = EXCLUDED.digest) THEN turn_images.summary_revision
					WHEN EXCLUDED.turn_id <> '' AND turn_images.turn_id <> EXCLUDED.turn_id THEN EXCLUDED.summary_revision
					ELSE GREATEST(turn_images.summary_revision, EXCLUDED.summary_revision)
				END
			WHERE EXCLUDED.source_generation > turn_images.source_generation
			   OR (EXCLUDED.source_generation = turn_images.source_generation
			       AND (
			           EXCLUDED.summary_revision >= turn_images.summary_revision
			           OR (EXCLUDED.turn_id <> '' AND turn_images.turn_id = '')
			           OR (EXCLUDED.turn_id <> '' AND turn_images.turn_id <> EXCLUDED.turn_id AND EXCLUDED.summary_revision > 0)
			       ))`,
			row.Machine, row.Engine, row.NativeID, normRowCWD, row.SourceGeneration); err != nil {
			return false, err
		}
		cleanOldCWD := ""
		if cwdChanged {
			cleanOldCWD = filepath.Clean(existingCWD)
		}
		delRows, derr := tx.Query(ctx, `DELETE FROM turn_image_cwd_staging
			WHERE machine = $1 AND engine = $2 AND native_id = $3
			  AND (
			      source_generation < $4
			      OR (bound_cwd = $5 AND source_generation = $4)
			      OR ($6 <> '' AND bound_cwd = $6 AND source_generation <= $4)
			  )
			RETURNING id, turn_id, source_generation, COALESCE(digest,''), asset, bound_cwd, summary_revision`,
			row.Machine, row.Engine, row.NativeID, row.SourceGeneration, normRowCWD, cleanOldCWD)
		if derr != nil {
			return false, derr
		}
		var deletedStaged []displacedRow
		for delRows.Next() {
			var dr displacedRow
			if serr := delRows.Scan(&dr.id, &dr.turnID, &dr.gen, &dr.digest, &dr.asset, &dr.boundCWD, &dr.rev); serr != nil {
				delRows.Close()
				return false, serr
			}
			if dr.digest != "" {
				deletedStaged = append(deletedStaged, dr)
			}
		}
		if derr = delRows.Err(); derr != nil {
			delRows.Close()
			return false, derr
		}
		delRows.Close()
		for _, dr := range deletedStaged {
			if dr.gen == row.SourceGeneration && dr.boundCWD == normRowCWD {
				// Skip rows that were just promoted into active turn_images for
				// the same owner (if another turn kept active ownership with the
				// same digest, still park dr under dr.turnID).
				var activeTurnID, activeDigest string
				if qerr := tx.QueryRow(ctx, `SELECT turn_id, COALESCE(digest,'') FROM turn_images
					WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4`,
					row.Machine, row.Engine, row.NativeID, dr.id).Scan(&activeTurnID, &activeDigest); qerr == nil && activeDigest == dr.digest && (dr.turnID == "" || activeTurnID == dr.turnID) {
					continue
				} else if qerr != nil && !errors.Is(qerr, pgx.ErrNoRows) {
					return false, qerr
				}
			}
			probe, merr := json.Marshal([]struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			}{{ID: dr.id, Status: "ready"}})
			if merr != nil {
				return false, merr
			}
			sRows, qerr := tx.Query(ctx, `SELECT r.turn_id, r.source_generation, r.summary_revision, r.body FROM turn_result_summaries r
				WHERE r.machine=$1 AND r.engine=$2 AND r.native_id=$3
				  AND r.body->'images' @> $4::jsonb`,
				row.Machine, row.Engine, row.NativeID, probe)
			if qerr != nil {
				return false, qerr
			}
			type stagedSumRef struct {
				turnID string
				gen    int64
				rev    int64
				exact  bool
			}
			var exactRefs []stagedSumRef
			var legacyRefs []stagedSumRef
			ownerPublished := false
			for sRows.Next() {
				var sr stagedSumRef
				var body []byte
				if serr := sRows.Scan(&sr.turnID, &sr.gen, &sr.rev, &body); serr != nil {
					sRows.Close()
					return false, serr
				}
				var rep turnresult.Reply
				if json.Unmarshal(body, &rep) != nil {
					continue
				}
				hasExact, hasLegacy := false, false
				for _, a := range rep.Images {
					if a.ID == dr.id && a.Status == "ready" {
						if a.Version == dr.digest {
							hasExact = true
						} else if a.Version == "" {
							hasLegacy = true
						}
					}
				}
				if hasExact {
					sr.exact = true
					exactRefs = append(exactRefs, sr)
					if dr.turnID != "" && sr.turnID == dr.turnID {
						ownerPublished = true
					}
				} else if hasLegacy {
					if dr.turnID != "" && sr.turnID == dr.turnID && sr.gen >= dr.gen {
						ownerPublished = true
					}
					if sr.gen >= dr.gen {
						legacyRefs = append(legacyRefs, sr)
					}
				}
			}
			if rerr := sRows.Err(); rerr != nil {
				sRows.Close()
				return false, rerr
			}
			sRows.Close()
			parkedTurns := map[string]bool{}
			for _, sr := range exactRefs {
				var parkRev int64
				if sr.gen == dr.gen {
					parkRev = sr.rev
				}
				if sr.turnID == dr.turnID && dr.rev > parkRev {
					parkRev = dr.rev
				}
				if perr := parkTurnImageCandidate(ctx, tx, row.Ref, sr.turnID, dr.id, dr.gen, dr.digest, dr.asset, dr.boundCWD, parkRev, normRowCWD); perr != nil {
					return false, perr
				}
				parkedTurns[sr.turnID] = true
			}
			for _, sr := range legacyRefs {
				if parkedTurns[sr.turnID] {
					continue
				}
				if sr.turnID != dr.turnID {
					if dr.turnID != "" && !ownerPublished {
						continue
					}
					var hasCand bool
					if cerr := tx.QueryRow(ctx, `SELECT EXISTS(
						SELECT 1 FROM turn_image_pruned_candidates
						WHERE machine=$1 AND engine=$2 AND native_id=$3
						  AND turn_id=$4 AND id=$5 AND source_generation <= $6
					)`, row.Machine, row.Engine, row.NativeID, sr.turnID, dr.id, sr.gen).Scan(&hasCand); cerr != nil {
						return false, cerr
					}
					if hasCand {
						continue
					}
				}
				var parkRev int64
				if sr.gen == dr.gen {
					parkRev = sr.rev
				}
				if sr.turnID == dr.turnID && dr.rev > parkRev {
					parkRev = dr.rev
				}
				if perr := parkTurnImageCandidate(ctx, tx, row.Ref, sr.turnID, dr.id, dr.gen, dr.digest, dr.asset, dr.boundCWD, parkRev, normRowCWD); perr != nil {
					return false, perr
				}
				parkedTurns[sr.turnID] = true
			}
			if dr.turnID != "" && !parkedTurns[dr.turnID] && (len(parkedTurns) > 0 || dr.gen == row.SourceGeneration) {
				// Preserve the staged upload under its original uploader turn so
				// IsTurnImageRemoved and that turn's pending summary still see
				// the in-flight bytes.
				if perr := parkTurnImageCandidate(ctx, tx, row.Ref, dr.turnID, dr.id, dr.gen, dr.digest, dr.asset, dr.boundCWD, dr.rev, normRowCWD); perr != nil {
					return false, perr
				}
			} else if dr.turnID == "" && len(parkedTurns) == 0 {
				// Unattributed staged row removed before its summary arrived: keep
				// parked under empty turn_id so the matching ready summary claims it.
				if perr := storeTurnImageCandidate(ctx, tx, row.Ref, "", dr.id, dr.gen, dr.digest, dr.asset, dr.boundCWD, dr.rev, normRowCWD); perr != nil {
					return false, perr
				}
			}
		}
	}
	effectiveIncoming, touchedPos := store.EffectiveImageEvents(events, row.SourceGeneration,
		func(offset int64, index int) (engine.Event, int64, bool) {
			old, ok := existingByPos[[2]int64{offset, int64(index)}]
			return old.ev, old.sourceGen, ok
		}, func(e engine.Event) engine.Event {
			e.Parts = cleanParts(e.Parts)
			return cleanEventForCompare(e)
		})
	firstNonEmptyCWD := (prevErr != nil || existingCWD == "") && normRowCWD != ""
	var mismatchedBoundIDs map[string]bool
	if !cwdChanged && normRowCWD != "" {
		// Only the first known CWD needs to check all stored image bindings.
		query := `SELECT id FROM turn_images
			WHERE machine = $1 AND engine = $2 AND native_id = $3
			  AND bound_cwd <> '' AND bound_cwd <> $4 AND source_generation <= $5
			  AND (digest IS NOT NULL OR asset->>'status' = 'ready')`
		args := []any{row.Machine, row.Engine, row.NativeID, normRowCWD, row.SourceGeneration}
		relative := make(map[string]bool)
		if !firstNonEmptyCWD {
			for _, ev := range effectiveIncoming {
				maps.Copy(relative, store.RelativeImageAttachmentIDs(ev))
			}
			query += " AND id = ANY($6)"
			args = append(args, slices.Collect(maps.Keys(relative)))
		}
		if firstNonEmptyCWD || len(relative) > 0 {
			rows, err := tx.Query(ctx, query, args...)
			if err != nil {
				return false, err
			}
			mismatchedBoundIDs = make(map[string]bool)
			var id string
			if _, err := pgx.ForEachRow(rows, []any{&id}, func() error {
				mismatchedBoundIDs[id] = true
				return nil
			}); err != nil {
				return false, err
			}
		}
	}
	if cwdChanged || len(mismatchedBoundIDs) > 0 {
		cutoffGen := row.SourceGeneration
		if !cwdChanged || row.SourceGeneration == existingGen {
			cutoffGen = row.SourceGeneration + 1
		}
		type candidateEvent struct {
			id     int64
			pos    [2]int64
			ev     engine.Event
			relIDs map[string]bool
		}
		var candidates []candidateEvent
		var candidateRelIDs []string
		seenCandRelID := map[string]struct{}{}
		if cwdChanged || firstNonEmptyCWD {
			rows, qerr := tx.Query(ctx, `SELECT id, file_offset, idx, turn_id, type, body, output, parts FROM events
				WHERE machine = $1 AND engine = $2 AND native_id = $3 AND source_generation < $4 AND parts <> 'null'::jsonb`,
				row.Machine, row.Engine, row.NativeID, cutoffGen)
			if qerr != nil {
				return false, qerr
			}
			for rows.Next() {
				var id int64
				var off int64
				var idx int
				var ev engine.Event
				if serr := rows.Scan(&id, &off, &idx, &ev.TurnID, &ev.Type, &ev.Text, &ev.Output, &ev.Parts); serr != nil {
					rows.Close()
					return false, serr
				}
				pos := [2]int64{off, int64(idx)}
				if touchedPos(pos) {
					continue
				}
				relIDs := store.RelativeImageAttachmentIDs(ev)
				images.RecordNonRelative(ev, relIDs)
				if len(relIDs) == 0 {
					continue
				}
				if !cwdChanged {
					filtered := map[string]bool{}
					for attID := range relIDs {
						if mismatchedBoundIDs[attID] {
							filtered[attID] = true
						}
					}
					if len(filtered) == 0 {
						continue
					}
					relIDs = filtered
				}
				candidates = append(candidates, candidateEvent{id: id, pos: [2]int64{off, int64(idx)}, ev: ev, relIDs: relIDs})
				for attID := range relIDs {
					if _, dup := seenCandRelID[attID]; !dup {
						seenCandRelID[attID] = struct{}{}
						candidateRelIDs = append(candidateRelIDs, attID)
					}
				}
			}
			if rerr := rows.Err(); rerr != nil {
				rows.Close()
				return false, rerr
			}
			rows.Close()
		}
		type incomingRelRef struct {
			id     string
			turnID string
		}
		var incomingRelRefs []incomingRelRef
		for _, cleanEv := range effectiveIncoming {
			relIDs := store.RelativeImageAttachmentIDs(cleanEv)
			images.RecordNonRelative(cleanEv, relIDs)
			for attID := range relIDs {
				if !cwdChanged && !mismatchedBoundIDs[attID] {
					continue
				}
				incomingRelRefs = append(incomingRelRefs, incomingRelRef{id: attID, turnID: cleanEv.TurnID})
				if _, dup := seenCandRelID[attID]; !dup {
					seenCandRelID[attID] = struct{}{}
					candidateRelIDs = append(candidateRelIDs, attID)
				}
			}
		}
		images.Fresh = map[string]store.TurnImage{}
		if cwdChanged && len(candidateRelIDs) > 0 {
			fRows, ferr := tx.Query(ctx, `SELECT i.id, i.asset, i.turn_id, i.summary_revision, i.bound_cwd, b.data FROM turn_images i
				JOIN turn_image_blobs b ON b.digest = i.digest
				WHERE i.machine = $1 AND i.engine = $2 AND i.native_id = $3
				  AND i.id = ANY($4) AND i.asset->>'status' = 'ready'
				  AND i.source_generation = $5
				  AND (i.bound_cwd = '' OR i.bound_cwd = $6)`,
				row.Machine, row.Engine, row.NativeID, candidateRelIDs, row.SourceGeneration, normRowCWD)
			if ferr != nil {
				return false, ferr
			}
			for fRows.Next() {
				var id, fTurnID, fBoundCWD string
				var fSummaryRev int64
				var rawAsset []byte
				var data []byte
				if serr := fRows.Scan(&id, &rawAsset, &fTurnID, &fSummaryRev, &fBoundCWD, &data); serr != nil {
					fRows.Close()
					return false, serr
				}
				var parsed turnresult.Asset
				if json.Unmarshal(rawAsset, &parsed) == nil && parsed.Status == "ready" {
					if _, verr := turnresult.ImageType(data); verr == nil {
						if parsed.ID == "" {
							parsed.ID = id
						}
						images.Fresh[id] = store.TurnImage{
							Asset:           parsed,
							TurnID:          fTurnID,
							SummaryRevision: fSummaryRev,
							SourceCWD:       fBoundCWD,
						}
					}
				}
			}
			if rerr := fRows.Err(); rerr != nil {
				fRows.Close()
				return false, rerr
			}
			fRows.Close()
		}
		type partUpdate struct {
			id    int64
			pos   [2]int64
			parts []engine.MessagePart
		}
		var evUpdates []partUpdate
		for _, cand := range candidates {
			changed := false
			for idx, p := range cand.ev.Parts {
				if p.Type == "image" && cand.relIDs[p.AttachmentID] {
					if _, ok := images.Fresh[p.AttachmentID]; ok {
						if p.Status != "ready" {
							cand.ev.Parts[idx].Status = "ready"
							changed = true
						}
						continue
					}
					images.Invalidate(p.AttachmentID, cand.ev.TurnID)
					if p.Status != "missing" {
						cand.ev.Parts[idx].Status = "missing"
						changed = true
					}
				}
			}
			if changed {
				evUpdates = append(evUpdates, partUpdate{id: cand.id, pos: cand.pos, parts: cand.ev.Parts})
			}
		}
		for _, iref := range incomingRelRefs {
			if _, ok := images.Fresh[iref.id]; !ok {
				images.Invalidate(iref.id, iref.turnID)
			}
		}
		if len(evUpdates) > 0 || len(images.Missing) > 0 || len(images.Fresh) > 0 {
			if len(images.Unassigned) > 0 && !(cwdChanged || firstNonEmptyCWD) {
				emptyDownIDs := make([]string, 0, len(images.Unassigned))
				for attID := range images.Unassigned {
					emptyDownIDs = append(emptyDownIDs, attID)
				}
				nRows, nerr := tx.Query(ctx, `SELECT file_offset, idx, turn_id, type, body, output, parts FROM events
					WHERE machine = $1 AND engine = $2 AND native_id = $3
					  AND turn_id <> '' AND parts <> 'null'::jsonb
					  AND EXISTS (
					      SELECT 1 FROM jsonb_array_elements(
					          CASE WHEN jsonb_typeof(parts) = 'array' THEN parts ELSE '[]'::jsonb END
					      ) AS p
					      WHERE p->>'type' = 'image' AND (p->>'attachment_id') = ANY($4::text[])
					  )`,
					row.Machine, row.Engine, row.NativeID, emptyDownIDs)
				if nerr != nil {
					return false, nerr
				}
				for nRows.Next() {
					var off int64
					var idx int
					var ev engine.Event
					if serr := nRows.Scan(&off, &idx, &ev.TurnID, &ev.Type, &ev.Text, &ev.Output, &ev.Parts); serr != nil {
						nRows.Close()
						return false, serr
					}
					if touchedPos([2]int64{off, int64(idx)}) {
						continue
					}
					images.RecordNonRelative(ev, store.RelativeImageAttachmentIDs(ev))
				}
				if rerr := nRows.Err(); rerr != nil {
					nRows.Close()
					return false, rerr
				}
				nRows.Close()
			}
			type oldRelImg struct {
				turnID, digest, boundCWD string
				gen, rev                 int64
				asset                    []byte
			}
			oldDowngradedImgs := map[string]oldRelImg{}
			if len(images.Missing) > 0 {
				downIDs := make([]string, 0, len(images.Missing))
				for attID := range images.Missing {
					downIDs = append(downIDs, attID)
				}
				oRows, oerr := tx.Query(ctx, `SELECT id, turn_id, source_generation, COALESCE(digest,''), asset, bound_cwd, summary_revision
					FROM turn_images
					WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id = ANY($4)
					  AND source_generation <= $5 AND digest IS NOT NULL AND digest <> ''`,
					row.Machine, row.Engine, row.NativeID, downIDs, row.SourceGeneration)
				if oerr != nil {
					return false, oerr
				}
				for oRows.Next() {
					var id string
					var oi oldRelImg
					if serr := oRows.Scan(&id, &oi.turnID, &oi.gen, &oi.digest, &oi.asset, &oi.boundCWD, &oi.rev); serr != nil {
						oRows.Close()
						return false, serr
					}
					oldDowngradedImgs[id] = oi
				}
				if rerr := oRows.Err(); rerr != nil {
					oRows.Close()
					return false, rerr
				}
				oRows.Close()
			}
			cwdBatch := &pgx.Batch{}
			for _, u := range evUpdates {
				cwdBatch.Queue(`UPDATE events SET parts = COALESCE($2::jsonb, 'null'::jsonb) WHERE id = $1`, u.id, u.parts)
				if old, ok := existingByPos[u.pos]; ok {
					old.ev.Parts = u.parts
					existingByPos[u.pos] = old
				}
				revised = true
			}
			if len(images.Missing) > 0 || len(images.Fresh) > 0 {
				sRows, serr := tx.Query(ctx, `SELECT turn_id, source_generation, summary_revision, body FROM turn_result_summaries
					WHERE machine = $1 AND engine = $2 AND native_id = $3`,
					row.Machine, row.Engine, row.NativeID)
				if serr != nil {
					return false, serr
				}
				type sumRow struct {
					turnID string
					gen    int64
					rev    int64
					rep    turnresult.Reply
				}
				type sumUpdate struct {
					turnID string
					body   []byte
				}
				var allSummaries []sumRow
				assetSummaryTurns := map[string]int{}
				for sRows.Next() {
					var tid string
					var sGen, sRev int64
					var rawBody []byte
					if scanErr := sRows.Scan(&tid, &sGen, &sRev, &rawBody); scanErr != nil {
						sRows.Close()
						return false, scanErr
					}
					var rep turnresult.Reply
					if json.Unmarshal(rawBody, &rep) != nil || len(rep.Images) == 0 {
						continue
					}
					seenAsset := map[string]struct{}{}
					for _, a := range rep.Images {
						if a.ID == "" {
							continue
						}
						if _, dup := seenAsset[a.ID]; !dup {
							seenAsset[a.ID] = struct{}{}
							assetSummaryTurns[a.ID]++
						}
					}
					allSummaries = append(allSummaries, sumRow{turnID: tid, gen: sGen, rev: sRev, rep: rep})
				}
				if rerr := sRows.Err(); rerr != nil {
					sRows.Close()
					return false, rerr
				}
				sRows.Close()
				downgradedTurnAsset := map[[2]string]bool{}
				var sumUpdates []sumUpdate
				for _, sr := range allSummaries {
					if sr.gen >= cutoffGen {
						continue
					}
					rep := sr.rep
					changed := false
					for j, a := range rep.Images {
						updated := images.SummaryAsset(a, sr.turnID, oldDowngradedImgs[a.ID].turnID, sr.rev, assetSummaryTurns[a.ID])
						if updated != a {
							rep.Images[j] = updated
							changed = true
							if updated.Status == "missing" {
								downgradedTurnAsset[[2]string{sr.turnID, a.ID}] = true
							}
						}
					}
					if changed {
						nb, merr := json.Marshal(rep)
						if merr != nil {
							return false, merr
						}
						sumUpdates = append(sumUpdates, sumUpdate{turnID: sr.turnID, body: nb})
					}
				}
				// Before wiping active turn_images to missing, park any displaced
				// bytes for every surviving (non-downgraded) turn whose ready
				// summary references them (exact version match always; legacy
				// empty-Version match only when oi is eligible for that turn and
				// does not clobber an existing archived candidate or borrow
				// another turn's unpublished upload).
				for attID, oi := range oldDowngradedImgs {
					ownerPublished := false
					if oi.turnID != "" {
						for _, sr := range allSummaries {
							if sr.turnID != oi.turnID || downgradedTurnAsset[[2]string{sr.turnID, attID}] {
								continue
							}
							for _, a := range sr.rep.Images {
								if a.ID == attID && a.Status == "ready" && (a.Version == oi.digest || (a.Version == "" && oi.gen <= sr.gen)) {
									ownerPublished = true
									break
								}
							}
							if ownerPublished {
								break
							}
						}
					}
					for _, sr := range allSummaries {
						if downgradedTurnAsset[[2]string{sr.turnID, attID}] {
							continue
						}
						hasExact, hasLegacy := false, false
						for _, a := range sr.rep.Images {
							if a.ID == attID && a.Status == "ready" {
								if a.Version == oi.digest {
									hasExact = true
									break
								}
								if a.Version == "" {
									hasLegacy = true
								}
							}
						}
						if !hasExact {
							if !hasLegacy || oi.gen > sr.gen {
								continue
							}
							if oi.turnID != sr.turnID {
								if oi.turnID != "" && !ownerPublished {
									continue
								}
								var hasCand bool
								if cerr := tx.QueryRow(ctx, `SELECT EXISTS(
									SELECT 1 FROM turn_image_pruned_candidates
									WHERE machine=$1 AND engine=$2 AND native_id=$3
									  AND turn_id=$4 AND id=$5 AND source_generation <= $6
								)`, row.Machine, row.Engine, row.NativeID, sr.turnID, attID, sr.gen).Scan(&hasCand); cerr != nil {
									return false, cerr
								}
								if hasCand {
									continue
								}
							}
						}
						var parkRev int64
						if sr.gen == oi.gen {
							parkRev = sr.rev
						}
						if sr.turnID == oi.turnID && oi.rev > parkRev {
							parkRev = oi.rev
						}
						if perr := parkTurnImageCandidate(ctx, tx, row.Ref, sr.turnID, attID, oi.gen, oi.digest, oi.asset, oi.boundCWD, parkRev, normRowCWD); perr != nil {
							return false, perr
						}
					}
				}
				for _, su := range sumUpdates {
					cwdBatch.Queue(`UPDATE turn_result_summaries SET body = $5
						WHERE machine = $1 AND engine = $2 AND native_id = $3 AND turn_id = $4 AND source_generation < $6`,
						row.Machine, row.Engine, row.NativeID, su.turnID, su.body, cutoffGen)
				}
			}
			for attID := range images.Missing {
				missingAsset, merr := json.Marshal(turnresult.Asset{ID: attID, Status: "missing"})
				if merr != nil {
					return false, merr
				}
				cwdBatch.Queue(`INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest,source_generation,bound_cwd)
					VALUES($1,$2,$3,$4,'',$5,NULL,$6,$7)
					ON CONFLICT (machine,engine,native_id,id) DO UPDATE SET
						asset = EXCLUDED.asset,
						digest = NULL,
						bound_cwd = EXCLUDED.bound_cwd,
						source_generation = EXCLUDED.source_generation,
						summary_revision = CASE
							WHEN EXCLUDED.source_generation > turn_images.source_generation THEN 0
							ELSE turn_images.summary_revision
						END
					WHERE turn_images.source_generation <= EXCLUDED.source_generation`,
					row.Machine, row.Engine, row.NativeID, attID, missingAsset, row.SourceGeneration, normRowCWD)
			}
			if err = tx.SendBatch(ctx, cwdBatch).Close(); err != nil {
				return false, err
			}
		}
	}
	var readyCache map[string]bool
	var hasReady func(string) bool
	posCount := make(map[[2]int64]int, len(events))
	for _, event := range events {
		posCount[[2]int64{event.Offset, int64(event.Index)}]++
	}
	if len(events) > 0 {
		var checkIDs []string
		seenID := map[string]struct{}{}
		for _, event := range events {
			pos := [2]int64{event.Offset, int64(event.Index)}
			if _, exists := existingByPos[pos]; !exists && posCount[pos] <= 1 {
				continue
			}
			for _, p := range event.Event.Parts {
				attID := clean(p.AttachmentID)
				if p.Type == "image" && attID != "" && clean(p.Status) != "ready" {
					if _, dup := seenID[attID]; !dup {
						seenID[attID] = struct{}{}
						checkIDs = append(checkIDs, attID)
					}
				}
			}
		}
		if len(checkIDs) > 0 {
			readyCache = map[string]bool{}
			rows, qerr := tx.Query(ctx, `SELECT i.id, b.data FROM turn_images i
				JOIN turn_image_blobs b ON b.digest = i.digest
				WHERE i.machine = $1 AND i.engine = $2 AND i.native_id = $3 AND i.id = ANY($4)`,
				row.Machine, row.Engine, row.NativeID, checkIDs)
			if qerr != nil {
				return false, qerr
			}
			for rows.Next() {
				var id string
				var data []byte
				if serr := rows.Scan(&id, &data); serr != nil {
					rows.Close()
					return false, serr
				}
				if _, verr := turnresult.ImageType(data); verr == nil {
					readyCache[id] = true
				}
			}
			if rerr := rows.Err(); rerr != nil {
				rows.Close()
				return false, rerr
			}
			rows.Close()
			if len(readyCache) > 0 {
				hasReady = func(id string) bool { return readyCache[id] }
			}
		}
	}
	var bumpReadyIDs []string
	seenBumpID := map[string]struct{}{}
	var acceptedBindIDs map[string]bool
	recordBindParts := func(ev engine.Event, parts, incoming []engine.MessagePart) {
		if normRowCWD == "" || len(parts) == 0 || !store.ValidEventImageParts(ev, parts) {
			return
		}
		for idx, p := range parts {
			if p.Type == "image" && p.AttachmentID != "" && p.Status == "ready" && !images.Missing[p.AttachmentID] {
				if incoming != nil && (idx >= len(incoming) || incoming[idx] != p) {
					continue
				}
				if acceptedBindIDs == nil {
					acceptedBindIDs = map[string]bool{}
				}
				acceptedBindIDs[p.AttachmentID] = true
			}
		}
	}
	batch := &pgx.Batch{}
	for _, event := range events {
		e := event.Event
		e.Parts = cleanParts(e.Parts)
		pos := [2]int64{event.Offset, int64(event.Index)}
		cleanEv := cleanEventForCompare(e)
		if len(images.Missing) > 0 && len(e.Parts) > 0 {
			e.Parts = store.DowngradeRelativeImageParts(cleanEv, e.Parts, images.Missing)
		}
		if oldEv, exists := existingByPos[pos]; exists {
			eventHigherGen := row.SourceGeneration > oldEv.sourceGen
			sameContent := store.SameEventContent(oldEv.ev, cleanEv)
			if sameContent {
				merged := store.MergeEventPartsAtGen(oldEv.ev.Parts, e.Parts, oldEv.ev, true, eventHigherGen, hasReady)
				merged = images.MergedParts(oldEv.ev, merged)
				if len(e.Parts) > 0 {
					recordBindParts(oldEv.ev, merged, e.Parts)
				}
				if eventHigherGen {
					for _, p := range merged {
						if p.Type == "image" && p.AttachmentID != "" && p.Status == "ready" {
							if _, dup := seenBumpID[p.AttachmentID]; !dup {
								seenBumpID[p.AttachmentID] = struct{}{}
								bumpReadyIDs = append(bumpReadyIDs, p.AttachmentID)
							}
						}
					}
				}
				if !slices.Equal(oldEv.ev.Parts, merged) {
					batch.Queue(`UPDATE events SET parts = COALESCE($6::jsonb, 'null'::jsonb), source_generation = GREATEST(source_generation, $7)
						WHERE machine = $1 AND engine = $2 AND native_id = $3 AND file_offset = $4 AND idx = $5`,
						row.Machine, row.Engine, row.NativeID, event.Offset, event.Index, merged, row.SourceGeneration)
					revised = true
				} else if eventHigherGen {
					batch.Queue(`UPDATE events SET source_generation = GREATEST(source_generation, $6)
						WHERE machine = $1 AND engine = $2 AND native_id = $3 AND file_offset = $4 AND idx = $5`,
						row.Machine, row.Engine, row.NativeID, event.Offset, event.Index, row.SourceGeneration)
				}
				oldEv.ev.Parts = slices.Clone(merged)
				if row.SourceGeneration > oldEv.sourceGen {
					oldEv.sourceGen = row.SourceGeneration
				}
				existingByPos[pos] = oldEv
				continue
			}
			if !eventHigherGen {
				// Never overwrite existing event content within the same generation.
				continue
			}
			// Strictly higher generation updating this offset: preserve
			// gateway-only ready images per attachment when their reference is
			// unchanged (for example a TurnID revision or editing a sibling
			// image URL), and discard or downgrade modified/removed images.
			revised = true
			cleanEv.Parts = e.Parts
			preservable := store.PreservableImageAttachmentIDs(oldEv.ev, cleanEv)
			preservedReadyIDs := map[string]bool{}
			if len(preservable) > 0 {
				e.Parts = store.MergeEventParts(oldEv.ev.Parts, e.Parts, true, func(id string) bool {
					return preservable[id] && hasReady != nil && hasReady(id)
				})
				for _, p := range e.Parts {
					if p.Type == "image" && p.AttachmentID != "" && p.Status == "ready" && preservable[p.AttachmentID] {
						preservedReadyIDs[p.AttachmentID] = true
						if cleanEv.TurnID != "" {
							batch.Queue(`UPDATE turn_images SET turn_id = $5, source_generation = GREATEST(source_generation, $6), summary_revision = 0
								WHERE machine = $1 AND engine = $2 AND native_id = $3 AND id = $4 AND source_generation < $6`,
								row.Machine, row.Engine, row.NativeID, p.AttachmentID, cleanEv.TurnID, row.SourceGeneration)
						} else if _, dup := seenBumpID[p.AttachmentID]; !dup {
							seenBumpID[p.AttachmentID] = struct{}{}
							bumpReadyIDs = append(bumpReadyIDs, p.AttachmentID)
						}
					}
				}
			}
			incomingMissing := map[string]bool{}
			for _, p := range e.Parts {
				if p.Type == "image" && p.AttachmentID != "" && p.Status != "ready" {
					incomingMissing[p.AttachmentID] = true
				}
			}
			for _, op := range oldEv.ev.Parts {
				if op.Type != "image" || op.AttachmentID == "" || preservedReadyIDs[op.AttachmentID] {
					continue
				}
				if incomingMissing[op.AttachmentID] {
					missingAsset, merr := json.Marshal(turnresult.Asset{ID: op.AttachmentID, Status: "missing"})
					if merr != nil {
						return false, merr
					}
					batch.Queue(`UPDATE turn_images SET asset = $5, digest = NULL, source_generation = $6, summary_revision = 0
						WHERE machine = $1 AND engine = $2 AND native_id = $3 AND id = $4 AND source_generation < $6
						  AND NOT EXISTS (
						      SELECT 1 FROM turn_result_summaries r
						      WHERE r.machine = turn_images.machine
						        AND r.engine = turn_images.engine
						        AND r.native_id = turn_images.native_id
						        AND r.body->'images' @> jsonb_build_array(jsonb_build_object('id', turn_images.id, 'status', 'ready'))
						        AND ($7 = '' OR r.turn_id <> $7 OR r.source_generation >= $6)
						  )`,
						row.Machine, row.Engine, row.NativeID, op.AttachmentID, missingAsset, row.SourceGeneration, oldEv.ev.TurnID)
				} else {
					batch.Queue(`DELETE FROM turn_images
						WHERE machine = $1 AND engine = $2 AND native_id = $3 AND id = $4 AND source_generation < $5
						  AND NOT EXISTS (
						      SELECT 1 FROM turn_result_summaries r
						      WHERE r.machine = turn_images.machine
						        AND r.engine = turn_images.engine
						        AND r.native_id = turn_images.native_id
						        AND r.body->'images' @> jsonb_build_array(jsonb_build_object('id', turn_images.id, 'status', 'ready'))
						        AND ($6 = '' OR r.turn_id <> $6 OR r.source_generation >= $5)
						  )`,
						row.Machine, row.Engine, row.NativeID, op.AttachmentID, row.SourceGeneration, oldEv.ev.TurnID)
				}
			}
		} else if len(e.Parts) > 0 {
			revised = true
		}
		cleanEv.Parts = slices.Clone(e.Parts)
		recordBindParts(cleanEv, cleanEv.Parts, nil)
		existingByPos[pos] = existingEventRow{sourceGen: row.SourceGeneration, ev: cleanEv}
		usage := []any{"", int64(0), int64(0), int64(0), int64(0)}
		if e.Usage != nil {
			usage = []any{e.Usage.Model, e.Usage.Input, e.Usage.Output, e.Usage.CacheRead, e.Usage.CacheWrite}
		}
		batch.Queue(`
			INSERT INTO events (machine, engine, native_id, file_offset, idx, ts, turn, turn_id, type, body, tool, call_id, kind, command, path, pattern, old_text, new_text, stream_id, input, output, output_bytes, is_error, summary, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, usage_id, native_message_id, parts, source_generation)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, COALESCE($32::jsonb, 'null'::jsonb), $33)
			ON CONFLICT (machine, engine, native_id, file_offset, idx) DO UPDATE SET
				ts = EXCLUDED.ts,
				turn = EXCLUDED.turn,
				turn_id = EXCLUDED.turn_id,
				type = EXCLUDED.type,
				body = EXCLUDED.body,
				tool = EXCLUDED.tool,
				call_id = EXCLUDED.call_id,
				kind = EXCLUDED.kind,
				command = EXCLUDED.command,
				path = EXCLUDED.path,
				pattern = EXCLUDED.pattern,
				old_text = EXCLUDED.old_text,
				new_text = EXCLUDED.new_text,
				stream_id = EXCLUDED.stream_id,
				input = EXCLUDED.input,
				output = EXCLUDED.output,
				output_bytes = EXCLUDED.output_bytes,
				is_error = EXCLUDED.is_error,
				summary = EXCLUDED.summary,
				model = EXCLUDED.model,
				input_tokens = EXCLUDED.input_tokens,
				output_tokens = EXCLUDED.output_tokens,
				cache_read_tokens = EXCLUDED.cache_read_tokens,
				cache_write_tokens = EXCLUDED.cache_write_tokens,
				usage_id = EXCLUDED.usage_id,
				native_message_id = EXCLUDED.native_message_id,
				parts = EXCLUDED.parts,
				source_generation = EXCLUDED.source_generation`,
			append(append([]any{
				row.Machine, row.Engine, row.NativeID, event.Offset, event.Index, nullTime(e.Time), e.Turn, clean(e.TurnID), e.Type,
				clean(e.Text), clean(e.Tool), clean(e.CallID), clean(e.Kind), clean(e.Command), clean(e.Path), clean(e.Pattern),
				clean(e.OldText), clean(e.NewText), clean(e.StreamID), clean(string(e.Input)), clean(e.Output), e.OutputBytes, e.IsError, clean(e.Summary),
			}, append(usage, e.UsageID)...), clean(e.NativeMessageID), e.Parts, row.SourceGeneration)...)
	}
	if len(bumpReadyIDs) > 0 {
		batch.Queue(`UPDATE turn_images SET
			source_generation = GREATEST(source_generation, $4),
			summary_revision = CASE WHEN $4 > source_generation THEN 0 ELSE summary_revision END
			WHERE machine = $1 AND engine = $2 AND native_id = $3 AND id = ANY($5)`,
			row.Machine, row.Engine, row.NativeID, row.SourceGeneration, bumpReadyIDs)
	}
	if normRowCWD != "" {
		var bindIDs []string
		seenBind := map[string]struct{}{}
		for id := range images.Fresh {
			seenBind[id] = struct{}{}
			bindIDs = append(bindIDs, id)
		}
		for id := range acceptedBindIDs {
			if _, dup := seenBind[id]; !dup {
				seenBind[id] = struct{}{}
				bindIDs = append(bindIDs, id)
			}
		}
		if len(bindIDs) > 0 {
			batch.Queue(`UPDATE turn_images SET bound_cwd = $4
				WHERE machine = $1 AND engine = $2 AND native_id = $3
				  AND id = ANY($5) AND bound_cwd = '' AND source_generation <= $6 AND digest IS NOT NULL`,
				row.Machine, row.Engine, row.NativeID, normRowCWD, bindIDs, row.SourceGeneration)
		}
	}
	if batch.Len() > 0 {
		if err = tx.SendBatch(ctx, batch).Close(); err != nil {
			return false, err
		}
		if _, err = tx.Exec(ctx, `UPDATE sessions SET transcript_indexed=false
			WHERE machine=$1 AND engine=$2 AND native_id=$3 AND transcript_indexed`, row.Machine, row.Engine, row.NativeID); err != nil {
			return false, err
		}
	}
	kind := "transcript"
	if revised {
		kind = "revision"
	}
	if _, err = tx.Exec(ctx, notifyStream, kind, row.Ref.String()); err != nil {
		return false, err
	}
	if err = tx.Commit(ctx); err != nil {
		return false, err
	}
	return revised, nil
}

// DeleteSession removes a session and its events. The session was excluded, or its
// file was replaced.
func (s *Store) DeleteSession(ctx context.Context, ref store.Ref) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 7501002)), set_config('oneagent.summary_writer', 'v2', true)`, ref.String()); err != nil {
		return err
	}
	// Use the same lock order as ingest and transcript-index rebuilds.
	if _, err = tx.Exec(ctx, `SELECT 1 FROM sessions WHERE machine=$1 AND engine=$2 AND native_id=$3 FOR UPDATE`,
		ref.Machine, ref.Engine, ref.NativeID); err != nil {
		return err
	}
	for _, table := range []string{"events", "turn_images", "turn_image_cwd_staging", "turn_image_pruned_candidates", "turn_image_pruned", "turn_result_summaries", "sessions", "session_generation_floors"} {
		if _, err = tx.Exec(ctx, "DELETE FROM "+table+" WHERE machine = $1 AND engine = $2 AND native_id = $3", ref.Machine, ref.Engine, ref.NativeID); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, notifyStream, "transcript", ref.String()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeleteSessionBefore removes a session and its older-generation rows only if
// their source_generation is strictly less than beforeGeneration, and raises
// the session's monotonic generation floor so delayed older writes are ignored.
func (s *Store) DeleteSessionBefore(ctx context.Context, ref store.Ref, beforeGeneration int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 7501002)), set_config('oneagent.summary_writer', 'v2', true)`, ref.String()); err != nil {
		return err
	}
	var floor int64
	if err := tx.QueryRow(ctx, `SELECT min_generation FROM session_generation_floors
		WHERE machine = $1 AND engine = $2 AND native_id = $3`,
		ref.Machine, ref.Engine, ref.NativeID).Scan(&floor); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var curGen int64
	var curOwner string
	sessErr := tx.QueryRow(ctx, `SELECT source_generation, owner FROM sessions
		WHERE machine = $1 AND engine = $2 AND native_id = $3`,
		ref.Machine, ref.Engine, ref.NativeID).Scan(&curGen, &curOwner)
	if sessErr != nil && !errors.Is(sessErr, pgx.ErrNoRows) {
		return sessErr
	}
	remoteGen := floor
	if sessErr == nil && curGen > remoteGen {
		remoteGen = curGen
	}
	if beforeGeneration <= 0 {
		var maxImgGen, maxStageGen, maxPrunedGen, maxSumGen int64
		if err = tx.QueryRow(ctx, `SELECT COALESCE(MAX(source_generation), 0) FROM turn_images
			WHERE machine = $1 AND engine = $2 AND native_id = $3`,
			ref.Machine, ref.Engine, ref.NativeID).Scan(&maxImgGen); err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, `SELECT COALESCE(MAX(source_generation), 0) FROM turn_image_cwd_staging
			WHERE machine = $1 AND engine = $2 AND native_id = $3`,
			ref.Machine, ref.Engine, ref.NativeID).Scan(&maxStageGen); err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, `SELECT COALESCE(MAX(source_generation), 0) FROM turn_image_pruned
			WHERE machine = $1 AND engine = $2 AND native_id = $3`,
			ref.Machine, ref.Engine, ref.NativeID).Scan(&maxPrunedGen); err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, `SELECT COALESCE(MAX(source_generation), 0) FROM turn_result_summaries
			WHERE machine = $1 AND engine = $2 AND native_id = $3`,
			ref.Machine, ref.Engine, ref.NativeID).Scan(&maxSumGen); err != nil {
			return err
		}
		remoteGen = max(remoteGen, maxImgGen, maxStageGen, maxPrunedGen, maxSumGen)
		if remoteGen > 0 {
			return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: curOwner, OwnerKnown: sessErr == nil}
		}
		for _, table := range []string{"events", "turn_images", "turn_image_cwd_staging", "turn_image_pruned_candidates", "turn_image_pruned", "turn_result_summaries", "sessions"} {
			if _, err = tx.Exec(ctx, "DELETE FROM "+table+" WHERE machine = $1 AND engine = $2 AND native_id = $3", ref.Machine, ref.Engine, ref.NativeID); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, notifyStream, "transcript", ref.String()); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if beforeGeneration < floor || (sessErr == nil && curGen >= beforeGeneration) {
		return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: curOwner, OwnerKnown: sessErr == nil}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO session_generation_floors (machine, engine, native_id, min_generation)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (machine, engine, native_id) DO UPDATE
		SET min_generation = GREATEST(session_generation_floors.min_generation, EXCLUDED.min_generation)`,
		ref.Machine, ref.Engine, ref.NativeID, beforeGeneration); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM turn_images WHERE machine = $1 AND engine = $2 AND native_id = $3 AND source_generation < $4`,
		ref.Machine, ref.Engine, ref.NativeID, beforeGeneration); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM turn_image_cwd_staging WHERE machine = $1 AND engine = $2 AND native_id = $3 AND source_generation < $4`,
		ref.Machine, ref.Engine, ref.NativeID, beforeGeneration); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM turn_image_pruned_candidates WHERE machine = $1 AND engine = $2 AND native_id = $3 AND source_generation < $4`,
		ref.Machine, ref.Engine, ref.NativeID, beforeGeneration); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM turn_image_pruned WHERE machine = $1 AND engine = $2 AND native_id = $3 AND source_generation < $4`,
		ref.Machine, ref.Engine, ref.NativeID, beforeGeneration); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM turn_result_summaries WHERE machine = $1 AND engine = $2 AND native_id = $3 AND source_generation < $4`,
		ref.Machine, ref.Engine, ref.NativeID, beforeGeneration); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM events WHERE machine = $1 AND engine = $2 AND native_id = $3`, ref.Machine, ref.Engine, ref.NativeID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM sessions WHERE machine = $1 AND engine = $2 AND native_id = $3 AND source_generation < $4`,
		ref.Machine, ref.Engine, ref.NativeID, beforeGeneration); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, notifyStream, "transcript", ref.String()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// TakeoverSessionBefore records a generation-fenced ownership takeover without
// deleting gateway-side events or turn results, hiding them while owner is set
// and preserving gateway-only history if ownership is released concurrently.
func (s *Store) TakeoverSessionBefore(ctx context.Context, ref store.Ref, beforeGeneration int64, owner string) error {
	cleanOwner := clean(owner)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 7501002)), set_config('oneagent.summary_writer', 'v2', true)`, ref.String()); err != nil {
		return err
	}
	var floor int64
	if err := tx.QueryRow(ctx, `SELECT min_generation FROM session_generation_floors
		WHERE machine = $1 AND engine = $2 AND native_id = $3`,
		ref.Machine, ref.Engine, ref.NativeID).Scan(&floor); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var curGen int64
	var curOwner string
	sessErr := tx.QueryRow(ctx, `SELECT source_generation, owner FROM sessions
		WHERE machine = $1 AND engine = $2 AND native_id = $3`,
		ref.Machine, ref.Engine, ref.NativeID).Scan(&curGen, &curOwner)
	if sessErr != nil && !errors.Is(sessErr, pgx.ErrNoRows) {
		return sessErr
	}
	remoteGen := floor
	if sessErr == nil && curGen > remoteGen {
		remoteGen = curGen
	}
	if beforeGeneration <= 0 {
		var maxImgGen, maxSumGen int64
		if err = tx.QueryRow(ctx, `SELECT COALESCE(MAX(source_generation), 0) FROM turn_images
			WHERE machine = $1 AND engine = $2 AND native_id = $3`,
			ref.Machine, ref.Engine, ref.NativeID).Scan(&maxImgGen); err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, `SELECT COALESCE(MAX(source_generation), 0) FROM turn_result_summaries
			WHERE machine = $1 AND engine = $2 AND native_id = $3`,
			ref.Machine, ref.Engine, ref.NativeID).Scan(&maxSumGen); err != nil {
			return err
		}
		remoteGen = max(remoteGen, maxImgGen, maxSumGen)
		if remoteGen > 0 {
			return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: curOwner, OwnerKnown: sessErr == nil}
		}
		if sessErr == nil {
			if _, err = tx.Exec(ctx, `UPDATE sessions SET owner = $4 WHERE machine = $1 AND engine = $2 AND native_id = $3`,
				ref.Machine, ref.Engine, ref.NativeID, cleanOwner); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, notifyStream, "revision", ref.String()); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if beforeGeneration < floor || (sessErr == nil && curGen >= beforeGeneration) {
		return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: curOwner, OwnerKnown: sessErr == nil}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO session_generation_floors (machine, engine, native_id, min_generation)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (machine, engine, native_id) DO UPDATE
		SET min_generation = GREATEST(session_generation_floors.min_generation, EXCLUDED.min_generation)`,
		ref.Machine, ref.Engine, ref.NativeID, beforeGeneration); err != nil {
		return err
	}
	if sessErr == nil {
		if _, err = tx.Exec(ctx, `UPDATE sessions SET owner = $4, source_generation = $5
			WHERE machine = $1 AND engine = $2 AND native_id = $3 AND source_generation < $5`,
			ref.Machine, ref.Engine, ref.NativeID, cleanOwner, beforeGeneration); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, notifyStream, "revision", ref.String()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
