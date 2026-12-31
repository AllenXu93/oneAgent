//go:build darwin || linux

package gateway

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/pkg/terminal"
	"github.com/AllenXu93/oneAgent/store"
)

const (
	terminalJoinWait = 8 * time.Second
	machineTerminals = 4
)

type terminalJoin struct {
	owner   *liveMachine
	ref     store.Ref
	peer    chan *websocket.Conn
	done    chan struct{}
	claimed bool
}

type terminalJoins struct {
	mu     sync.Mutex
	active map[string]*terminalJoin
}

func (g *Gateway) openTerminal(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseControlRef(r)
	if err != nil {
		return err
	}
	if allowed := authOf(r).Token.Machine; allowed != "" && allowed != ref.Machine {
		return forbidden("this token can only control machine %s", allowed)
	}
	if _, err := fleet.Get(r.Context(), g.store, ref); err != nil {
		return notFound(err)
	}
	g.live.mu.Lock()
	owner := g.live.machines[ref.Machine]
	g.live.mu.Unlock()
	if owner == nil || !owner.terminal {
		return statusError{http.StatusServiceUnavailable, errors.New("this machine has no connected terminal relay")}
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return nil
	}
	defer ws.CloseNow()
	ws.SetReadLimit(terminal.ReadLimit)
	id := rand.Text()
	join := &terminalJoin{owner: owner, ref: ref, peer: make(chan *websocket.Conn), done: make(chan struct{})}
	if !g.reserveTerminal(id, join) {
		_ = terminal.Write(r.Context(), ws, terminal.Frame{Type: "error", Error: "这个会话已有终端，或机器的终端数已达上限"})
		return nil
	}
	defer func() {
		close(join.done)
		g.terminals.mu.Lock()
		delete(g.terminals.active, id)
		g.terminals.mu.Unlock()
	}()

	timer := time.NewTimer(terminalJoinWait)
	defer timer.Stop()
	select {
	case owner.invites <- streamproto.Request{Op: streamproto.OpTerminalOpen, Session: ref.String(), TerminalID: id}:
	case <-owner.ctx.Done():
		return nil
	case <-r.Context().Done():
		return nil
	}
	select {
	case peer := <-join.peer:
		ctx, cancel := context.WithTimeout(owner.ctx, terminal.MaxDuration)
		defer cancel()
		terminal.Relay(ctx, ws, peer)
	case <-timer.C:
		_ = terminal.Write(r.Context(), ws, terminal.Frame{Type: "error", Error: "会话所在机器未接通终端"})
	case <-owner.ctx.Done():
	case <-r.Context().Done():
	}
	return nil
}

func (g *Gateway) reserveTerminal(id string, join *terminalJoin) bool {
	g.terminals.mu.Lock()
	defer g.terminals.mu.Unlock()
	count := 0
	for _, active := range g.terminals.active {
		if active.ref == join.ref {
			return false
		}
		if active.ref.Machine == join.ref.Machine {
			count++
		}
	}
	if count >= machineTerminals {
		return false
	}
	if g.terminals.active == nil {
		g.terminals.active = make(map[string]*terminalJoin)
	}
	g.terminals.active[id] = join
	return true
}

func (g *Gateway) ingestTerminal(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseControlRef(r)
	if err != nil {
		return err
	}
	if err := g.checkIngestMachine(r, ref.Machine); err != nil {
		return err
	}
	g.terminals.mu.Lock()
	join := g.terminals.active[r.PathValue("id")]
	valid := join != nil && join.ref == ref && join.owner.publisher == authOf(r).Name && !join.claimed
	if valid {
		join.claimed = true
	}
	g.terminals.mu.Unlock()
	if !valid {
		return forbidden("invalid terminal invitation")
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return nil
	}
	defer ws.CloseNow()
	ws.SetReadLimit(terminal.ReadLimit)
	timer := time.NewTimer(terminalJoinWait)
	defer timer.Stop()
	select {
	case join.peer <- ws:
	case <-join.done:
		return nil
	case <-join.owner.ctx.Done():
		return nil
	case <-timer.C:
		return nil
	case <-r.Context().Done():
		return nil
	}
	<-join.done
	return nil
}
