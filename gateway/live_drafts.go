//go:build darwin || linux

package gateway

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/streamproto"
)

type liveDrafts struct {
	mu       sync.Mutex
	viewers  map[store.Ref]int
	machines map[string]*liveMachine
	drafts   map[store.Ref][]engine.Event
}

type liveMachine struct {
	wake      chan struct{}
	ctx       context.Context
	cancel    context.CancelFunc
	publisher string
	terminal  bool
	invites   chan streamproto.Request
}

func newLiveDrafts() *liveDrafts {
	return &liveDrafts{viewers: map[store.Ref]int{}, machines: map[string]*liveMachine{}, drafts: map[store.Ref][]engine.Event{}}
}

func (l *liveDrafts) watch(ref store.Ref, opening bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if opening {
		l.viewers[ref]++
	} else if l.viewers[ref] > 1 {
		l.viewers[ref]--
	} else {
		delete(l.viewers, ref)
		delete(l.drafts, ref)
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

func (l *liveDrafts) snapshot(ref store.Ref) []engine.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.drafts[ref]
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
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return nil
	}
	ws.SetReadLimit(512 << 10)
	ctx, cancel := context.WithCancel(r.Context())
	conn := &liveMachine{
		wake: make(chan struct{}, 1), ctx: ctx, cancel: cancel,
		publisher: authOf(r).Name, terminal: r.URL.Query().Get("terminal") == "1",
		invites: make(chan streamproto.Request, machineTerminals),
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
		g.hub.publishDrafts()
	}()
	g.hub.publishDrafts()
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
		current := map[string]bool{}
		for {
			select {
			case <-ctx.Done():
				return
			case invite := <-conn.invites:
				write, stop := context.WithTimeout(ctx, streamWriteTimeout)
				err := wsjson.Write(write, ws, invite)
				stop()
				if err != nil {
					return
				}
			case <-conn.wake:
			}
			next := map[string]bool{}
			for _, ref := range g.live.sessions(name) {
				next[ref] = true
			}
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
		}
	}()
	for {
		var msg streamproto.Message
		if err := wsjson.Read(ctx, ws, &msg); err != nil {
			return nil
		}
		ref, err := store.ParseRef(msg.Session)
		if err != nil || ref.Machine != name || msg.Type != streamproto.TypeDrafts || !validDrafts(msg.Events) {
			continue
		}
		g.live.mu.Lock()
		if g.live.machines[name] == conn && g.live.viewers[ref] > 0 {
			g.live.drafts[ref] = msg.Events
		}
		g.live.mu.Unlock()
		g.hub.publishDrafts()
	}
}

func writeLiveWatch(ctx context.Context, ws *websocket.Conn, op, ref string) bool {
	ctx, cancel := context.WithTimeout(ctx, streamWriteTimeout)
	defer cancel()
	return wsjson.Write(ctx, ws, streamproto.Request{Op: op, Session: ref}) == nil
}

func validDrafts(events []engine.Event) bool {
	if len(events) > 8 {
		return false
	}
	for _, event := range events {
		if event.StreamID == "" || (event.Type != engine.TypeAssistantDelta && event.Type != engine.TypeThinkingDelta) {
			return false
		}
	}
	return true
}
