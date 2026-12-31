//go:build darwin || linux

package daemon

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

func (d *daemon) relayDrafts(ctx context.Context, service *Conversations, route config.Upload) error {
	client, err := gatewayclient.Open(gatewayclient.GatewayOptions(route))
	if err != nil {
		return err
	}
	acceptCommands := d.cfg.Remote.AcceptCommands && d.cfg.LiveDrafts.URL == ""
	for ctx.Err() == nil {
		openStream := client.MachineStream
		if acceptCommands {
			openStream = client.MachineTerminalStream
		}
		conn, err := openStream(ctx, d.cfg.Machine)
		if err == nil {
			d.serveDraftWatches(ctx, service, conn, client, acceptCommands)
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

func (d *daemon) serveDraftWatches(ctx context.Context, service *Conversations, conn *gatewayclient.Stream, client *gatewayclient.Client, acceptCommands bool) {
	ctx, cancel := context.WithCancel(ctx)
	var tasks sync.WaitGroup
	defer tasks.Wait()
	defer cancel()
	watches := map[string]context.CancelFunc{}
	terminals := make(chan struct{}, 4)
	for {
		req, err := conn.ReceiveWatch(ctx)
		if err != nil {
			return
		}
		if req.Op == streamproto.OpCommandsReady {
			if acceptCommands {
				select {
				case d.commandWake <- struct{}{}:
				default:
				}
			}
			continue
		}
		ref, err := store.ParseRef(req.Session)
		if err != nil || ref.Machine != d.cfg.Machine {
			continue
		}
		switch req.Op {
		case streamproto.OpTerminalOpen:
			if !acceptCommands || req.TerminalID == "" {
				continue
			}
			select {
			case terminals <- struct{}{}:
				tasks.Go(func() {
					defer func() { <-terminals }()
					d.publishTerminal(ctx, client, ref, req.TerminalID)
				})
			default:
			}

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
						if len(drafts) >= streamproto.MaxDraftStreams {
							drafts = drafts[1:]
						}
						event.Text = draftPrefix(event.Text, streamproto.MaxDraftText)
						drafts = append(drafts, event)
					} else if event.DeltaSnapshot {
						drafts[index].Text = draftPrefix(event.Text, streamproto.MaxDraftText)
					} else if remaining := streamproto.MaxDraftText - len(drafts[index].Text); remaining > 0 {
						drafts[index].Text += draftPrefix(event.Text, remaining)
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

// Keep a UTF-8 boundary so JSON encoding cannot expand a cut rune into
// replacement characters and invalidate the next patch's prefix.
func draftPrefix(text string, n int) string {
	if len(text) <= n {
		return text
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n]
}
