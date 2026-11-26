//go:build darwin || linux

package daemon

import (
	"context"
	"fmt"
	"reflect"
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
	for {
		msg := FleetFeedMessage{Source: FleetSourceLocal, Status: status}
		if rows, err := f.localRows(ctx); err != nil {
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
				waiting = false
			case <-busWake:
				changes := f.bus.ChangesSince(busCursor)
				busCursor = changes.Next
				if !changes.List && !changes.Overflow {
					// A transcript grew. Windows following that conversation
					// read it; the rows a list feed sends did not change.
					continue
				}
				// Merge the rest of the burst, so a turn that finishes several
				// sessions does not rebuild the rows once per notice.
				quiet := time.NewTimer(feedListMerge)
				for merge := true; merge; {
					select {
					case <-ctx.Done():
						quiet.Stop()
						return ctx.Err()
					case <-quiet.C:
						merge = false
					case <-busWake:
						more := f.bus.ChangesSince(busCursor)
						busCursor = more.Next
						if more.List || more.Overflow {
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
				f.invalidateLocalRows()
				waiting = false
			}
		}
	}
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
