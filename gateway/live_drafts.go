//go:build darwin || linux

package gateway

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/gatewayhttp"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/store"
)

type liveDrafts struct {
	mu       sync.Mutex
	viewers  map[store.Ref]int
	machines map[string]*liveMachine
	drafts   map[store.Ref]streamproto.DraftState
	changed  chan struct{}
}

type liveMachine struct {
	wake      chan struct{}
	commands  chan struct{}
	ctx       context.Context
	cancel    context.CancelFunc
	publisher string
	terminal  bool
	invites   chan streamproto.Request
	id        string
	watches   map[string]bool
	relays    map[string]bool
	relayMu   sync.Mutex
}

func newLiveDrafts() *liveDrafts {
	return &liveDrafts{viewers: map[store.Ref]int{}, machines: map[string]*liveMachine{}, drafts: map[store.Ref]streamproto.DraftState{}, changed: make(chan struct{}, 1)}
}

func (l *liveDrafts) watch(ref store.Ref, opening bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	before := l.viewers[ref]
	if opening {
		l.viewers[ref]++
	} else if l.viewers[ref] > 1 {
		l.viewers[ref]--
	} else {
		delete(l.viewers, ref)
	}
	if (before > 0) == (l.viewers[ref] > 0) {
		return
	}
	select {
	case l.changed <- struct{}{}:
	default:
	}
	if machine := l.machines[ref.Machine]; machine != nil {
		select {
		case machine.wake <- struct{}{}:
		default:
		}
	}
}

func (l *liveDrafts) sessions(machine string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var refs []string
	for ref := range l.viewers {
		if ref.Machine == machine {
			refs = append(refs, ref.String())
		}
	}
	slices.Sort(refs)
	return refs[:min(len(refs), 32)]
}

func (l *liveDrafts) refs() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var refs []string
	for ref := range l.viewers {
		refs = append(refs, ref.String())
	}
	return refs
}

func (l *liveDrafts) wakeCommands(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if conn := l.machines[name]; conn != nil {
		select {
		case conn.commands <- struct{}{}:
		default:
		}
	}
}

func (l *liveDrafts) wakePublishers(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for machine, conn := range l.machines {
		if name == "" || name == machine {
			select {
			case conn.wake <- struct{}{}:
			default:
			}
		}
	}
}

func (g *Gateway) liveSnapshot(ctx context.Context, ref store.Ref) ([]engine.Event, error) {
	g.live.mu.Lock()
	events, local := g.live.drafts[ref].Events, g.live.machines[ref.Machine] != nil
	g.live.mu.Unlock()
	if local || g.shared == nil {
		return events, nil
	}
	query, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return g.shared.LiveDraft(query, ref)
}

func (l *liveDrafts) clearMachine(machine string) {
	for ref := range l.drafts {
		if ref.Machine == machine {
			delete(l.drafts, ref)
		}
	}
}

// ingestLive connects the publishing machine to the viewers of its sessions.
// A publisher is authenticated with its existing upload credential.
func (g *Gateway) ingestLive(w http.ResponseWriter, r *http.Request) error {
	name := r.URL.Query().Get("machine")
	if err := g.checkIngestMachine(r, name); err != nil {
		return err
	}
	ws, err := gatewayhttp.AcceptStream(w, r)
	if err != nil {
		return nil
	}
	ws.SetReadLimit(512 << 10)
	ctx, cancel := context.WithCancel(r.Context())
	conn := &liveMachine{
		wake: make(chan struct{}, 1), ctx: ctx, cancel: cancel,
		publisher: authOf(r).Name, terminal: r.URL.Query().Get("terminal") == "1",
		invites: make(chan streamproto.Request, machineTerminals), id: rand.Text(),
	}
	if r.URL.Query().Get("commands") == "1" {
		conn.commands = make(chan struct{}, 1)
	}
	g.live.mu.Lock()
	if old := g.live.machines[name]; old != nil {
		old.cancel()
		g.live.clearMachine(name)
	}
	g.live.machines[name] = conn
	g.live.mu.Unlock()
	defer func() {
		cancel()
		_ = ws.CloseNow()
		g.live.mu.Lock()
		if g.live.machines[name] == conn {
			delete(g.live.machines, name)
			g.live.clearMachine(name)
		}
		g.live.mu.Unlock()
		if g.shared != nil {
			conn.relayMu.Lock()
			defer conn.relayMu.Unlock()
			cleanup, stop := context.WithTimeout(context.Background(), 2*time.Second)
			_ = g.shared.ClearLiveDrafts(cleanup, conn.id)
			stop()
		}
		g.hub.publish(store.Ref{Machine: name}, streamDrafts)
	}()
	g.hub.publish(store.Ref{Machine: name}, streamDrafts)
	select {
	case conn.wake <- struct{}{}:
	default:
	}
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				ping, stop := context.WithTimeout(ctx, streamWriteTimeout)
				err := ws.Ping(ping)
				stop()
				if err != nil {
					return
				}
			}
		}
	}()
	go func() {
		defer cancel()
		var refresh <-chan time.Time
		if g.shared != nil {
			ticker := time.NewTicker(10 * time.Second)
			defer ticker.Stop()
			refresh = ticker.C
		}
		current := map[string]bool{}
		for {
			select {
			case <-ctx.Done():
				return
			case <-conn.commands:
				if !writeLiveWatch(ctx, ws, streamproto.OpCommandsReady, "") {
					return
				}
				continue
			case invite := <-conn.invites:
				write, stop := context.WithTimeout(ctx, streamWriteTimeout)
				err := wsjson.Write(write, ws, invite)
				stop()
				if err != nil {
					return
				}
			case <-conn.wake:
			case <-refresh:
			}
			refs := g.live.sessions(name)
			relays := map[string]bool{}
			if g.shared != nil {
				query, stop := context.WithTimeout(ctx, 2*time.Second)
				shared, err := g.shared.LiveWatches(query, g.streamNode, name)
				stop()
				if err == nil {
					for _, watch := range shared {
						refs = append(refs, watch.Ref)
						if watch.Remote {
							relays[watch.Ref] = true
						}
					}
				} else {
					for ref := range current {
						refs = append(refs, ref)
					}
					g.live.mu.Lock()
					relays = conn.relays
					g.live.mu.Unlock()
				}
			}
			slices.Sort(refs)
			refs = slices.Compact(refs)
			next := map[string]bool{}
			for _, ref := range refs[:min(len(refs), 32)] {
				next[ref] = true
			}
			g.live.mu.Lock()
			previousRelays := conn.relays
			conn.watches, conn.relays = next, relays
			for key := range current {
				if !next[key] {
					ref, _ := store.ParseRef(key)
					delete(g.live.drafts, ref)
				}
			}
			g.live.mu.Unlock()
			for ref := range current {
				if !next[ref] && !writeLiveWatch(ctx, ws, streamproto.OpUnwatch, ref) {
					return
				}
			}
			for ref := range next {
				if !current[ref] && !writeLiveWatch(ctx, ws, streamproto.OpWatch, ref) {
					return
				}
			}
			current = next
			for key := range relays {
				if !previousRelays[key] && next[key] {
					if ref, err := store.ParseRef(key); err == nil {
						g.relayLiveSnapshot(ctx, conn, ref)
					}
				}
			}
		}
	}()
	for {
		var msg streamproto.Message
		if err := gatewayhttp.ReadMessage(ctx, ws, &msg, 512<<10); err != nil {
			return nil
		}
		ref, err := store.ParseRef(msg.Session)
		if err != nil || ref.Machine != name || msg.Type != streamproto.TypeDrafts || (!gatewayhttp.DraftPatches(ws) && !validDrafts(msg.Events)) {
			continue
		}
		g.live.mu.Lock()
		accepted := g.live.machines[name] == conn && conn.watches[msg.Session]
		if accepted {
			state := streamproto.DraftState{Events: msg.Events}
			if gatewayhttp.DraftPatches(ws) {
				state, err = g.live.drafts[ref].Apply(msg)
				if err != nil {
					g.live.mu.Unlock()
					return nil
				}
			}
			g.live.drafts[ref] = state
		}
		g.live.mu.Unlock()
		if accepted {
			g.hub.publish(ref, streamDrafts)
			if g.shared != nil {
				g.relayLiveSnapshot(ctx, conn, ref)
			}
		}
	}
}

func (g *Gateway) relayLiveSnapshot(ctx context.Context, conn *liveMachine, ref store.Ref) {
	key := ref.String()
	if len(key) >= 1200 {
		return
	}
	// The watch loop can seed an existing snapshot for a newly connected
	// gateway. Serialize it with publishing so it cannot overwrite a newer draft.
	conn.relayMu.Lock()
	defer conn.relayMu.Unlock()
	g.live.mu.Lock()
	events, found := g.live.drafts[ref]
	relay := found && conn.watches[key] && conn.relays[key] && g.live.machines[ref.Machine] == conn
	g.live.mu.Unlock()
	if !relay {
		return
	}
	query, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := g.shared.PublishLiveDraft(query, conn.id, ref, events.Events); err != nil && ctx.Err() == nil {
		fmt.Fprintf(g.log, "publish live draft: %v\n", err)
	}
}

func writeLiveWatch(ctx context.Context, ws *websocket.Conn, op, ref string) bool {
	ctx, cancel := context.WithTimeout(ctx, streamWriteTimeout)
	defer cancel()
	return wsjson.Write(ctx, ws, streamproto.Request{Op: op, Session: ref}) == nil
}

func validDrafts(events []engine.Event) bool {
	if len(events) > streamproto.MaxDraftStreams {
		return false
	}
	for _, event := range events {
		if event.StreamID == "" || (event.Type != engine.TypeAssistantDelta && event.Type != engine.TypeThinkingDelta) {
			return false
		}
	}
	return true
}
