package gateway

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// The relay has no store or durable queue. Calls belong to one live
// connection. Losing that connection must never replay a write on another.
type assistantHub struct{ peers sync.Map }
type assistantKey struct{ owner, id string }
type assistantPeer struct {
	host  gatewayapi.AssistantHost
	ws    *websocket.Conn
	done  chan struct{}
	calls sync.Map
	slots chan struct{}
}

func (g *Gateway) connectAssistant(w http.ResponseWriter, r *http.Request) error {
	t := authOf(r).Token
	if t.AssistantOwner == "" || !t.Control || t.Ingest {
		return forbidden("需要助理控制权限")
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return nil
	}
	defer ws.CloseNow()
	ws.SetReadLimit(4096)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	var hello gatewayapi.AssistantHello
	err = wsjson.Read(ctx, ws, &hello)
	cancel()
	if err != nil || len(hello.Nonce) < 32 || hello.Machine == "" || len(hello.Machine) > 128 || strings.ContainsAny(hello.Machine, "/\r\n\x00") || !g.machineAllowed(hello.Machine) || (t.Machine != "" && t.Machine != hello.Machine) {
		return nil
	}
	key := assistantKey{t.AssistantOwner, gatewayapi.AssistantHostID(hello.Nonce)}
	p := &assistantPeer{host: gatewayapi.AssistantHost{ID: key.id, Machine: hello.Machine, Shared: true}, ws: ws, done: make(chan struct{}), slots: make(chan struct{}, 12)}
	ws.SetReadLimit(5 << 20)
	if wsjson.Write(r.Context(), ws, key.id) != nil {
		return nil
	}
	if old, ok := g.assistants.peers.Swap(key, p); ok {
		old.(*assistantPeer).ws.CloseNow()
	}
	defer g.assistants.peers.CompareAndDelete(key, p)
	defer close(p.done)
	for {
		var res gatewayapi.AssistantResult
		if wsjson.Read(r.Context(), ws, &res) != nil {
			return nil
		}
		if c, ok := p.calls.LoadAndDelete(res.ID); ok {
			c.(chan gatewayapi.AssistantResult) <- res
		}
	}
}

var assistantOffline = statusError{http.StatusServiceUnavailable, errors.New("目标机器离线或已停止共享，未确认的请求请重试")}

func (p *assistantPeer) call(parent context.Context, req gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error) {
	var empty gatewayapi.AssistantSnapshot
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	default:
		return empty, statusError{429, errors.New("助理繁忙")}
	}
	ctx, cancel := context.WithTimeout(parent, 9*time.Second)
	defer cancel()
	call := gatewayapi.AssistantCall{ID: rand.Text(), Request: req}
	reply := make(chan gatewayapi.AssistantResult, 1)
	p.calls.Store(call.ID, reply)
	defer p.calls.Delete(call.ID)
	if wsjson.Write(ctx, p.ws, call) != nil {
		return empty, assistantOffline
	}
	select {
	case res := <-reply:
		if res.Error != "" {
			return empty, badRequest("%s", res.Error)
		}
		s := res.Snapshot
		s.Settings = nil
		s.Hosts = nil
		s.Legacy = false
		host := p.host
		if s.Host != nil {
			host.Model = s.Host.Model
			host.Ready = s.Host.Ready
		}
		s.Host = &host
		return s, nil
	case <-p.done:
		return empty, assistantOffline
	case <-ctx.Done():
		return empty, assistantOffline
	}
}

func (g *Gateway) routeAssistant(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "no-store")
	t := authOf(r).Token
	if t.AssistantOwner == "" || t.Ingest {
		return forbidden("需要助理访问权限")
	}
	var req gatewayapi.AssistantRequest
	if err := decodeLimit(r, &req, 64<<10); err != nil {
		return err
	}
	allowed := func(p *assistantPeer) bool {
		return t.Control && (t.Machine == "" || t.Machine == p.host.Machine) && g.machineAllowed(p.host.Machine)
	}
	if req.Op == "hosts" {
		s := gatewayapi.AssistantSnapshot{Threads: []gatewayapi.AssistantThread{}, Messages: []gatewayapi.AssistantMessage{}, Legacy: g.assistantSocket != ""}
		g.assistants.peers.Range(func(k, v any) bool {
			p := v.(*assistantPeer)
			if k.(assistantKey).owner == t.AssistantOwner && allowed(p) {
				s.Hosts = append(s.Hosts, p.host)
			}
			return true
		})
		sort.Slice(s.Hosts, func(i, j int) bool { return s.Hosts[i].ID < s.Hosts[j].ID })
		writeJSON(w, 200, s)
		return nil
	}
	if !t.Control || !req.RemoteAllowed() {
		return forbidden("此操作需要在目标机器上进行")
	}
	v, ok := g.assistants.peers.Load(assistantKey{t.AssistantOwner, req.HostID})
	if !ok || !allowed(v.(*assistantPeer)) {
		return assistantOffline
	}
	out, err := v.(*assistantPeer).call(r.Context(), req)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}
