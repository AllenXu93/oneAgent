//go:build darwin || linux

package gatewayclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/streamproto"
)

// TestStreamSpeaksTheGatewayProtocol checks the handshake the daemon relies
// on: the token travels as a bearer header, a base path is kept, and commands
// and messages round-trip as the shared wire types.
func TestStreamSpeaksTheGatewayProtocol(t *testing.T) {
	type seen struct {
		path, auth string
		request    streamproto.Request
	}
	got := make(chan seen, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		var req streamproto.Request
		if err := wsjson.Read(r.Context(), ws, &req); err != nil {
			return
		}
		got <- seen{path: r.URL.Path, auth: r.Header.Get("Authorization"), request: req}
		_ = wsjson.Write(r.Context(), ws, streamproto.Message{
			Type: streamproto.TypeSessions, Full: true,
			Upsert: []store.Session{{Ref: store.Ref{Machine: "gpu-1"}}},
		})
		// Wait for the client's close so the test server can shut down.
		var end streamproto.Request
		_ = wsjson.Read(r.Context(), ws, &end)
	}))
	t.Cleanup(ts.Close)

	c, err := Open(Options{URL: ts.URL + "/behind/proxy", Token: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := c.Stream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err = s.Send(ctx, streamproto.Request{Op: streamproto.OpList, Limit: 10}); err != nil {
		t.Fatal(err)
	}
	msg, err := s.Receive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Type != streamproto.TypeSessions || !msg.Full || len(msg.Upsert) != 1 || msg.Upsert[0].Machine != "gpu-1" {
		t.Fatalf("message = %+v", msg)
	}
	select {
	case s := <-got:
		if s.path != "/behind/proxy/v1/stream" {
			t.Fatalf("path = %q", s.path)
		}
		if s.auth != "Bearer secret" {
			t.Fatalf("authorization = %q", s.auth)
		}
		if s.request.Op != streamproto.OpList || s.request.Limit != 10 {
			t.Fatalf("request = %+v", s.request)
		}
	case <-ctx.Done():
		t.Fatal("the server never saw the request")
	}
}

// A gateway that refuses the upgrade must fail the dial, not hang.
func TestStreamReportsARejectedHandshake(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(ts.Close)
	c, err := Open(Options{URL: ts.URL, Token: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err = c.Stream(ctx); err == nil {
		t.Fatal("a rejected handshake returned a connection")
	}
}
