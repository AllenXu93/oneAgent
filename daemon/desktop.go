//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

func (f *Fleet) saveDesktopState(ctx context.Context, update store.DesktopUpdate) error {
	if err := f.db.SaveDesktopState(ctx, update); err != nil {
		return err
	}
	for _, e := range update.Entries {
		if e.Kind == "pinned" || e.Kind == "followed" {
			f.bus.PublishList()
			f.remoteFeed.wake()
			break
		}
	}
	return nil
}

type flagsBackend interface {
	SetSessionFlags(context.Context, map[string]store.SessionFlags) error
}

type flagAttempt struct {
	flags store.SessionFlags
	at    time.Time
}

// mergeSessionFlags reconciles the two independent choices by their last
// change, including explicit removals. Never upload keys unknown to the gateway.
func (f *Fleet) mergeSessionFlags(rows []FleetRow) {
	if f.db == nil || len(rows) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), remoteQueryTimeout)
	defer cancel()
	local, err := f.db.DesktopFlags(ctx)
	if err != nil {
		log.Printf("读取会话标记: %v", err)
		return
	}
	var incoming store.DesktopUpdate
	outgoing := map[string]store.SessionFlags{}
	for i := range rows {
		row := &rows[i]
		saved := local[row.Key]
		var send store.SessionFlags
		merge := func(kind string, disk store.SessionFlag, cloud, upload *store.SessionFlag) {
			switch {
			case cloud.At > disk.At || (cloud.At == disk.At && cloud.Value != disk.Value):
				data, _ := json.Marshal(cloud)
				incoming.Entries = append(incoming.Entries, store.DesktopEntry{Kind: kind, Key: row.Key, Value: data, Revision: cloud.At})
			case disk.At > cloud.At:
				*cloud = disk
				*upload = disk
			}
		}
		merge("pinned", saved.Pin, &row.Pin, &send.Pin)
		merge("followed", saved.Follow, &row.Follow, &send.Follow)
		if send != (store.SessionFlags{}) && row.NativeID != "" {
			ref := row.Ref
			if ref.Machine == "" {
				ref.Machine = f.cfg.Machine
			}
			if _, readonly := ref.ManagedCompletionID(); !readonly {
				outgoing[ref.String()] = send
			}
		}
	}
	if len(incoming.Entries) > 0 {
		if err := f.db.SaveDesktopState(ctx, incoming); err != nil {
			log.Printf("保存会话标记: %v", err)
		}
	}
	if len(outgoing) > 0 {
		f.shareFlags(outgoing)
	}
}

func (f *Fleet) shareFlags(changes map[string]store.SessionFlags) {
	f.remoteCfgMu.RLock()
	defer f.remoteCfgMu.RUnlock()
	client, ok := f.remote.(flagsBackend)
	if !ok || !f.remoteOn || f.remoteRejected {
		return
	}
	f.remoteMu.RLock()
	defer f.remoteMu.RUnlock()
	if !f.remoteSynced {
		return
	}
	f.flagsMu.Lock()
	defer f.flagsMu.Unlock()
	if f.flagAttempts == nil || f.flagsGen != f.remoteGen {
		f.flagAttempts = map[string]flagAttempt{}
		f.flagsGen = f.remoteGen
	}
	send := map[string]store.SessionFlags{}
	for _, row := range f.remoteRows {
		key := row.Ref.String()
		flags, found := changes[key]
		if !found {
			continue
		}
		last := f.flagAttempts[key]
		if last.flags == flags && time.Since(last.at) < remoteRefreshEvery {
			continue
		}
		f.flagAttempts[key] = flagAttempt{flags, time.Now()}
		send[key] = flags
	}
	if len(send) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), remoteQueryTimeout)
		defer cancel()
		if err := client.SetSessionFlags(ctx, send); err != nil {
			log.Printf("同步会话标记: %v", err)
		}
	}()
}

// Only rebuild the local feed when a gateway push changes this machine's marks.
func (f *Fleet) localMarksChanged(before, after []store.Session) bool {
	type marks struct {
		read  time.Time
		flags store.SessionFlags
	}
	previous := map[store.Ref]marks{}
	for _, row := range before {
		if row.Machine == f.cfg.Machine {
			previous[row.Ref] = marks{row.ReadAt, row.SessionFlags}
		}
	}
	for _, row := range after {
		if row.Machine == f.cfg.Machine {
			if old, ok := previous[row.Ref]; !ok || old != (marks{row.ReadAt, row.SessionFlags}) {
				return true
			}
		}
	}
	return false
}
