//go:build darwin || linux

package daemon

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// List returns this machine's managed and collected sessions plus the other
// machines' rows the gateway reports. It also records the route for every key,
// so a later read or control request can find the session without another
// lookup.
func (f *Fleet) List(ctx context.Context) (FleetList, error) {
	rows, err := f.localRows(ctx)
	if err != nil {
		return FleetList{}, err
	}
	out, routes, stored := f.fleetRowsFrom(rows, f.workspacesByKey())

	var remoteErr error
	if f.remoteConfigured() {
		remote, cachedErr := f.cachedRemote()
		remoteErr = cachedErr
		f.startRemoteRefresh()
		// This machine's rows are already here from its local store, fresher
		// and without waiting for an upload.
		known := make([]store.Session, 0, len(remote))
		for _, row := range remote {
			if row.Machine != f.cfg.Machine {
				known = append(known, row)
			}
		}
		remoteRows, remoteRoutes, remoteStored := f.fleetRowsFrom(known, f.workspacesByKey())
		out = append(out, remoteRows...)
		for key, r := range remoteRoutes {
			routes[key] = r
		}
		for key, row := range remoteStored {
			stored[key] = row
		}
	}

	f.mu.Lock()
	f.routes, f.rows = routes, stored
	f.mu.Unlock()

	errText := ""
	// Remote mode off is not an error; it just leaves the gateway's rows out.
	if f.remoteConfigured() {
		switch {
		case remoteErr != nil:
			errText = remoteErr.Error()
		case f.remoteClient() == nil && f.remoteError() != nil:
			errText = f.remoteError().Error()
		case f.remoteClient() == nil:
			errText = "未连接网关"
		}
	}
	slices.SortStableFunc(out, func(a, b FleetRow) int {
		return b.Updated.Compare(a.Updated)
	})
	return FleetList{Rows: out, Status: f.status(remoteErr), RemoteError: errText}, nil
}

// localRowsTTL is how long one build of this machine's rows serves every
// window and the one-shot list. Every managed session's metadata file is read
// to build them, and a window's feed asks once a second: without sharing one
// build, each open window multiplied that work and the daemon spent its time
// listing instead of serving transcripts.
const localRowsTTL = time.Second

// localRows reads this machine's managed and collected sessions, archived
// ones included, and puts the names and statuses a window shows on them. Both
// the one-shot list and the local feed build from it.
func (f *Fleet) localRows(ctx context.Context) ([]store.Session, error) {
	f.localMu.Lock()
	defer f.localMu.Unlock()
	if !f.localAt.IsZero() && time.Since(f.localAt) < localRowsTTL {
		return f.localBuild, f.localErr
	}
	rows, err := f.buildLocalRows(ctx, nil)
	f.localAt = time.Now()
	f.localBuild, f.localErr = rows, err
	return rows, err
}

// localRowsFor builds only the named sessions. It bypasses the shared cache:
// that cache holds a whole-list build, and a caller that knows which rows
// changed must not be served a snapshot that predates the change. The cache is
// dropped, so the next whole-list read sees them too.
func (f *Fleet) localRowsFor(ctx context.Context, refs []store.Ref) ([]store.Session, error) {
	if len(refs) == 0 {
		return f.localRows(ctx)
	}
	rows, err := f.buildLocalRows(ctx, refs)
	f.invalidateLocalRows()
	return rows, err
}

// invalidateLocalRows makes the next localRows build read the stores instead
// of reusing the previous second's answer. A bus wake is a write, not a poll.
func (f *Fleet) invalidateLocalRows() {
	f.localMu.Lock()
	f.localAt = time.Time{}
	f.localMu.Unlock()
}

// buildLocalRows reads this machine's rows and applies what a window shows that
// the store does not record. When refs is not empty only those sessions are
// read; the corrections below work per row, so the answer for them is the same
// as in a whole-list build.
func (f *Fleet) buildLocalRows(ctx context.Context, refs []store.Ref) ([]store.Session, error) {
	// Archived sessions are still listed: a window has its own archived panel
	// and hides them from its tree itself. One pass returns both; reading them
	// as two lists walked every session and its workspace twice.
	rows, _, err := f.manager.ListMerged(ctx, f.db, session.ListOptions{IncludeArchived: true, Refs: refs})
	if err != nil {
		return nil, fmt.Errorf("列出本机 session: %w", err)
	}
	f.applyConversationRoots(ctx, rows)
	f.correctActivity(ctx, rows)
	f.followNativeAfterFailure(ctx, rows)
	f.applyGatewayReadMarks(rows)
	f.applyWorkspaceResolution(ctx, rows)
	return rows, nil
}

// applyConversationRoots reconciles managed row ConversationIDs against durable
// root boundaries so deleting a later root B while its resumed run B2 survives
// keeps the list row keyed under B instead of collapsing onto an earlier root A.
func (f *Fleet) applyConversationRoots(ctx context.Context, rows []store.Session) {
	if f.db == nil || f.manager == nil || len(rows) == 0 {
		return
	}
	rootsByRef, err := f.db.ConversationRootsByRef(ctx)
	if err != nil || len(rootsByRef) == 0 {
		return
	}
	for i := range rows {
		row := &rows[i]
		if row.ManagedID == "" || row.Engine == "" || row.NativeID == "" {
			continue
		}
		roots := rootsByRef[store.Ref{Engine: row.Engine, NativeID: row.NativeID}]
		if len(roots) == 0 {
			continue
		}
		needsResolve := false
		for _, r := range roots {
			if r.Conversation != "" && r.Conversation != row.ConversationID {
				needsResolve = true
				break
			}
		}
		if !needsResolve {
			continue
		}
		if c, rerr := resolveConversation(ctx, f.manager, f.db, row.ManagedID); rerr == nil && c.ID != "" {
			row.ConversationID = c.ID
		}
	}
}

// applyWorkspaceResolution enforces the fixed local workspace resolution priority:
// explicit override > workspace dir/repo match > native project mapping > unassigned.
func (f *Fleet) applyWorkspaceResolution(ctx context.Context, rows []store.Session) {
	if len(rows) == 0 {
		return
	}
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return
	}
	list := registry.List()
	byID := make(map[string]workspace.Workspace, len(list))
	byName := make(map[string]workspace.Workspace, len(list))
	byProject := make(map[string]workspace.Workspace, len(list))
	for _, w := range list {
		byID[w.ID] = w
		byName[w.Name] = w
		if w.SourceProject != "" {
			byProject[w.SourceProject] = w
		}
	}
	var overrides map[string]string
	if f.db != nil {
		overrides, _ = f.db.WorkspaceOverrides(ctx)
	}
	lookupOverride := func(row store.Session) (string, bool) {
		if len(overrides) == 0 {
			return "", false
		}
		candidates := []string{
			fleetKeyForRow(row, f.cfg.Machine),
			row.ConversationID,
			row.ManagedID,
		}
		if row.Engine != "" && row.NativeID != "" {
			candidates = append(candidates, row.Engine+":"+row.NativeID)
		}
		if row.Ref.NativeID != "" {
			candidates = append(candidates, row.Ref.String())
		}
		for _, k := range candidates {
			if k == "" {
				continue
			}
			if v, ok := overrides[k]; ok {
				return v, true
			}
		}
		return "", false
	}
	for i := range rows {
		row := &rows[i]
		// Priority 3: native project mapping when no dir/repo workspace matched.
		if row.WorkspaceID == "" && row.Workspace == "" && row.ProjectID != "" {
			if w, ok := byProject[row.Engine+":"+row.ProjectID]; ok {
				row.Workspace, row.WorkspaceID = w.Name, w.ID
			} else if w, ok := byProject[row.ProjectID]; ok {
				row.Workspace, row.WorkspaceID = w.Name, w.ID
			}
		}
		// Priority 1: explicit per-session override wins over everything.
		if ov, ok := lookupOverride(*row); ok {
			row.WorkspaceOverride = ov
			if ov == local.WorkspaceOverrideNone {
				row.Workspace, row.WorkspaceID = "", ""
			} else if w, found := byID[ov]; found {
				row.Workspace, row.WorkspaceID = w.Name, w.ID
			} else if w, found := byName[ov]; found {
				row.Workspace, row.WorkspaceID = w.Name, w.ID
			}
		}
	}
}

func fleetKeyForRow(row store.Session, localMachine string) string {
	key, _ := fleetKey(row, localMachine)
	return key
}

// fleetRowsFrom turns stored sessions into the rows a window shows, with the
// key a client uses and where that key points.
func (f *Fleet) fleetRowsFrom(rows []store.Session, groups map[workspaceMemberKey]store.WorkspaceGroup) ([]FleetRow, map[string]fleetRoute, map[string]store.Session) {
	out := make([]FleetRow, 0, len(rows))
	routes := make(map[string]fleetRoute, len(rows))
	stored := make(map[string]store.Session, len(rows))
	paths := f.workspacePaths()
	reviews := f.reviewStatuses.Load()
	for _, row := range rows {
		key, route := fleetKey(row, f.cfg.Machine)
		item := FleetRow{Key: key, Session: row}
		if reviews != nil && route.kind == fleetManaged {
			review := (*reviews)[route.managed]
			item.ReviewStatus, item.ReviewRevision = review.status, review.revision
		}
		if row.WorkspaceOverride == local.WorkspaceOverrideNone {
			item.Session.Workspace, item.Session.WorkspaceID = "", ""
		} else if group, ok := groups[workspaceMemberKey{row.Machine, row.WorkspaceID}]; ok {
			item.WorkspaceGroup, item.WorkspaceGroupID = group.Name, group.ID
		} else if member, ok := workspaceUnder(paths[row.Machine], row.CWD); ok && row.Machine != f.cfg.Machine {
			// A row uploaded before its machine reported its registry names no
			// workspace. The server knows which directory on that machine is one,
			// so the row still groups instead of falling into a directory.
			item.Session.Workspace, item.Session.WorkspaceID = member.Name, member.Key
			if group, found := groups[workspaceMemberKey{row.Machine, member.Key}]; found {
				item.WorkspaceGroup, item.WorkspaceGroupID = group.Name, group.ID
			}
		}
		out = append(out, item)
		routes[key] = route
		stored[key] = row
	}
	f.mergeSessionFlags(out)
	return out, routes, stored
}

// workspacePaths lists the server's machine workspaces by machine, the deepest
// directory first, so a row whose upload named no workspace can still be placed.
func (f *Fleet) workspacePaths() map[string][]store.WorkspaceRef {
	f.remoteMu.RLock()
	groups := f.remoteGroups
	f.remoteMu.RUnlock()
	out := map[string][]store.WorkspaceRef{}
	for _, group := range groups {
		for _, member := range group.Members {
			if member.Machine == "" {
				continue
			}
			for _, p := range member.AllPaths() {
				entry := member
				entry.Path = p
				out[member.Machine] = append(out[member.Machine], entry)
			}
		}
	}
	for _, members := range out {
		slices.SortStableFunc(members, func(a, b store.WorkspaceRef) int {
			return len(b.Path) - len(a.Path)
		})
	}
	return out
}

// workspaceUnder returns the member whose directory holds cwd.
func workspaceUnder(members []store.WorkspaceRef, cwd string) (store.WorkspaceRef, bool) {
	for _, member := range members {
		if store.UnderDir(cwd, member.Path) {
			return member, true
		}
	}
	return store.WorkspaceRef{}, false
}

// rememberFleetRows records where fresh keys point, so a read or control call
// finds them without the window having to list first.
func (f *Fleet) rememberFleetRows(routes map[string]fleetRoute, stored map[string]store.Session) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for key, route := range routes {
		if f.routes == nil {
			f.routes = map[string]fleetRoute{}
		}
		f.routes[key] = route
		if f.rows == nil {
			f.rows = map[string]store.Session{}
		}
		f.rows[key] = stored[key]
	}
}

// forgetFleetRows drops keys the feed no longer sends, so a control request by
// an old key does not reach a session under a row the window no longer shows.
func (f *Fleet) forgetFleetRows(keys []string) {
	if len(keys) == 0 {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, key := range keys {
		delete(f.routes, key)
		delete(f.rows, key)
	}
}
