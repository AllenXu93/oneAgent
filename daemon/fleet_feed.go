//go:build darwin || linux

package daemon

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

// The feed sources a window composes. Local rows come from this machine's
// stores; remote rows come from the gateway through the daemon. They are sent
// as two streams so each window can decide for itself what to show.
const (
	FleetSourceLocal  = "local"
	FleetSourceRemote = "remote"
)

// fleetFeedEvery is how often the local feed looks at this machine's stores.
// The window no longer asks; the daemon diffs here, where the stores are, and
// sends only what changed.
const fleetFeedEvery = time.Second

// feedListMerge merges the list notices of one burst into a single rebuild. A
// turn ending in several sessions, or a send that changes both the queue and
// the status, publishes more than once within a few milliseconds.
const feedListMerge = 150 * time.Millisecond

// feedListMax bounds that merge. A CLI writing its transcript publishes a list
// notice on every append, so a quiet-period-only merge would wait for a pause
// that a running turn never gives; without the bound the feed would send
// nothing until the turn ended. A list that is at most a second old is enough
// for the rows a window shows.
const feedListMax = time.Second

// FleetFeedMessage is one push of a feed. A full message replaces the source's
// rows, which is what every connection gets first and what a reconnected
// window needs. A later message names the rows that changed and the keys that
// no longer match. Status is the feed's line for the window's footer and Error
// says why the source is missing rows.
type FleetFeedMessage struct {
	Source           string     `json:"source"`
	Full             bool       `json:"full,omitempty"`
	Rows             []FleetRow `json:"rows,omitempty"`
	Upsert           []FleetRow `json:"upsert,omitempty"`
	Removed          []string   `json:"removed,omitempty"`
	Status           string     `json:"status,omitempty"`
	Error            string     `json:"error,omitempty"`
	InventoryChanged bool       `json:"inventory_changed,omitempty"`
}

// wakeFeed coalesces change notices for the connections following a feed. A
// change that arrives while a wake is pending costs no extra wake: the
// follower reads the latest state either way.
type wakeFeed struct {
	mu   sync.Mutex
	subs map[chan struct{}]struct{}
}

func newWakeFeed() *wakeFeed {
	return &wakeFeed{subs: map[chan struct{}]struct{}{}}
}

func (w *wakeFeed) watch() (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	w.mu.Lock()
	w.subs[ch] = struct{}{}
	w.mu.Unlock()
	return ch, func() {
		w.mu.Lock()
		delete(w.subs, ch)
		w.mu.Unlock()
	}
}

func (w *wakeFeed) wake() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for ch := range w.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// FollowList streams one feed until ctx ends. The first message is always a
// full snapshot; after that only changes are sent.
func (f *Fleet) FollowList(ctx context.Context, source string, send func(FleetFeedMessage) error) error {
	switch source {
	case FleetSourceLocal:
		return f.followLocalRows(ctx, send)
	case FleetSourceRemote:
		return f.followRemoteRows(ctx, send)
	}
	return fmt.Errorf("未知数据源 %q", source)
}

func (f *Fleet) followLocalRows(ctx context.Context, send func(FleetFeedMessage) error) error {
	// A bus wake means a writer finished, so the feed reads the stores again.
	// Without a bus (an embedded host), keep the one-second scan; the fallback
	// ticker is the minute-long full alignment either way.
	period := fleetFeedEvery
	var busCursor uint64
	var busWake <-chan struct{}
	if f.bus != nil {
		var stop func()
		busCursor, busWake, stop = f.bus.Subscribe()
		defer stop()
		period = time.Minute
	}
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	status := "本机 · " + f.cfg.Machine
	var last map[string]FleetRow
	lastErr := ""
	first := true
	// The zero scope rebuilds the whole list, which is what the first message
	// and the one-minute alignment need.
	scope := feedScope{}
	for {
		msg := FleetFeedMessage{Source: FleetSourceLocal, Status: status}
		switch {
		case first || scope.mode == scopeWholeList:
			rows, err := f.localRows(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				msg.Error = "列出 session: " + err.Error()
			} else {
				built, routes, stored := f.fleetRowsFrom(rows, f.workspacesByKey())
				f.rememberFleetRows(routes, stored)
				if first {
					msg.Full, msg.Rows = true, built
				} else {
					msg.Upsert, msg.Removed = diffFleetRows(last, built)
				}
				last = indexFleetRows(built)
			}
		case scope.mode == scopeSome:
			// Only the sessions named by the burst are read. A transcript that
			// grows changes one row; rebuilding every row for it is what made
			// an open window the daemon's largest cost while a turn ran.
			rows, err := f.localRowsFor(ctx, scope.refs)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				msg.Error = "列出 session: " + err.Error()
			} else {
				built, routes, stored := f.fleetRowsFrom(rows, f.workspacesByKey())
				f.rememberFleetRows(routes, stored)
				msg.Upsert, msg.Removed = mergeScopedRows(last, built, scope.previous)
				f.forgetFleetRows(msg.Removed)
			}
		}
		scope = feedScope{}
		if first || msg.Error != lastErr || len(msg.Upsert) > 0 || len(msg.Removed) > 0 {
			if err := send(msg); err != nil {
				return err
			}
		}
		lastErr, first = msg.Error, false
		if f.bus == nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
			continue
		}
		for waiting := true; waiting; {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
				busCursor = f.bus.ChangesSince(busCursor).Next
				f.invalidateLocalRows()
				scope = feedScope{}
				waiting = false
			case <-busWake:
				changes := f.bus.ChangesSince(busCursor)
				busCursor = changes.Next
				if !changes.List && !changes.Overflow {
					// A transcript grew. Windows following that conversation
					// read it; the rows a list feed sends did not change.
					continue
				}
				keys, overflow := changes.Keys, changes.Overflow
				// Merge the rest of the burst, so a turn that finishes several
				// sessions does not rebuild the rows once per notice.
				quiet := time.NewTimer(feedListMerge)
				latest := time.NewTimer(feedListMax)
				for merge := true; merge; {
					select {
					case <-ctx.Done():
						quiet.Stop()
						latest.Stop()
						return ctx.Err()
					case <-quiet.C:
						merge = false
					case <-latest.C:
						// The writer never paused; send what we have. The
						// notice that follows starts the next merge.
						merge = false
					case <-busWake:
						more := f.bus.ChangesSince(busCursor)
						busCursor = more.Next
						if more.List || more.Overflow {
							keys = append(keys, more.Keys...)
							overflow = overflow || more.Overflow
							if !quiet.Stop() {
								select {
								case <-quiet.C:
								default:
								}
							}
							quiet.Reset(feedListMerge)
						}
					}
				}
				quiet.Stop()
				latest.Stop()
				f.invalidateLocalRows()
				scope = f.scopeFrom(ctx, last, keys, overflow)
				waiting = false
			}
		}
	}
}

// maxScopedKeys bounds a partial list update. A burst that names more sessions
// than this is cheaper to answer with one whole-list build.
const maxScopedKeys = 32

type scopeMode int

const (
	// scopeWholeList rebuilds every row.
	scopeWholeList scopeMode = iota
	// scopeSome reads only the named sessions.
	scopeSome
	// scopeNone found that the burst changes no row the list shows.
	scopeNone
)

// feedScope is what the next list build reads. previous maps each session read
// to the fleet keys the window was last sent it under, so a row that moved to
// another key names the old one in the same message.
type feedScope struct {
	mode     scopeMode
	refs     []store.Ref
	previous map[store.Ref][]string
}

// scopeFrom decides how much of the list a burst changes. A key the feed
// already sent names one row. A key it never sent names a session through the
// manager, and either row is new, which is a whole-list change, or the list
// hides it (a subagent's transcript, or one in an excluded directory), which
// changes nothing.
func (f *Fleet) scopeFrom(ctx context.Context, last map[string]FleetRow, keys []string, overflow bool) feedScope {
	if overflow || len(keys) == 0 || len(last) == 0 {
		return feedScope{}
	}
	// A burst names a session once per commit, so the same key repeats. The
	// limit is on sessions, not notices.
	named := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		named[key] = struct{}{}
	}
	if len(named) > maxScopedKeys {
		return feedScope{}
	}
	byBusKey, byRef := indexSentRows(last)
	out := feedScope{mode: scopeSome, previous: map[store.Ref][]string{}}
	seen := make(map[string]bool, len(named))
	for _, busKey := range keys {
		fleetKeys, known := byBusKey[busKey]
		if !known {
			// A managed run publishes its own ID, and an older run keeps doing
			// so after the conversation's row moved to a newer run. Resolve the
			// ID to the session, then to the row the window holds for it.
			ref, listable := f.busKeyRef(ctx, busKey)
			if !listable {
				continue
			}
			fleetKeys = byRef[ref]
			if len(fleetKeys) == 0 {
				// A session the window was never sent is a new row.
				return feedScope{}
			}
		}
		for _, fleetKey := range fleetKeys {
			if seen[fleetKey] {
				continue
			}
			seen[fleetKey] = true
			row := last[fleetKey]
			if row.NativeID == "" {
				// A managed session with no collected transcript is not read
				// by ref.
				return feedScope{}
			}
			ref := store.Ref{Engine: row.Engine, NativeID: row.NativeID}
			out.previous[ref] = append(out.previous[ref], fleetKey)
			out.refs = append(out.refs, ref)
		}
	}
	if len(out.refs) == 0 {
		return feedScope{mode: scopeNone}
	}
	return out
}

// indexSentRows names each row the window holds by every key a notice may use:
// the row's own key (a managed conversation keeps its first run's ID), the
// conversation's engine:native, and the current run's ID. byRef lets a notice
// that only names some run of the conversation find the same row.
func indexSentRows(last map[string]FleetRow) (byBusKey map[string][]string, byRef map[store.Ref][]string) {
	byBusKey = make(map[string][]string, 3*len(last))
	byRef = make(map[store.Ref][]string, len(last))
	for key, row := range last {
		byBusKey[key] = append(byBusKey[key], key)
		if row.NativeID != "" {
			ref := store.Ref{Engine: row.Engine, NativeID: row.NativeID}
			byRef[ref] = append(byRef[ref], key)
			busKey := row.Engine + ":" + row.NativeID
			byBusKey[busKey] = append(byBusKey[busKey], key)
		}
		if row.ManagedID != "" {
			byBusKey[row.ManagedID] = append(byBusKey[row.ManagedID], key)
		}
	}
	return byBusKey, byRef
}

// busKeyRef resolves a key a notice named to the session it is about, and
// reports whether the list shows that session. A key is engine:native or a
// managed run's ID; the manager answers for a run, which is how a notice about
// an older run reaches the conversation's row.
func (f *Fleet) busKeyRef(ctx context.Context, busKey string) (store.Ref, bool) {
	if engineName, nativeID, ok := strings.Cut(busKey, ":"); ok && nativeID != "" {
		ref := store.Ref{Engine: engineName, NativeID: nativeID}
		row, err := f.db.GetSession(ctx, ref)
		return ref, err == nil && row.Parent == ""
	}
	run, err := f.manager.Get(ctx, busKey)
	if err != nil {
		return store.Ref{}, false
	}
	if run.NativeID == "" {
		// A run that has not reported a transcript yet is shown from its
		// managed record, which is not read by ref.
		return store.Ref{}, true
	}
	ref := store.Ref{Engine: run.Engine, NativeID: run.NativeID}
	row, err := f.db.GetSession(ctx, ref)
	return ref, err == nil && row.Parent == ""
}

// mergeScopedRows applies a partial build to the rows the window holds. A row
// that changed is upserted, a row that moved to another key names the old key
// as removed, and a row the list no longer shows is removed.
func mergeScopedRows(last map[string]FleetRow, built []FleetRow, previous map[store.Ref][]string) (upsert []FleetRow, removed []string) {
	current := make(map[string]struct{}, len(built))
	for _, row := range built {
		current[row.Key] = struct{}{}
		if old, ok := last[row.Key]; !ok || !reflect.DeepEqual(old, row) {
			upsert = append(upsert, row)
		}
		last[row.Key] = row
	}
	for _, keys := range previous {
		for _, key := range keys {
			if _, ok := current[key]; ok {
				continue
			}
			delete(last, key)
			removed = append(removed, key)
		}
	}
	return upsert, removed
}

func (f *Fleet) followRemoteRows(ctx context.Context, send func(FleetFeedMessage) error) error {
	wake, stop := f.remoteFeed.watch()
	defer stop()
	// Without a push connection the gateway is still read on a timer, so an
	// older gateway or a blocked WebSocket keeps the remote rows moving.
	fallback := time.NewTicker(remoteRefreshEvery)
	defer fallback.Stop()
	var last map[string]FleetRow
	lastStatus, lastErr := "", ""
	lastInventory := f.inventoryVersion.Load()
	first := true
	for {
		rows, status, errText := f.remoteFeedRows()
		msg := FleetFeedMessage{Source: FleetSourceRemote, Status: status, Error: errText}
		inventory := f.inventoryVersion.Load()
		msg.InventoryChanged = inventory != lastInventory
		if first {
			msg.Full, msg.Rows = true, rows
		} else {
			msg.Upsert, msg.Removed = diffFleetRows(last, rows)
		}
		if first || msg.InventoryChanged || status != lastStatus || errText != lastErr || len(msg.Upsert) > 0 || len(msg.Removed) > 0 {
			if err := send(msg); err != nil {
				return err
			}
		}
		last, lastStatus, lastErr, first = indexFleetRows(rows), status, errText, false
		lastInventory = inventory
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wake:
		case <-fallback.C:
			if f.remoteClient() != nil && !f.gatewayConnected() {
				f.startRemoteRefresh()
			}
		}
	}
}

// remoteFeedRows returns the gateway's rows as a window shows them: this
// machine's own rows are left out, since its local feed is fresher, and the
// server's workspace groups name the ones that were merged.
func (f *Fleet) remoteFeedRows() ([]FleetRow, string, string) {
	f.remoteMu.RLock()
	cached := append([]store.Session(nil), f.remoteRows...)
	groups := append([]store.WorkspaceGroup(nil), f.remoteGroups...)
	synced, listErr := f.remoteSynced, f.remoteListErr
	f.remoteMu.RUnlock()

	kept := make([]store.Session, 0, len(cached))
	for _, row := range cached {
		if row.Machine != f.cfg.Machine {
			kept = append(kept, row)
		}
	}
	rows, routes, stored := f.fleetRowsFrom(kept, groupsByKey(groups))
	f.rememberFleetRows(routes, stored)
	status, errText := f.remoteFeedStatus(synced, listErr)
	return rows, status, errText
}

// remoteFeedStatus names where the remote rows come from. An empty status means
// there is no gateway to name.
func (f *Fleet) remoteFeedStatus(synced bool, listErr error) (string, string) {
	if !f.remoteConfigured() {
		return "", ""
	}
	switch {
	case f.remoteClient() == nil && f.remoteError() != nil:
		return "网关读取失败", f.remoteError().Error()
	case f.remoteClient() == nil:
		return "未连接网关", "未连接网关"
	case listErr != nil:
		return "网关读取失败", listErr.Error()
	case !synced:
		return "网关同步中", ""
	}
	return "网关", ""
}

func indexFleetRows(rows []FleetRow) map[string]FleetRow {
	out := make(map[string]FleetRow, len(rows))
	for _, row := range rows {
		out[row.Key] = row
	}
	return out
}

// diffFleetRows names the rows that appeared or changed and the keys that are
// gone. The gateway sends whole rows, so a byte-for-byte comparison is enough.
func diffFleetRows(prev map[string]FleetRow, next []FleetRow) ([]FleetRow, []string) {
	var upsert []FleetRow
	seen := make(map[string]struct{}, len(next))
	for _, row := range next {
		seen[row.Key] = struct{}{}
		if old, ok := prev[row.Key]; !ok || !reflect.DeepEqual(old, row) {
			upsert = append(upsert, row)
		}
	}
	var removed []string
	for key := range prev {
		if _, ok := seen[key]; !ok {
			removed = append(removed, key)
		}
	}
	return upsert, removed
}
