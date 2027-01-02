//go:build darwin || linux

package session

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/store"
)

// StatusReason projects the active turn's waits into the existing list and
// replication field. Terminal reasons remain owned by the session lifecycle.
func (s *Session) StatusReason() string {
	if s.Status != StatusInProgress || s.Active == nil || len(s.Active.PendingActions) == 0 {
		return s.IncompleteReason
	}
	for _, kind := range s.Active.PendingActions {
		if kind != "input" {
			return store.ReasonApprovalRequired
		}
	}
	return store.ReasonInputRequired
}

// ListOptions selects rows of a merged session list.
type ListOptions struct {
	// Limit is the most rows to return; zero means all of them.
	Limit int
	// Active keeps only sessions that are running or waiting for input.
	Active bool
	// Managed keeps only sessions started by oneagent, without reading collected ones.
	Managed bool
	// Engine keeps only sessions of this engine.
	Engine string
	// CWD keeps only sessions in this directory and its subdirectories.
	CWD string
	// Workspace keeps only sessions that belong to this named workspace.
	Workspace string
	// SkipWorkspaceResolution leaves a row's workspace as the store recorded
	// it instead of naming unregistered directories. Naming one reads it (a
	// symlink lookup, and git for worktrees), which a window listing every
	// session must not do: on macOS a directory under Documents, Desktop or
	// an external volume asks the user for permission, and an ad-hoc signed
	// build is a new app to TCC after every update. A caller that skips this
	// names what it can from the registry itself.
	SkipWorkspaceResolution bool
	// Archived keeps only archived sessions; without it they are left out (List keeps
	// every session until it is asked for archived ones).
	Archived bool
	// IncludeArchived returns active and archived sessions together, sorted as one
	// list. A caller that shows both used to read the store twice, which also read
	// and resolved every session twice.
	IncludeArchived bool
	// Labels keeps only managed sessions carrying all of these labels with these
	// values. Collected sessions have none.
	Labels map[string]string
	// Refs keeps only these sessions. A caller that learned from the bus which
	// conversations changed reads those rows only, instead of every session
	// and its last event.
	Refs []store.Ref
}

// ListMerged returns the managed sessions together with the sessions collected into
// collected, newest first. A native session that oneagent runs is one row with the managed
// session's ID and its live status. The status of the others is worked out when the reader
// gives them. It also returns how many sessions matched before Limit was applied, so a
// caller can say how many were left out.
func (m *Manager) ListMerged(ctx context.Context, collected store.Reader, opts ListOptions) ([]store.Session, int, error) {
	managed, err := m.list()
	if err != nil {
		return nil, 0, err
	}
	var rows []store.Session
	if opts.Managed {
		for _, s := range managed {
			rows = append(rows, rowOf(s, m.opts.Config.Machine))
		}
	} else {
		if rows, err = listSessions(ctx, collected, opts.Refs); err != nil {
			return nil, 0, err
		}
		overlay := managed
		if len(opts.Refs) > 0 {
			// A scoped read must not append managed sessions it did not ask for.
			overlay = managedRefs(managed, opts.Refs)
		}
		rows = mergeManaged(rows, overlay, m.opts.Config.Machine)
	}
	setConversationIDs(rows, managed)
	registry, err := workspace.Open(m.root)
	if err != nil {
		return nil, 0, err
	}
	if opts.Workspace != "" {
		if _, err = registry.Get(opts.Workspace); err != nil {
			return nil, 0, kindError{err, ErrInvalid}
		}
	}
	if !opts.SkipWorkspaceResolution {
		resolver := m.resolverFor(registry)
		byDir := make(map[string]workspace.Location)
		var cwds []string
		for _, row := range rows {
			if _, ok := byDir[row.CWD]; row.CWD != "" && !ok {
				byDir[row.CWD] = workspace.Location{}
				cwds = append(cwds, row.CWD)
			}
		}
		resolver.Prewarm(ctx, cwds)
		for _, dir := range cwds {
			byDir[dir] = resolver.Lookup(dir)
		}
		for i := range rows {
			if group, ok := byDir[rows[i].CWD]; ok {
				rows[i].Workspace, rows[i].WorkspaceID = group.Name, group.ID
				rows[i].IsWorktree = group.IsWorktree
			}
		}
	}
	rows = slices.DeleteFunc(rows, func(row store.Session) bool {
		return (opts.Active && !row.IsActive()) ||
			(!opts.IncludeArchived && opts.Archived != row.Archived) ||
			(opts.Engine != "" && row.Engine != opts.Engine) ||
			(opts.CWD != "" && !store.UnderDir(row.CWD, opts.CWD)) ||
			(opts.Workspace != "" && row.Workspace != opts.Workspace) ||
			!hasLabels(row.Labels, opts.Labels)
	})
	slices.SortStableFunc(rows, func(a, b store.Session) int { return b.Updated.Compare(a.Updated) })
	total := len(rows)
	if opts.Limit > 0 && len(rows) > opts.Limit {
		rows = rows[:opts.Limit]
	}
	return rows, total, nil
}

// resolverFor returns the manager's resolver for this registry, or a new one
// when the registry changed. The cache it carries is what keeps a repeated
// list cheap: without it every list resolved each directory again, and a
// repository worktree runs git each time.
func (m *Manager) resolverFor(registry *workspace.Registry) *workspace.Resolver {
	var key strings.Builder
	for _, w := range registry.List() {
		key.WriteString(w.Name)
		key.WriteByte(0)
		key.WriteString(w.ID)
		key.WriteByte(0)
		for _, dir := range w.Directories() {
			key.WriteString(dir.Path)
			key.WriteByte(0)
			key.WriteString(dir.Repo)
			key.WriteByte(0)
		}
		key.WriteByte('\n')
	}
	k := key.String()

	m.resolverMu.Lock()
	defer m.resolverMu.Unlock()
	if m.resolver == nil || m.resolverKey != k {
		m.resolver, m.resolverKey = registry.Resolver(), k
	}
	return m.resolver
}

// listSessions reads the collected sessions a list shows: all of them, or the
// named ones when refs is not empty. A reader without the optional ref method
// still answers correctly, at the cost of the full scan it avoids.
func listSessions(ctx context.Context, collected store.Reader, refs []store.Ref) ([]store.Session, error) {
	if len(refs) == 0 {
		return collected.ListSessions(ctx, "", 0)
	}
	if reader, ok := collected.(store.SessionRefsReader); ok {
		return reader.ListSessionsRefs(ctx, refs)
	}
	rows, err := collected.ListSessions(ctx, "", 0)
	if err != nil {
		return nil, err
	}
	wanted := refKeys(refs)
	return slices.DeleteFunc(rows, func(row store.Session) bool {
		_, ok := wanted[sessionRefKey{row.Engine, row.NativeID}]
		return !ok
	}), nil
}

// managedRefs keeps the managed sessions named by refs.
func managedRefs(managed []Session, refs []store.Ref) []Session {
	wanted := refKeys(refs)
	return slices.DeleteFunc(slices.Clone(managed), func(s Session) bool {
		_, ok := wanted[sessionRefKey{s.Engine, s.NativeID}]
		return !ok
	})
}

type sessionRefKey struct{ engine, native string }

func refKeys(refs []store.Ref) map[sessionRefKey]struct{} {
	out := make(map[sessionRefKey]struct{}, len(refs))
	for _, ref := range refs {
		if ref.NativeID != "" {
			out[sessionRefKey{ref.Engine, ref.NativeID}] = struct{}{}
		}
	}
	return out
}

// mergeManaged joins the managed sessions into the collected rows. A managed session
// whose native session was collected becomes one row with its live status; the others
// are added as managed-only rows.
func mergeManaged(rows []store.Session, managed []Session, machine string) []store.Session {
	byNative := map[store.Ref]int{}
	for i, row := range rows {
		byNative[store.Ref{Engine: row.Engine, NativeID: row.NativeID}] = i
	}
	for _, s := range managed {
		i, found := byNative[store.Ref{Engine: s.Engine, NativeID: s.NativeID}]
		if !found || s.NativeID == "" {
			rows = append(rows, rowOf(s, machine))
			if s.NativeID != "" {
				byNative[store.Ref{Engine: s.Engine, NativeID: s.NativeID}] = len(rows) - 1
			}
			continue
		}
		row := &rows[i]
		row.ManagedID = s.ID
		// A native transcript may report a subdirectory visited by the CLI.
		// Controls and linked sessions must use the managed execution directory.
		row.CWD = firstOf(s.CWD, row.CWD)
		row.ApplyManagedStatus(s.Status, s.StatusReason(), s.Updated, time.Now())
		// Either side can have put it away; only clearing both brings it back.
		row.Archived = row.Archived || s.Archived
		// A name someone chose wins. Otherwise the native transcript's title is
		// the one that follows the conversation (the CLI's custom-title or
		// ai-title); the managed title is only the prompt that started it and
		// would rename an adopted session to the message that adopted it.
		row.Title = firstOf(s.Name, row.CustomTitle, row.Title, s.Title)
		row.CustomTitle = firstOf(s.Name, row.CustomTitle)
		row.Labels = s.Labels
		// What the session asks for beats what its file last reported. A gateway
		// may resolve an alias to a different name on every call, so the file's
		// model changes by itself while the setting stays the same.
		row.Model = firstOf(s.Model, row.Model)
		row.Effort = firstOf(s.Effort, s.EffortUsed, row.Effort)
		if s.Workspace != "" {
			row.Workspace = s.Workspace
		}
		if s.Updated.After(row.Updated) {
			row.Updated = s.Updated
		}
	}
	return rows
}

func setConversationIDs(rows []store.Session, managed []Session) {
	ids := conversationIDs(managed)
	for i := range rows {
		row := &rows[i]
		row.ConversationID = ids[row.ManagedID]
		if row.ConversationID == "" && row.NativeID != "" {
			row.ConversationID = row.Engine + ":" + row.NativeID
		}
	}
}

// rowOf is the list row of a managed session that has no collected counterpart.
// Its machine is the one this manager runs for, not the machine recorded when the
// session was created: the state directory already makes the session local, and an
// old record (or a desktop process from before a machine rename) would otherwise
// look like another machine's session to readers without a shared database.
func rowOf(s Session, machine string) store.Session {
	row := store.Session{
		Ref: store.Ref{Machine: machine, Engine: s.Engine, NativeID: s.NativeID},
		CWD: s.CWD, Workspace: s.Workspace, Title: firstOf(s.Name, s.Title), CustomTitle: s.Name, Updated: s.Updated,
		Model: firstOf(s.Model, s.ModelUsed), Effort: firstOf(s.Effort, s.EffortUsed),
		ManagedID: s.ID, Status: s.Status, IncompleteReason: s.StatusReason(),
		Archived: s.Archived, Labels: s.Labels,
	}
	row.Address = row.Ref.String()
	return row
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
