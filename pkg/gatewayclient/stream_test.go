//go:build darwin || linux

package gatewayclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/gatewayhttp"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/store"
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

func TestDraftCompressionNegotiationOverWSS(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		received := make(chan string, 1)
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.TLS == nil || (r.Header.Get("Sec-WebSocket-Extensions") == "") != disabled {
				t.Errorf("unexpected stream negotiation: %q", r.Header.Get("Sec-WebSocket-Extensions"))
			}
			ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionNoContextTakeover})
			if err != nil {
				return
			}
			defer ws.CloseNow()
			var msg streamproto.Message
			if err := wsjson.Read(r.Context(), ws, &msg); err != nil || len(msg.Events) != 1 {
				t.Errorf("draft read: %v", err)
				return
			}
			received <- msg.Events[0].Text
		}))
		defer srv.Close()
		client, err := Open(Options{URL: srv.URL, Token: "publisher", Client: srv.Client(), RequireTLS: true, DisableCompression: disabled})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		stream, err := client.MachineStream(ctx, "test")
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		text := strings.Repeat("实时草稿", 512)
		if err = stream.PublishDrafts(ctx, "test:claude:session", streamproto.DraftSnapshot{Events: []engine.Event{{Text: text}}}); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-received:
			if got != text {
				t.Fatal("draft changed")
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestUnwatchIgnoresLateDraftPatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := gatewayhttp.AcceptStream(w, r)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		var req streamproto.Request
		for _, op := range []string{streamproto.OpWatch, streamproto.OpUnwatch} {
			if err := wsjson.Read(ctx, ws, &req); err != nil || req.Op != op {
				return
			}
		}
		patch := streamproto.Message{Type: streamproto.TypeDrafts, Session: req.Session, DraftBase: 1, DraftSeq: 2, Appends: []string{"late"}}
		if err := gatewayhttp.WriteMessage(ctx, ws, patch); err != nil {
			return
		}
		_ = gatewayhttp.WriteMessage(ctx, ws, streamproto.Message{Type: streamproto.TypeSessions, Full: true})
	}))
	defer srv.Close()
	client, err := Open(Options{URL: srv.URL, Token: "viewer", DisableCompression: true})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := client.Stream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if stream.ws.Subprotocol() != gatewayhttp.DeltaProtocol {
		t.Fatal("uncompressed delta protocol not negotiated")
	}
	for _, op := range []string{streamproto.OpWatch, streamproto.OpUnwatch} {
		if err := stream.Send(ctx, streamproto.Request{Op: op, Session: "test:codex:a", Deltas: true}); err != nil {
			t.Fatal(err)
		}
	}
	msg, err := stream.Receive(ctx)
	if err != nil || !msg.Full {
		t.Fatalf("late patch interrupted other subscriptions: %+v %v", msg, err)
	}
}
