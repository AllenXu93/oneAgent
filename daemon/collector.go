//go:build darwin || linux

package daemon

import (
	"bufio"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/collect"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// batchLines is how much of a file one transaction takes. A session file can be tens of
// megabytes, and a write transaction must not stay open for all of it.
const batchLines = 2000

// collect makes one pass over the session files of every CLI: the new lines of each
// changed file go into the local store. A file that has not changed costs one stat.
// One file failing does not stop the others.
func (d *daemon) collect(ctx context.Context) error {
	sources, err := collect.Discover(d.cfg)
	return errors.Join(err, d.collectSources(ctx, sources, true), d.recordManaged(ctx))
}

func (d *daemon) collectSources(ctx context.Context, sources []collect.Source, full bool) error {
	if len(sources) == 0 {
		return nil
	}
	var known map[local.Key]local.Progress
	if full {
		// Take the in-memory checkpoints first. A concurrent commit and
		// eviction may make one disappear while reading SQLite.
		var checkpoints map[local.Key]local.Progress
		if d.collection != nil {
			checkpoints = d.collection.checkpoints()
		}
		var err error
		known, err = d.db.Progress(ctx)
		if err != nil {
			return err
		}
		maps.Copy(known, checkpoints)
	}
	registry, err := workspace.Open(d.root)
	if err != nil {
		return err
	}
	resolver := registry.Resolver()
	var failures []error
	for _, source := range sources {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		key := local.Key{Engine: source.Engine, NativeID: source.NativeID}
		have, cached := d.collection.progress(key)
		if !cached && full {
			have = known[key]
		} else if !cached {
			have, _, err = d.db.ProgressOf(ctx, key)
			if err != nil {
				failures = append(failures, err)
				continue
			}
		}
		if err = d.collectFile(ctx, source, key, have, resolver); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", source.Path, err))
		}
	}
	return errors.Join(failures...)
}

func (d *daemon) collectFile(ctx context.Context, source collect.Source, key local.Key, have local.Progress, resolver *workspace.Resolver) error {
	info, err := os.Stat(source.Path)
	if errors.Is(err, os.ErrNotExist) {
		// The periodic stat pass sees the same absent path every minute. A row
		// already marked missing needs no write or notice until it reappears.
		if have.Missing {
			return nil
		}
		if err = d.collection.drain(ctx, key); err != nil {
			return err
		}
		if err = d.db.MarkMissingNativeSource(ctx, key); err != nil {
			return err
		}
		d.publishNative(key)
		return nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return err
	}
	identity := nativeFileIdentity(info)
	cwd := have.Meta.CWD
	if source.CWD != "" {
		cwd = source.CWD
	}
	if cwd != "" && d.cfg.Excluded(cwd) {
		if have.Excluded && have.Path == source.Path && have.Size == info.Size() && have.ModTime.Equal(info.ModTime()) && !have.Missing {
			return nil
		}
		have.Path, have.Size, have.ModTime, have.Meta.CWD = source.Path, info.Size(), info.ModTime(), cwd
		if err = d.collection.drain(ctx, key); err != nil {
			return err
		}
		if err = d.db.Exclude(ctx, key, have); err != nil {
			return err
		}
		d.publishNative(key)
		return nil
	}
	if have.Path != "" && d.reparse {
		return d.replaceNative(ctx, source, key, have, info, identity, resolver)
	}
	if source.Engine == "agy" && source.Parent == "" && have.Offset > 0 && !have.Excluded && have.Meta.AgyToolOutputVersion < engine.AgyToolOutputVersion {
		source.CWD = cwd
		return d.replaceNative(ctx, source, key, have, info, identity, resolver)
	}
	// Existing rows only need their header refreshed. Keep their read offset and
	// parsed events: replaying an entire rollout can be expensive and is unnecessary.
	metadataChanged := false
	if source.Engine == "claude" && have.Offset > 0 && !have.Excluded && have.Meta.ClaudeSteerVersion < engine.ClaudeSteerVersion {
		replay, err := nativeNeedsReplay(ctx, source, have.Offset, func(line []byte) bool {
			return engine.ClaudeSteerNeedsReplay(line, source.Parent != "")
		})
		if err != nil {
			return err
		}
		if replay {
			return d.replaceNative(ctx, source, key, have, info, identity, resolver)
		}
		have.Meta.ClaudeSteerVersion = engine.ClaudeSteerVersion
		metadataChanged = true
	}
	if source.Engine == "codex" && have.Offset > 0 && !have.Excluded && have.Meta.CodexRolloutVersion < engine.CodexRolloutVersion {
		replay, err := nativeNeedsReplay(ctx, source, have.Offset, func(line []byte) bool {
			return engine.CodexRolloutNeedsReplay(line, have.Meta.CodexRolloutVersion)
		})
		if err != nil {
			return err
		}
		if replay {
			return d.replaceNative(ctx, source, key, have, info, identity, resolver)
		}
		have.Meta.CodexRolloutVersion = engine.CodexRolloutVersion
		metadataChanged = true
	}
	if source.Engine == "codex" && have.Path != "" && have.Meta.CodexMetadataVersion < engine.CodexMetadataVersion &&
		!have.Excluded && have.Meta.CWD != "" && !d.cfg.Excluded(have.Meta.CWD) {
		changed, err := refreshCodexMetadata(source, &have.Meta)
		if err != nil {
			return err
		}
		metadataChanged = metadataChanged || changed
	}
	if !have.Excluded && !d.cfg.Excluded(have.Meta.CWD) && source.ApplyProject(&have.Meta) {
		metadataChanged = true
	}
	sameStat := have.Path == source.Path && have.Size == info.Size() && have.ModTime.Equal(info.ModTime())
	priorIdentity := nativeStampIdentity(have.Stamp)
	if !have.Excluded && sameStat && (priorIdentity == identity || priorIdentity == (nativeIdentity{})) && !(have.Meta.CWD == "" && source.CWD != "") {
		// The name and state can change without the file: agy keeps both in a side
		// database, which would otherwise wait for the next turn. A turn that stopped
		// running falls back to what the file's last line said.
		title := source.Title != "" && source.Title != have.Meta.Title
		state := collect.EffectiveState(source, have.Meta)
		changed := state != "" && state != have.Meta.State
		// A registry change, or a server that first learns about workspace IDs,
		// must reach the row even when the session file itself did not change.
		cwd := source.CWD != "" && source.CWD != have.Meta.CWD
		if cwd {
			have.Meta.CWD = source.CWD
		}
		location := resolver.Lookup(have.Meta.CWD)
		moved := location.Name != have.Workspace || location.ID != have.WorkspaceID || location.IsWorktree != have.Meta.IsWorktree
		stamp := have.Stamp
		if len(stamp) == 0 {
			stamp, _, err = checkpointNative(source, info, identity, have.Offset, 0, nativeStamp{})
			if err != nil {
				return err
			}
		}
		if title || changed || moved || metadataChanged || cwd {
			if title {
				have.Meta.Title = source.Title
			}
			if changed {
				have.Meta.State = state
			}
			have.Meta.IsWorktree = location.IsWorktree
			step := local.Step{
				Path: source.Path, Offset: have.Offset, Meta: have.Meta, Parent: source.Parent,
				Updated: info.ModTime().UTC(), Size: info.Size(), ModTime: info.ModTime(), Complete: true,
				Workspace: location.Name, WorkspaceID: location.ID, Stamp: stamp,
			}
			return d.commitNative(ctx, key, have, step)
		}
		if have.Missing || len(have.Stamp) == 0 {
			if err = d.collection.drain(ctx, key); err != nil {
				return err
			}
			return d.db.SaveNativeStamp(ctx, key, stamp)
		}
		return nil
	}
	prior := decodeNativeStamp(have.Stamp)
	continues, err := nativeContinues(source, info, identity, have, prior)
	if err != nil {
		return err
	}
	if !continues {
		return d.replaceNative(ctx, source, key, have, info, identity, resolver)
	}
	return d.readNative(ctx, source, key, have, info, identity, prior, resolver, func(step local.Step) error {
		return d.commitNative(ctx, key, have, step)
	})
}

func (d *daemon) readNative(ctx context.Context, source collect.Source, key local.Key, have local.Progress, info os.FileInfo, identity nativeIdentity, stamp nativeStamp, resolver *workspace.Resolver, commit func(local.Step) error) error {
	offset, meta := have.Offset, have.Meta
	step := local.Step{Path: source.Path, Parent: source.Parent, Updated: info.ModTime().UTC(), Size: info.Size(), ModTime: info.ModTime()}
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		records, next, err := collect.Read(source, offset, batchLines, &meta)
		if err != nil {
			return err
		}
		done := next == offset || (!source.Compressed && next >= info.Size())
		var previous int64
		if len(stamp.State) > 0 {
			previous = offset
		}
		switch {
		case meta.CWD == "" && source.Parent == "":
			// The directory is unknown, and it may be an excluded one, so nothing is
			// stored yet. Note the file's stat to leave it alone until it changes.
			if len(records) > 0 || done {
				step.Offset, step.Meta, step.Complete = have.Offset, have.Meta, true
				step.Stamp, _, err = checkpointNative(source, info, identity, have.Offset, previous, stamp)
				if err != nil {
					return err
				}
				return commit(step)
			}
		case d.cfg.Excluded(meta.CWD):
			if err = d.collection.drain(ctx, key); err != nil {
				return err
			}
			if err = d.db.Exclude(ctx, key, local.Progress{Path: source.Path, Size: info.Size(), ModTime: info.ModTime(), Meta: meta}); err != nil {
				return err
			}
			d.publishNative(key)
			return nil
		default:
			if source.Engine == "agy" && source.Parent == "" {
				meta.AgyToolOutputVersion = engine.AgyToolOutputVersion
			}
			if source.Engine == "claude" {
				meta.ClaudeSteerVersion = engine.ClaudeSteerVersion
			}
			if source.Engine == "codex" {
				meta.CodexRolloutVersion = engine.CodexRolloutVersion
			}
			step.Offset, step.Meta, step.Complete = next, meta, done
			location := resolver.Lookup(meta.CWD)
			step.Workspace, step.WorkspaceID, step.Meta.IsWorktree = location.Name, location.ID, location.IsWorktree
			step.Events = make([]store.Event, 0, len(records))
			step.MessageLinks = nil
			for _, record := range records {
				if record.ClientMessageID != "" {
					step.MessageLinks = append(step.MessageLinks, local.MessageLink{
						Offset: record.Offset, Index: record.Index, ClientMessageID: record.ClientMessageID,
					})
					continue
				}
				event := record.Event
				event.Raw = nil
				step.Events = append(step.Events, store.Event{Offset: record.Offset, Index: record.Index, Event: event})
			}
			step.Stamp, stamp, err = checkpointNative(source, info, identity, next, previous, stamp)
			if err != nil {
				return err
			}
			if err = commit(step); err != nil {
				return err
			}
		}
		if done {
			return nil
		}
		offset = next
	}
}

// replaceNative stages parsed batches on disk. Readers keep their existing
// history until the replacement has enough complete data to identify its cwd.
func (d *daemon) replaceNative(ctx context.Context, source collect.Source, key local.Key, old local.Progress, info os.FileInfo, identity nativeIdentity, resolver *workspace.Resolver) error {
	stage, err := os.CreateTemp(d.root, "native-rebuild-*.tmp")
	if err != nil {
		return err
	}
	defer stage.Close()
	if err := os.Remove(stage.Name()); err != nil {
		return err
	}
	writer := gob.NewEncoder(stage)
	staged := false
	err = d.readNative(ctx, source, key, local.Progress{}, info, identity, nativeStamp{}, resolver, func(step local.Step) error {
		if step.Meta.CWD == "" && old.Meta.CWD != "" {
			return nil
		}
		staged = true
		return writer.Encode(step)
	})
	if err != nil || !staged {
		return err
	}
	if err = checkNativePath(source, info); err != nil {
		return err
	}
	if _, err = stage.Seek(0, io.SeekStart); err != nil {
		return err
	}
	reader := gob.NewDecoder(stage)
	if err = d.collection.drain(ctx, key); err != nil {
		return err
	}
	err = d.db.CommitReplacement(ctx, key, func() (local.Step, error) {
		var step local.Step
		err := reader.Decode(&step)
		return step, err
	})
	if err == nil {
		d.publishNative(key)
	}
	return err
}

// commitNative queues a batch during normal collection. One-shot imports
// commit immediately so their caller can read the result before returning.
func (d *daemon) commitNative(ctx context.Context, key local.Key, have local.Progress, step local.Step) error {
	if d.collection != nil {
		return d.collection.enqueue(ctx, key, have, step)
	}
	if err := d.db.Commit(ctx, key, step); err != nil {
		return err
	}
	d.publishNative(key)
	return nil
}

// publishNative names a collected conversation. Its key is the same one a
// client uses for a native session.
func (d *daemon) publishNative(key local.Key) {
	if key.NativeID == "" {
		return
	}
	d.bus.PublishConversations(key.Engine + ":" + key.NativeID)
}

func nativeNeedsReplay(ctx context.Context, source collect.Source, offset int64, match func([]byte) bool) (bool, error) {
	in, err := collect.Open(source)
	if err != nil {
		return false, err
	}
	defer in.Close()
	reader := bufio.NewReader(io.LimitReader(in, offset))
	for ctx.Err() == nil {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if match(line) {
			return true, nil
		}
	}
	return false, ctx.Err()
}

// refreshCodexMetadata reads only the first session_meta line, including compressed
// rollouts. Reader has no Scanner token limit: native base instructions can exceed 64K.
// Parse into a copy so metadata upgrades cannot alter the saved cwd, usage or status.
func refreshCodexMetadata(source collect.Source, meta *engine.SessionMeta) (bool, error) {
	driver, err := engine.Lookup("codex")
	if err != nil {
		return false, err
	}
	input, err := driver.Sessions().Open(source.Path)
	if err != nil {
		return false, err
	}
	defer input.Close()
	reader := bufio.NewReader(input)
	line, err := reader.ReadBytes('\n')
	if errors.Is(err, io.EOF) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	parsed := *meta
	parsed.NativeID = source.NativeID
	// v2 could replace these with a copied parent's header. Rebuild only the
	// identity fields from the rollout's own header, leaving execution state alone.
	parsed.InitialCWD, parsed.ParentThreadID, parsed.AgentPath = "", "", ""
	parsed.CodexMetadataVersion = 0
	driver.Sessions().ParseLine(line, &parsed)
	if parsed.CodexMetadataVersion < engine.CodexMetadataVersion {
		return false, nil
	}
	meta.NativeID = parsed.NativeID
	meta.ParentThreadID, meta.AgentPath = parsed.ParentThreadID, parsed.AgentPath
	meta.InitialCWD = parsed.InitialCWD
	meta.CodexMetadataVersion = parsed.CodexMetadataVersion
	// Old fallback titles may have been truncated before the attachment envelope's
	// actual request. Read only until the first user message; never replay its events.
	if source.Title == "" && !meta.TitleNamed && engine.CodexTitleNeedsRepair(meta.Title) {
		for {
			line, err = reader.ReadBytes('\n')
			if err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				return false, err
			}
			events, _ := driver.Sessions().ParseLine(line, &parsed)
			for _, event := range events {
				if event.Type == engine.TypeUser {
					meta.Title = engine.CodexTitle(event.Text)
					return true, nil
				}
			}
		}
	}
	return true, nil
}

// recordManaged notes which sessions oneagent runs, and their status. Listing also
// recovers any session whose worker has died.
func (d *daemon) recordManaged(ctx context.Context) error {
	sessions, err := d.sessions.List(ctx, session.ListOptions{})
	if err != nil {
		return err
	}
	// The journal watches follow the sessions that can still write. A finished
	// run is removed here and left to the one-minute alignment.
	if d.journals != nil {
		d.journals.setActive(sessions)
	}
	var receiptErrors []error
	// Runs of one conversation share a transcript, and the list row shows the
	// newest one. An older run must not overwrite the record or publish a
	// notice of its own on every pass; the list comes back to it only when a
	// window asks for that run.
	current := make(map[local.Key]string, len(sessions))
	if d.recordedRoots == nil {
		d.recordedRoots = make(map[string]struct{})
	}
	for _, s := range sessions {
		if s.NativeID != "" {
			current[local.Key{Engine: s.Engine, NativeID: s.NativeID}] = s.ID
			if s.ResumedFrom == "" && !s.Created.IsZero() {
				rootKey := s.Engine + "\x00" + s.NativeID + "\x00" + s.ID
				if _, seen := d.recordedRoots[rootKey]; !seen {
					if err := d.db.RecordConversationRoot(ctx, store.Ref{Engine: s.Engine, NativeID: s.NativeID}, s.ID, s.Created); err != nil {
						receiptErrors = append(receiptErrors, err)
					} else {
						d.recordedRoots[rootKey] = struct{}{}
					}
				}
			}
		}
	}
	for _, s := range sessions {
		if err := d.sessions.RestoreCompletionOutbox(s.ID); err != nil {
			receiptErrors = append(receiptErrors, err)
		}
		key := local.Key{Engine: s.Engine, NativeID: s.NativeID}
		status, reason := s.Status, s.IncompleteReason
		if status == store.StatusIncomplete && reason == store.ReasonBusy {
			// The native writer still owns this conversation. A remote reader
			// can infer liveness from the collected state and activity time.
			status, reason = "", ""
		}
		now := recordedSession{id: s.ID, status: status, reason: reason, name: s.Name}
		if s.NativeID == "" || current[key] != s.ID || d.managed[key] == now {
			continue
		}
		if err = d.db.RecordManaged(ctx, key, s.ID, status, reason, s.Name); err != nil {
			return err
		}
		// Background reviews bypass the interactive fleet archive path. The
		// collected row also feeds other machines, so mirror their initial flag.
		if s.Archived && s.Labels[session.MemoryReviewLabel] != "" && s.ForkedFrom != "" {
			if err = d.db.SetArchived(ctx, key, true); err != nil {
				return err
			}
		}
		d.managed[key] = now
		// A turn, its queue or a takeover changed the row a window shows.
		keys := []string{s.ID}
		if key := conversationRefKey(store.Ref{Engine: s.Engine, NativeID: s.NativeID}); key != "" {
			keys = append(keys, key)
		}
		d.bus.PublishConversations(keys...)
	}
	return errors.Join(receiptErrors...)
}
