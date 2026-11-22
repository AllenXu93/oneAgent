//go:build darwin || linux

package daemon

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/gatewayclient"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/streamproto"
)

func (d *daemon) relayDrafts(ctx context.Context, service *Conversations) error {
	client, err := gatewayclient.Open(gatewayclient.Options{
		URL: d.cfg.Upload.URL, Token: d.cfg.Upload.Token, CA: d.cfg.Upload.CA,
	})
	if err != nil {
		return err
	}
	for ctx.Err() == nil {
		conn, err := client.MachineStream(ctx, d.cfg.Machine)
		if err == nil {
			d.serveDraftWatches(ctx, service, conn)
			_ = conn.Close()
		}
		// An older gateway still receives regular collector uploads.
		if gatewayclient.IsStatus(err, http.StatusUnauthorized, http.StatusForbidden) {
			return err
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
	return nil
}

func (d *daemon) serveDraftWatches(ctx context.Context, service *Conversations, conn *gatewayclient.Stream) {
	ctx, cancel := context.WithCancel(ctx)
	var tasks sync.WaitGroup
	defer tasks.Wait()
	defer cancel()
	watches := map[string]context.CancelFunc{}
	for {
		req, err := conn.ReceiveWatch(ctx)
		if err != nil {
			return
		}
		ref, err := store.ParseRef(req.Session)
		if err != nil || ref.Machine != d.cfg.Machine {
			continue
		}
		switch req.Op {
		case streamproto.OpWatch:
			if watches[req.Session] != nil || len(watches) >= 32 {
				continue
			}
			watchCtx, stop := context.WithCancel(ctx)
			watches[req.Session] = stop
			tasks.Go(func() { relaySessionDrafts(watchCtx, service, conn, ref) })
		case streamproto.OpUnwatch:
			if stop := watches[req.Session]; stop != nil {
				stop()
				delete(watches, req.Session)
			}
		}
	}
}

func relaySessionDrafts(ctx context.Context, service *Conversations, conn *gatewayclient.Stream, ref store.Ref) {
	type draftUpdate struct {
		events   []engine.Event
		terminal bool
	}
	updates := make(chan draftUpdate, 1)
	followCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		var drafts []engine.Event
		for followCtx.Err() == nil {
			_ = service.Follow(followCtx, ConversationFollow{
				ConversationRead: ConversationRead{ID: ref.Engine + ":" + ref.NativeID, Raw: true, Tail: 1},
				Deltas:           true,
			}, func(page ConversationUpdate) error {
				changed := false
				for _, event := range page.Events {
					if event.StreamID == "" || (event.Type != engine.TypeAssistantDelta && event.Type != engine.TypeThinkingDelta) {
						continue
					}
					if len(drafts) > 0 && event.TurnID != drafts[0].TurnID {
						drafts = nil
					}
					index := slices.IndexFunc(drafts, func(item engine.Event) bool { return item.StreamID == event.StreamID })
					if index < 0 {
						if len(drafts) >= 8 {
							drafts = drafts[1:]
						}
						event.Text = event.Text[:min(len(event.Text), 8<<10)]
						drafts = append(drafts, event)
					} else if event.DeltaSnapshot {
						drafts[index].Text = event.Text[:min(len(event.Text), 8<<10)]
					} else if remaining := 8<<10 - len(drafts[index].Text); remaining > 0 {
						drafts[index].Text += event.Text[:min(len(event.Text), remaining)]
					}
					changed = true
				}
				terminal := session.Terminal(page.Status)
				if len(drafts) > 0 && (changed || terminal) {
					select {
					case <-updates:
					default:
					}
					select {
					case updates <- draftUpdate{events: slices.Clone(drafts), terminal: terminal}:
					case <-followCtx.Done():
						return followCtx.Err()
					}
				}
				return nil
			})
			select {
			case <-followCtx.Done():
			case <-time.After(time.Second):
			}
		}
	}()

	timer := time.NewTicker(40 * time.Millisecond)
	defer timer.Stop()
	var expire time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			var update draftUpdate
			select {
			case update = <-updates:
				expire = time.Time{}
				if update.terminal {
					expire = time.Now().Add(15 * time.Second)
				}
			default:
				if expire.IsZero() || time.Now().Before(expire) {
					continue
				}
				expire = time.Time{}
			}
			sendCtx, done := context.WithTimeout(ctx, remoteQueryTimeout)
			err := conn.PublishDrafts(sendCtx, ref.String(), streamproto.DraftSnapshot{Events: update.events})
			done()
			if err != nil {
				return
			}
		}
	}
}
