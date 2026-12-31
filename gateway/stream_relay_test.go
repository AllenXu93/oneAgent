//go:build darwin || linux

package gateway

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
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/store"
)

func TestSharedGatewayStreamsAcrossInstances(t *testing.T) {
	db, _ := storetest.Postgres(t)
	const machineName = "gpu:zone-1"
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	start := func() *httptest.Server {
		t.Helper()
		g, err := New(Options{Store: db, SharedStreams: true, Tokens: map[string]Token{
			"read": {Secret: readToken}, "machine": {Secret: ingestToken, Ingest: true, Machine: machineName},
		}})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); g.RunStreams(ctx) }()
		server := httptest.NewServer(g)
		t.Cleanup(func() { cancel(); <-done; server.Close() })
		return server
	}
	machine, viewer := start(), start()
	ref := store.Ref{Machine: machineName, Engine: "claude", NativeID: "cross-instance"}
	row := store.Session{Ref: ref, CWD: "/repo", Updated: time.Now(), Status: store.StatusInProgress}
	if err := db.WriteBatch(ctx, row, nil); err != nil {
		t.Fatal(err)
	}
	publisher, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(machine.URL, "http")+"/v1/ingest/stream?machine="+machineName,
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + ingestToken}}})
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.CloseNow()
	device := dialStream(t, viewer, readToken)
	sendStream(t, device, streamRequest{Op: "watch", Session: ref.String(), View: "full", Deltas: true})
	if msg := readStream(t, device); msg.Type != streamproto.TypeTranscript {
		t.Fatalf("initial frame: %+v", msg)
	}
	var req streamRequest
	if err := wsjson.Read(ctx, publisher, &req); err != nil || req.Op != streamproto.OpWatch || req.Session != ref.String() {
		t.Fatalf("watch on publisher gateway: %+v, %v", req, err)
	}
	draft := engine.Event{Type: engine.TypeAssistantDelta, StreamID: "answer", Text: "part", Time: time.Now()}
	if err := wsjson.Write(ctx, publisher, streamMessage{Type: streamproto.TypeDrafts, Session: ref.String(), Events: []engine.Event{draft}}); err != nil {
		t.Fatal(err)
	}
	if msg := readStream(t, device); msg.Type != streamproto.TypeDrafts || len(msg.Events) != 1 || msg.Events[0].Text != "part" {
		t.Fatalf("relayed draft: %+v", msg)
	}
	row.Status = store.StatusCompleted
	draft.Type, draft.Text = engine.TypeAssistant, "whole answer"
	if err := db.WriteBatch(ctx, row, []store.Event{{Offset: 1, Event: draft}}); err != nil {
		t.Fatal(err)
	}
	if msg := readStream(t, device); msg.Type != streamproto.TypeTranscript || len(msg.Events) != 1 || msg.Events[0].Text != "whole answer" {
		t.Fatalf("relayed commit: %+v", msg)
	}
	if msg := readStream(t, device); msg.Type != streamproto.TypeDrafts || len(msg.Events) != 0 {
		t.Fatalf("completed draft was not dropped: %+v", msg)
	}
	sendStream(t, device, streamRequest{Op: "unwatch", Session: ref.String()})
	if err := wsjson.Read(ctx, publisher, &req); err != nil || req.Op != streamproto.OpUnwatch || req.Session != ref.String() {
		t.Fatalf("unwatch on publisher gateway: %+v, %v", req, err)
	}
}
