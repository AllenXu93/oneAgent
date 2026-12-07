//go:build darwin || linux

package daemon

import (
	"context"
	"reflect"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// cachedRemote returns what the last gateway fetch found without waiting for
// a new one.
func (f *Fleet) cachedRemote() ([]store.Session, error) {
	f.remoteMu.RLock()
	defer f.remoteMu.RUnlock()
	return slices.Clone(f.remoteRows), f.remoteListErr
}

// startRemoteRefresh fetches remote rows in the background when none is in
// flight. The first list therefore returns local rows at once and the other
// machines appear on the next poll.
func (f *Fleet) startRemoteRefresh() {
	if f.gatewayConnected() {
		return
	}
	f.remoteMu.Lock()
	if f.remoteSyncing || (!f.remoteAt.IsZero() && time.Since(f.remoteAt) < remoteRefreshEvery) {
		f.remoteMu.Unlock()
		return
	}
	f.remoteSyncing = true
	f.remoteAt = time.Now()
	f.remoteMu.Unlock()
	go f.refreshRemote()
}

func (f *Fleet) refreshRemote() {
	// A settings change while this fetch runs must not repopulate the cache
	// with rows from the server that was just replaced.
	f.remoteCfgMu.RLock()
	backend, gen := f.remote, f.remoteGen
	f.remoteCfgMu.RUnlock()
	if backend == nil {
		f.remoteMu.Lock()
		f.remoteSyncing = false
		f.remoteMu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), remoteQueryTimeout)
	defer cancel()
	rows, _, err := backend.List(ctx, store.SessionQuery{})
	if err == nil {
		var archived []store.Session
		archived, _, err = backend.List(ctx, store.SessionQuery{Archived: true})
		rows = append(rows, archived...)
	}
	if f.rejectRemoteCache(ctx, gen, err) {
		return
	}
	if err == nil {
		f.authorizeRemoteCache(gen)
	}
	var groups []store.WorkspaceGroup
	groupErr := error(nil)
	if workspace, ok := backend.(workspaceBackend); ok {
		groups, groupErr = workspace.Workspaces(ctx)
	}
	f.remoteCfgMu.RLock()
	if f.remoteGen != gen || f.remoteRejected {
		f.remoteCfgMu.RUnlock()
		return
	}
	f.remoteMu.Lock()
	if err == nil {
		f.remoteRows = rows
		f.remoteSynced = true
	}
	groupsChanged := groupErr == nil && !reflect.DeepEqual(f.remoteGroups, groups)
	if groupErr == nil {
		f.remoteGroups = groups
	}
	f.remoteListErr = err
	f.remoteSyncing = false
	f.remoteMu.Unlock()
	f.remoteCfgMu.RUnlock()
	if err == nil {
		f.saveRemoteCache(ctx, gen, cacheSessions, "", rows, 1)
	}
	if groupErr == nil {
		f.saveRemoteCache(ctx, gen, cacheGroups, "", groups, 1)
	}
	// This path is the fallback when the gateway cannot push; the feed still
	// has to hear that new rows arrived. That is the remote feed only: the
	// rows this machine lists did not change, and a local list notice would
	// make every open window rebuild all of them on each fallback refresh.
	f.remoteFeed.wake()
	if groupsChanged {
		// A group decides how a local row is grouped, so its rows did change.
		f.bus.PublishList()
	}
}

// workspacesByKey maps a machine workspace's own ID to the server workspace it
// belongs to. The server keeps one key in one group, so the machine part of a
// member is not needed to find it.
func (f *Fleet) workspacesByKey() map[string]store.WorkspaceGroup {
	f.remoteMu.RLock()
	defer f.remoteMu.RUnlock()
	return groupsByKey(f.remoteGroups)
}

func groupsByKey(groups []store.WorkspaceGroup) map[string]store.WorkspaceGroup {
	out := map[string]store.WorkspaceGroup{}
	for _, group := range groups {
		for _, member := range group.Members {
			out[member.Key] = group
		}
	}
	return out
}

// invalidateRemoteRefresh lets the next list fetch a change just made on a
// remote machine instead of waiting out the refresh interval.
func (f *Fleet) invalidateRemoteRefresh() {
	f.remoteMu.Lock()
	f.remoteAt = time.Time{}
	f.remoteMu.Unlock()
}

// status names where the rows come from, for the window's footer.
func (f *Fleet) status(remoteErr error) string {
	status := "本机 · " + f.cfg.Machine
	// Remote mode off means this machine is the whole source, without a
	// gateway note in the footer.
	if !f.remoteConfigured() {
		return status
	}
	f.remoteMu.RLock()
	synced := f.remoteSynced
	f.remoteMu.RUnlock()
	if remoteErr != nil || (f.remoteClient() == nil && f.remoteError() != nil) {
		return status + " · 网关读取失败"
	}
	if f.remoteClient() == nil {
		return status + " · 未连接网关"
	}
	if !synced {
		return status + " · 网关同步中"
	}
	return status + " · 网关"
}

func (f *Fleet) correctActivity(ctx context.Context, rows []store.Session) {
	if f.db == nil {
		return
	}
	cutoff := time.Now().Add(-activityLookback)
	indexes := make(map[local.Key][]int, len(rows))
	for i, row := range rows {
		if row.Engine == "" || row.NativeID == "" || row.Updated.Before(cutoff) {
			continue
		}
		key := local.Key{Engine: row.Engine, NativeID: row.NativeID}
		indexes[key] = append(indexes[key], i)
	}
	keys := make([]local.Key, 0, len(indexes))
	for key := range indexes {
		keys = append(keys, key)
	}
	last, err := f.db.LastEvents(ctx, keys)
	if err != nil {
		return
	}
	for key, at := range last {
		for _, i := range indexes[key] {
			rows[i].Updated = at
		}
	}
}

func (f *Fleet) followNativeAfterFailure(ctx context.Context, rows []store.Session) {
	last := nativeActivityAfterFailure(ctx, f.db, f.manager, rows)
	now := time.Now()
	for i := range rows {
		key := local.Key{Engine: rows[i].Engine, NativeID: rows[i].NativeID}
		if at, ok := last[key]; ok {
			rows[i].Updated = at
			rows[i].Status = store.CollectedStatus(rows[i].State, at, now)
			rows[i].IncompleteReason = store.CollectedReason(rows[i].State, at, now)
		}
	}
}

// nativeActivityAfterFailure finds conversations whose own CLI wrote new
// events after a managed attempt failed, was interrupted, or found another writer.
func nativeActivityAfterFailure(ctx context.Context, db *local.Store, manager *session.Manager, rows []store.Session) map[local.Key]time.Time {
	if db == nil || manager == nil {
		return nil
	}
	failedAt := make(map[local.Key]time.Time)
	for _, row := range rows {
		if row.ManagedID == "" || (row.Status != store.StatusFailed &&
			!(row.Status == store.StatusIncomplete && (row.IncompleteReason == store.ReasonBusy || row.Engine == "codex"))) {
			continue
		}
		managed, err := manager.Get(ctx, row.ManagedID)
		if err != nil {
			continue
		}
		if row.Status == store.StatusIncomplete && managed.IncompleteReason != store.ReasonBusy &&
			managed.IncompleteReason != store.ReasonInterrupted {
			continue
		}
		failedAt[local.Key{Engine: row.Engine, NativeID: row.NativeID}] = managed.Updated
	}
	if len(failedAt) == 0 {
		return nil
	}
	keys := make([]local.Key, 0, len(failedAt))
	for key := range failedAt {
		keys = append(keys, key)
	}
	last, err := db.LastEvents(ctx, keys)
	if err != nil {
		return nil
	}
	for key, at := range last {
		if !at.After(failedAt[key]) {
			delete(last, key)
		}
	}
	return last
}
