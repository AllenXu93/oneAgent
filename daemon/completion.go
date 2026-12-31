//go:build darwin || linux

package daemon

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

type TurnCompletion = store.TurnCompletion
type TurnCompletionPage = store.TurnCompletionPage

type completionRequest struct {
	Canonical bool  `json:"canonical,omitempty"`
	After     int64 `json:"after"`
	Limit     int   `json:"limit"`
}

func (f *Fleet) collectCompletions(ctx context.Context) error {
	f.completionMu.Lock()
	defer f.completionMu.Unlock()
	return f.manager.DrainCompletions(ctx, func(r session.CompletionReceipt) error {
		c, err := resolveConversation(ctx, f.manager, f.db, r.ManagedID)
		if errors.Is(err, session.ErrNotFound) {
			// The run was removed before the daemon could publish it.
			return nil
		}
		if err != nil {
			return err
		}
		if f.db != nil && c.Ref.NativeID != "" && len(c.Managed) > 0 && c.Managed[0].ID == c.ID && c.Managed[0].ResumedFrom == "" && !c.Managed[0].Created.IsZero() {
			if recErr := f.db.RecordConversationRoot(ctx, c.Ref, c.ID, c.Managed[0].Created); recErr != nil {
				return recErr
			}
		}
		if r.NativeID != "" && f.db != nil {
			if row, getErr := f.db.GetSession(ctx, store.Ref{Machine: f.cfg.Machine, Engine: r.Engine, NativeID: r.NativeID}); getErr == nil {
				if row.Parent != "" || row.ParentThreadID != "" {
					// Subagent completions are suppressed; wait for the parent agent to complete.
					return nil
				}
			}
		}
		uploadRef := ""
		for _, run := range c.Managed {
			if run.ID == r.ManagedID && !f.cfg.Excluded(run.CWD) {
				ref := store.Ref{Machine: f.cfg.Machine, Engine: r.Engine, NativeID: r.NativeID}
				if r.NativeID == "" {
					ref = store.ManagedCompletionRef(f.cfg.Machine, r.Engine, run.ID)
				}
				uploadRef = ref.String()
			}
		}
		err = f.db.SaveCompletion(ctx, TurnCompletion{Session: c.ID, TurnID: r.TurnID, Status: r.Status,
			Title: r.Title, Machine: f.cfg.Machine, FinishedAt: r.FinishedAt}, uploadRef)
		if err == nil && uploadRef != "" {
			err = f.db.QueueResultSummary(ctx, c.ID, r.TurnID)
		}
		return err
	})
}

type completionBackend interface {
	TurnCompletions(context.Context, int64, int) (store.TurnCompletionPage, error)
}

// Caller holds remoteCfgMu. Token changes establish a new authorization scope.
func (f *Fleet) completionSource() string {
	if !f.remoteOn {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(f.remoteURL+"\x00"+f.remoteToken)))
}

func (f *Fleet) syncRemoteCompletions(ctx context.Context) error {
	f.remoteCfgMu.RLock()
	backend, ok := f.remote.(completionBackend)
	source := f.completionSource()
	f.remoteCfgMu.RUnlock()
	if !ok || source == "" {
		return nil
	}
	after, err := f.db.CompletionCursor(ctx, source)
	if err != nil {
		return err
	}
	const limit = 100
	for {
		page, err := backend.TurnCompletions(ctx, after, limit)
		if errors.Is(err, store.ErrNotificationsUnavailable) {
			return nil
		}
		if err != nil {
			return err
		}
		if page.Next < 1 || page.Next < after || (after == 0 && len(page.Items) > 0) {
			return errors.New("invalid gateway completion cursor")
		}
		count := len(page.Items)
		rows := make([]TurnCompletion, 0, count)
		cursor := after
		for _, e := range page.Items {
			ref, err := store.ParseRef(e.Session)
			if err != nil || ref.Machine != e.Machine || e.ID <= cursor || e.ID > page.Next || !e.Valid() {
				return errors.New("invalid gateway completion")
			}
			cursor = e.ID
			if e.Machine == f.cfg.Machine {
				continue
			}
			e.Session = remoteKey(ref.Machine, ref.Engine, ref.NativeID)
			rows = append(rows, e)
		}
		page.Items = rows
		if err = f.db.ImportCompletions(ctx, source, page); err != nil {
			return err
		}
		// The next read after a terminal event must include turn IDs that
		// the source reconciled onto previously uploaded native events.
		f.transcriptsMu.Lock()
		for _, e := range rows {
			delete(f.transcripts, e.Session)
		}
		f.transcriptsMu.Unlock()
		if count < limit {
			return nil
		}
		after = page.Next
	}
}

func (f *Fleet) turnCompletions(ctx context.Context, p completionRequest) (TurnCompletionPage, error) {
	if err := f.collectCompletions(ctx); err != nil {
		return TurnCompletionPage{}, err
	}
	f.remoteCfgMu.RLock()
	defer f.remoteCfgMu.RUnlock()
	if p.Canonical {
		return f.db.AssistantCompletions(ctx, p.After, p.Limit, f.completionSource())
	}
	return f.db.TurnCompletions(ctx, p.After, p.Limit, f.completionSource())
}

// Notifications can be opened before the list snapshot, including after a
// restart with a saved unread notification. Only read/follow need this fallback.
func (f *Fleet) readRoute(ctx context.Context, key string) (fleetRoute, bool) {
	if route, ok := f.route(key); ok {
		return route, true
	}
	if !strings.HasPrefix(key, "r:") && f.manager != nil {
		if c, err := resolveConversation(ctx, f.manager, f.db, key); err == nil {
			if len(c.Managed) > 0 {
				last := c.Managed[len(c.Managed)-1]
				return fleetRoute{
					kind:    fleetManaged,
					machine: f.cfg.Machine,
					engine:  c.Ref.Engine,
					native:  c.Ref.NativeID,
					managed: last.ID,
					cwd:     last.CWD,
				}, true
			}
			if f.db != nil && c.Ref.NativeID != "" {
				if row, gerr := f.db.GetSession(ctx, c.Ref); gerr == nil {
					return fleetRoute{
						kind:    fleetLocal,
						machine: f.cfg.Machine,
						engine:  c.Ref.Engine,
						native:  c.Ref.NativeID,
						cwd:     row.CWD,
					}, true
				}
			}
		}
	}
	f.remoteCfgMu.RLock()
	defer f.remoteCfgMu.RUnlock()
	source := ""
	route := fleetRoute{kind: fleetManaged, machine: f.cfg.Machine}
	if raw, ok := strings.CutPrefix(key, "r:"); ok {
		ref, err := store.ParseRef(raw)
		source = f.completionSource()
		if err != nil || source == "" {
			return fleetRoute{}, false
		}
		route = fleetRoute{kind: fleetRemote, machine: ref.Machine, engine: ref.Engine, native: ref.NativeID}
	}
	return route, f.db != nil && f.db.HasCompletionSession(ctx, source, key)
}
