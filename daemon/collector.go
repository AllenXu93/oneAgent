//go:build darwin || linux

package daemon

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/AllenXu93/oneAgent/collect"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
	"github.com/AllenXu93/oneAgent/workspace"
)

// batchLines is how much of a file one transaction takes. A session file can be tens of
// megabytes, and a write transaction must not stay open for all of it.
const batchLines = 2000

// collect makes one pass over the session files of every CLI: the new lines of each
// changed file go into the local store. A file that has not changed costs one stat.
// One file failing does not stop the others.
func (d *daemon) collect(ctx context.Context) error {
	sources, err := collect.Discover(d.cfg)
	if err != nil {
		return err
	}
	known, err := d.db.Progress(ctx)
	if err != nil {
		return err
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
		if err = d.collectFile(ctx, source, key, known[key], resolver); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", source.Path, err))
		}
	}
	if err = d.recordManaged(ctx); err != nil {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

func (d *daemon) collectFile(ctx context.Context, source collect.Source, key local.Key, have local.Progress, resolver *workspace.Resolver) error {
	info, err := os.Stat(source.Path)
	if errors.Is(err, os.ErrNotExist) {
		// Gone since it was listed. A CLI that cleans up its old files does not take
		// the stored session with them.
		return nil
	}
	if err != nil {
		return err
	}
	if d.reparse && have.Path != "" {
		if have.Excluded && d.cfg.Excluded(have.Meta.CWD) {
			// An excluded directory stays unread.
			have.Path, have.Size, have.ModTime = source.Path, info.Size(), info.ModTime()
			return d.db.Exclude(ctx, key, have)
		}
		// Reading the file from the start again would duplicate the stored events.
		if err = d.db.Replace(ctx, key); err != nil {
			return err
		}
		have = local.Progress{}
	}
	// Existing rows only need their header refreshed. Keep their read offset and
	// parsed events: replaying an entire rollout can be expensive and is unnecessary.
	metadataChanged := false
	if source.Engine == "codex" && have.Path != "" && have.Meta.CodexMetadataVersion < engine.CodexMetadataVersion &&
		!have.Excluded && have.Meta.CWD != "" && !d.cfg.Excluded(have.Meta.CWD) {
		metadataChanged, err = refreshCodexMetadata(source, &have.Meta)
		if err != nil {
			return err
		}
	}
	if !have.Excluded && !d.cfg.Excluded(have.Meta.CWD) && source.ApplyProject(&have.Meta) {
		metadataChanged = true
	}
	if have.Path == source.Path && have.Size == info.Size() && have.ModTime.Equal(info.ModTime()) {
		// The name and state can change without the file: agy keeps both in a side
		// database, which would otherwise wait for the next turn. A turn that stopped
		// running falls back to what the file's last line said.
		title := source.Title != "" && source.Title != have.Meta.Title
		state := collect.EffectiveState(source, have.Meta)
		changed := state != "" && state != have.Meta.State
		// A registry change, or a server that first learns about workspace IDs,
		// must reach the row even when the session file itself did not change.
		workspace := resolver.Name(have.Meta.CWD)
		workspaceID := resolver.ID(have.Meta.CWD)
		moved := workspace != have.Workspace || workspaceID != have.WorkspaceID
		if !have.Excluded && (title || changed || moved || metadataChanged) {
			if title {
				have.Meta.Title = source.Title
			}
			if changed {
				have.Meta.State = state
			}
			step := local.Step{
				Path: source.Path, Offset: have.Offset, Meta: have.Meta, Parent: source.Parent,
				Updated: info.ModTime().UTC(), Size: info.Size(), ModTime: info.ModTime(), Complete: true,
				Workspace: workspace, WorkspaceID: workspaceID,
			}
			return d.db.Commit(ctx, key, step)
		}
		return nil
	}
	if have.Excluded && d.cfg.Excluded(have.Meta.CWD) {
		have.Path, have.Size, have.ModTime = source.Path, info.Size(), info.ModTime()
		return d.db.Exclude(ctx, key, have)
	}
	// A plain file shorter than the offset was replaced, so start over. Compressed
	// sizes say nothing about the offset, and compression keeps the same bytes.
	if have.Path == source.Path && info.Size() < have.Offset && !source.Compressed {
		if err = d.db.Replace(ctx, key); err != nil {
			return err
		}
		have = local.Progress{}
	}
	offset, meta := have.Offset, have.Meta
	step := local.Step{Path: source.Path, Parent: source.Parent, Updated: info.ModTime().UTC(), Size: info.Size(), ModTime: info.ModTime()}
	for {
		records, next, err := collect.Read(source, offset, batchLines, &meta)
		if err != nil {
			return err
		}
		done := next == offset || (!source.Compressed && next >= info.Size())
		switch {
		case meta.CWD == "":
			// The directory is unknown, and it may be an excluded one, so nothing is
			// stored yet. Note the file's stat to leave it alone until it changes.
			if len(records) > 0 || done {
				step.Offset, step.Meta, step.Complete = have.Offset, have.Meta, true
				return d.db.Commit(ctx, key, step)
			}
		case d.cfg.Excluded(meta.CWD):
			return d.db.Exclude(ctx, key, local.Progress{Path: source.Path, Size: info.Size(), ModTime: info.ModTime(), Meta: meta})
		default:
			step.Offset, step.Meta, step.Complete = next, meta, done
			step.Workspace = resolver.Name(meta.CWD)
			step.WorkspaceID = resolver.ID(meta.CWD)
			step.Events = make([]store.Event, len(records))
			for i, record := range records {
				step.Events[i] = store.Event{Offset: record.Offset, Index: record.Index, Event: record.Event}
			}
			if err = d.db.Commit(ctx, key, step); err != nil {
				return err
			}
		}
		if done {
			return nil
		}
		offset = next
	}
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
	if source.Title == "" && !meta.TitleNamed && strings.HasPrefix(strings.TrimSpace(meta.Title), "# Files mentioned by the user:") {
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
	var receiptErrors []error
	for _, s := range sessions {
		if err := d.sessions.RestoreCompletionOutbox(s.ID); err != nil {
			receiptErrors = append(receiptErrors, err)
		}
		key := local.Key{Engine: s.Engine, NativeID: s.NativeID}
		status := s.Status
		if status == store.StatusIncomplete && s.IncompleteReason == store.ReasonBusy {
			// The native writer still owns this conversation. A remote reader
			// can infer liveness from the collected state and activity time.
			status = ""
		}
		now := [2]string{s.ID, status}
		if s.NativeID == "" || d.managed[key] == now {
			continue
		}
		if err = d.db.RecordManaged(ctx, key, s.ID, status); err != nil {
			return err
		}
		d.managed[key] = now
	}
	return errors.Join(receiptErrors...)
}
