//go:build darwin || linux

package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/store"
)

const (
	cacheSessions     = "sessions"
	cacheGroups       = "workspace-groups"
	cacheMachines     = "machines"
	cacheCatalog      = "catalog"
	cacheHistory      = "history"
	cacheResultWindow = "result-window"
	catalogRefresh    = 2 * time.Minute
	historyEntries    = 24
	historyEvents     = 400
	historyBytes      = 4 << 20
)

// remoteCacheScope is called with remoteCfgMu held. Credentials are only used
// to derive the namespace, never written into the cache.
func (f *Fleet) remoteCacheScope() string {
	if !f.remoteOn || f.remoteRejected {
		return ""
	}
	data, _ := json.Marshal([]string{f.cfg.Machine, f.remoteURL, f.remoteToken, f.remoteCA})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (f *Fleet) loadRemoteCache(ctx context.Context, kind, key string, dest any) bool {
	f.remoteCfgMu.RLock()
	defer f.remoteCfgMu.RUnlock()
	scope := f.remoteCacheScope()
	if scope == "" || f.db == nil {
		return false
	}
	found, _ := f.db.ClientCache(ctx, scope, kind, key, dest)
	return found
}

func (f *Fleet) saveRemoteCache(ctx context.Context, gen int, kind, key string, value any, limit int) {
	f.remoteCfgMu.RLock()
	defer f.remoteCfgMu.RUnlock()
	scope := f.remoteCacheScope()
	if scope != "" && f.db != nil && f.remoteGen == gen {
		_ = f.db.PutClientCache(ctx, scope, kind, key, value, limit)
	}
}

func (f *Fleet) forgetRemoteCache(ctx context.Context, gen int, kind, key string) {
	f.remoteCfgMu.RLock()
	defer f.remoteCfgMu.RUnlock()
	scope := f.remoteCacheScope()
	if scope != "" && f.db != nil && f.remoteGen == gen {
		_ = f.db.DeleteClientCache(ctx, scope, kind, key)
	}
}

func (f *Fleet) restoreRemoteCache() {
	if f.db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = f.db.KeepClientCacheScope(ctx, f.remoteCacheScope())
	f.loadRemoteCache(ctx, cacheSessions, "", &f.remoteRows)
	f.loadRemoteCache(ctx, cacheGroups, "", &f.remoteGroups)
}

func (f *Fleet) rejectRemoteCache(ctx context.Context, gen int, err error) bool {
	if !gatewayclient.IsStatus(err, http.StatusUnauthorized, http.StatusForbidden) {
		return false
	}
	f.remoteCfgMu.Lock()
	defer f.remoteCfgMu.Unlock()
	if gen != f.remoteGen {
		return true
	}
	f.remoteRejected = true
	if f.db != nil {
		_ = f.db.KeepClientCacheScope(ctx, "")
	}
	f.remoteMu.Lock()
	f.remoteRows, f.remoteGroups = nil, nil
	f.remoteListErr, f.remoteSynced, f.remoteSyncing = err, false, false
	f.remoteMu.Unlock()
	f.transcriptsMu.Lock()
	f.transcripts = nil
	f.transcriptsMu.Unlock()
	f.gwWatchMu.Lock()
	for _, watch := range f.gwWatches {
		watch.err, watch.revoked = err, true
		watch.notify()
	}
	f.gwWatchMu.Unlock()
	f.inventoryVersion.Add(1)
	f.remoteFeed.wake()
	return true
}

func (f *Fleet) authorizeRemoteCache(gen int) {
	f.remoteCfgMu.Lock()
	defer f.remoteCfgMu.Unlock()
	if gen == f.remoteGen {
		f.remoteRejected = false
	}
}

func (f *Fleet) saveHistory(ctx context.Context, gen int, key string, window store.Transcript) {
	if len(window.Events) > historyEvents {
		window.Events = window.Events[len(window.Events)-historyEvents:]
		window.HasEarlier, window.Previous = true, 0
	}
	data, err := json.Marshal(window)
	if err != nil || len(data) > historyBytes {
		// Retain an earlier usable page if an unusually large tool result
		// exceeds the cache quota.
		return
	}
	f.saveRemoteCache(ctx, gen, cacheHistory, key, json.RawMessage(data), historyEntries)
}

func (f *Fleet) fetchRemoteWindow(ctx context.Context, key string, r fleetRoute, tail int) (store.Transcript, error) {
	f.remoteCfgMu.RLock()
	client, gen := f.remote, f.remoteGen
	f.remoteCfgMu.RUnlock()
	if client == nil {
		return store.Transcript{}, f.remoteUnavailable("读取远端 session")
	}
	query, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	defer cancel()
	p := fleet.ReadParams{
		Ref: store.Ref{Machine: r.machine, Engine: r.engine, NativeID: r.native}, Raw: true, Tail: tail, SkipCanonical: true,
		Window: tail <= streamproto.MaxWatchTail,
	}
	if !p.Window {
		p.Tail++
	}
	window, err := client.Read(query, p)
	if err == nil && p.Window && !window.HasEarlier && len(window.Events) == tail {
		// An older gateway omits the cursor and may also omit HasEarlier.
		p.Window, p.Tail = false, tail+1
		window, err = client.Read(query, p)
	}
	if f.remoteGeneration() != gen {
		return store.Transcript{}, f.remoteUnavailable("远程配置已更改")
	}
	if gatewayclient.IsStatus(err, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound) {
		f.forgetRemoteCache(ctx, gen, cacheHistory, key)
		f.forgetResultCache(ctx, gen, (store.Ref{Machine: r.machine, Engine: r.engine, NativeID: r.native}).String())
	}
	if err == nil {
		window.Session = key
		if len(window.Events) > tail {
			window.HasEarlier, window.Previous = true, 0
			window.Events = window.Events[len(window.Events)-tail:]
		}
		window.Events = engine.Canonicalize(window.Events)
		f.saveHistory(ctx, gen, key, window)
	}
	return window, err
}

type cachedCatalog struct {
	At   time.Time
	Info store.MachineInfo
}

func (f *Fleet) notifyInventoryChange(before, after any) bool {
	if reflect.DeepEqual(before, after) {
		return false
	}
	f.inventoryVersion.Add(1)
	f.remoteFeed.wake()
	return true
}

// refreshInventory runs outside the settings request. A failed refresh keeps
// the last snapshot and an individual machine cannot hold up the others.
func (f *Fleet) refreshInventory(ctx context.Context) error {
	f.remoteCfgMu.RLock()
	client, gen := f.remote, f.remoteGen
	f.remoteCfgMu.RUnlock()
	if client == nil {
		return nil
	}
	request, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	machines, err := client.Machines(request)
	cancel()
	if err != nil {
		f.rejectRemoteCache(ctx, gen, err)
		return err
	}
	f.authorizeRemoteCache(gen)
	var previous []store.MachineStatus
	f.loadRemoteCache(ctx, cacheMachines, "", &previous)
	f.saveRemoteCache(ctx, gen, cacheMachines, "", machines, 1)
	// Heartbeats advance LastSeen frequently. Only changes that affect the
	// displayed membership or online state invalidate open settings.
	machineStates := func(rows []store.MachineStatus) map[string]bool {
		out := make(map[string]bool, len(rows))
		for _, row := range rows {
			out[row.Machine] = row.Online
		}
		return out
	}
	f.notifyInventoryChange(machineStates(previous), machineStates(machines))

	slots := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, machine := range machines {
		if machine.Machine == f.cfg.Machine || ctx.Err() != nil {
			continue
		}
		name := machine.Machine
		var old cachedCatalog
		if f.loadRemoteCache(ctx, cacheCatalog, name, &old) && time.Since(old.At) < catalogRefresh {
			continue
		}
		wg.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				return
			}
			request, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
			info, err := client.Machine(request, name)
			cancel()
			if err != nil {
				if gatewayclient.IsStatus(err, http.StatusNotFound, http.StatusForbidden, http.StatusUnauthorized) {
					f.forgetRemoteCache(ctx, gen, cacheCatalog, name)
					f.notifyInventoryChange(old.Info, store.MachineInfo{})
				}
				return
			}
			f.saveRemoteCache(ctx, gen, cacheCatalog, name, cachedCatalog{At: time.Now(), Info: info}, 1000)
			f.notifyInventoryChange(old.Info, info)
		})
	}
	wg.Wait()
	return nil
}
