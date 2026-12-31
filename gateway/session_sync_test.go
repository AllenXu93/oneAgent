//go:build darwin || linux

package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/gatewayhttp"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/store"
)

func TestDraftWireSnapshotsAndPatches(t *testing.T) {
	server := httptest.NewServer(newFixture(t).gateway)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	client, err := gatewayclient.Open(gatewayclient.Options{URL: server.URL, Token: ingestToken})
	if err != nil {
		t.Fatal(err)
	}
	pub, err := client.MachineStream(ctx, "gpu-1")
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	viewer, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/stream", &websocket.DialOptions{
		Subprotocols: []string{gatewayhttp.SessionProtocol},
		HTTPHeader:   http.Header{"Authorization": {"Bearer " + readToken}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.CloseNow()
	const key = "gpu-1:claude:managed"
	watch := streamRequest{Op: streamproto.OpWatch, View: "full", Session: key, Deltas: true}
	sendStream(t, viewer, watch)
	var initial streamMessage
	if err = gatewayhttp.ReadMessage(ctx, viewer, &initial, 1<<20); err != nil || !initial.Reset {
		t.Fatalf("initial: %v %+v", err, initial)
	}
	if req, err := pub.ReceiveWatch(ctx); err != nil || req.Session != key {
		t.Fatalf("watch: %v %+v", err, req)
	}
	events := []engine.Event{{Type: engine.TypeAssistantDelta, StreamID: "s", Text: strings.Repeat("初始文本", 300)}}
	publish := func() {
		t.Helper()
		if err := pub.PublishDrafts(ctx, key, streamproto.DraftSnapshot{Events: events}); err != nil {
			t.Fatal(err)
		}
	}
	publish()
	kind, frame, err := viewer.Read(ctx)
	if err != nil || kind != websocket.MessageBinary || len(frame) >= len(events[0].Text) {
		t.Fatalf("first draft: kind=%d bytes=%d err=%v", kind, len(frame), err)
	}
	data, err := gatewayhttp.DecodeSession(frame, 512<<10)
	var first streamMessage
	if err != nil || json.Unmarshal(data, &first) != nil || first.DraftSeq != 1 || len(first.Events) != 1 || first.Events[0].Text != events[0].Text {
		t.Fatalf("snapshot: %v", err)
	}
	events[0].Text += "增量"
	publish()
	var patch streamMessage
	if err = wsjson.Read(ctx, viewer, &patch); err != nil || patch.DraftBase != 1 || len(patch.Events) != 0 || len(patch.Appends) != 1 || patch.Appends[0] != "增量" {
		t.Fatalf("patch: %v %+v", err, patch)
	}

	// A late subscriber must receive a reconstructed snapshot. Later patches
	// use a different sequence on each subscribed connection.
	reader, err := gatewayclient.Open(gatewayclient.Options{URL: server.URL, Token: readToken})
	if err != nil {
		t.Fatal(err)
	}
	late, err := reader.Stream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer late.Close()
	if err = late.Send(ctx, watch); err != nil {
		t.Fatal(err)
	}
	if msg, err := late.Receive(ctx); err != nil || !msg.Reset {
		t.Fatalf("late transcript: %v", err)
	}
	check := func() {
		t.Helper()
		msg, err := late.Receive(ctx)
		if err != nil || msg.Type != streamproto.TypeDrafts || len(msg.Events) != len(events) || len(events) > 0 && msg.Events[0].Text != events[0].Text || msg.DraftBase != 0 || len(msg.Appends) != 0 {
			t.Fatalf("late draft: %v %+v", err, msg)
		}
	}
	check()
	events[0].Text += " more"
	publish()
	check()
	events[0].Text = "替换"
	publish()
	check()
	events = nil
	publish()
	check()
}

func TestResumeVerifiedFullWindow(t *testing.T) {
	f := newFixture(t)
	server := httptest.NewServer(f.gateway)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client, err := gatewayclient.Open(gatewayclient.Options{URL: server.URL, Token: readToken})
	if err != nil {
		t.Fatal(err)
	}
	row := store.Session{Ref: store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "resume"}}
	read := func(base *streamproto.HistoryBase) streamMessage {
		t.Helper()
		c, err := client.Stream(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err = c.Send(ctx, streamRequest{Op: "watch", Session: row.Ref.String(), View: "full", Tail: 2, Resume: base}); err != nil {
			t.Fatal(err)
		}
		msg, err := c.Receive(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	first := store.Event{Offset: 1, Event: engine.Event{Type: engine.TypeUser, Text: "![one](late.png)"}}
	ingest(t, f, row, first)
	initial := read(nil)
	base := streamproto.NewHistoryBase(initial.Next, initial.Events)
	if !initial.Reset || base == nil {
		t.Fatalf("initial window: %+v", initial)
	}
	if msg := read(base); msg.Reset || len(msg.Events) != 0 || msg.Next != base.Cursor {
		t.Fatalf("unchanged window: %+v", msg)
	}
	ingest(t, f, row, store.Event{Offset: 2, Event: engine.Event{Type: engine.TypeAssistant, Text: "two"}})
	if msg := read(base); msg.Reset || len(msg.Events) != 1 || msg.Events[0].Text != "two" || msg.Next <= base.Cursor {
		t.Fatalf("expected suffix, got %+v", msg)
	}
	first.Event.Parts = []engine.MessagePart{{Type: "image", AttachmentID: "late", Status: "pending"}}
	ingest(t, f, row, first)
	if msg := read(base); !msg.Reset || len(msg.Events) != 2 || len(msg.Events[0].Parts) != 1 {
		t.Fatalf("missed offline revision: %+v", msg)
	}
	ingest(t, f, row, store.Event{Offset: 3, Event: engine.Event{Type: engine.TypeAssistant, Text: "three"}}, store.Event{Offset: 4, Event: engine.Event{Type: engine.TypeAssistant, Text: "four"}})
	if msg := read(base); !msg.Reset || len(msg.Events) != 2 || msg.Events[0].Text != "three" {
		t.Fatalf("unbounded resume: %+v", msg)
	}
}

func TestBrowserStreamAndProjectedResume(t *testing.T) {
	f := newFixture(t)
	server := httptest.NewServer(f.gateway)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/v1/stream/browser"
	opts := &websocket.DialOptions{
		HTTPHeader:   http.Header{"Origin": {"https://other.example"}},
		Subprotocols: []string{gatewayhttp.SessionProtocol, gatewayhttp.DeltaProtocol},
	}
	if ws, resp, err := websocket.Dial(ctx, url, opts); err == nil || resp == nil || resp.StatusCode != 403 {
		if ws != nil {
			ws.CloseNow()
		}
		t.Fatalf("cross-origin handshake: %v %v", resp, err)
	}
	opts.HTTPHeader.Set("Origin", server.URL)
	connect := func(token string) *websocket.Conn {
		t.Helper()
		ws, _, err := websocket.Dial(ctx, url, opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ws.CloseNow() })
		if ws.Subprotocol() != gatewayhttp.SessionProtocol {
			t.Fatal(ws.Subprotocol())
		}
		if err = wsjson.Write(ctx, ws, map[string]string{"token": token}); err != nil {
			t.Fatal(err)
		}
		return ws
	}
	for _, denied := range []string{"wrong", ingestToken} {
		ws := connect(denied)
		if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
			t.Fatalf("unauthorized read: %v", err)
		}
	}
	row := store.Session{Ref: store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "browser"}}
	ingest(t, f, row, store.Event{Offset: 1, Event: engine.Event{Type: engine.TypeUser, Text: strings.Repeat("开始", 200)}},
		store.Event{Offset: 2, Event: engine.Event{Type: engine.TypeToolUse, Tool: "shell", CallID: "test"}})
	read := func(view string, base *streamproto.HistoryBase) streamMessage {
		t.Helper()
		ws := connect(readToken)
		defer ws.CloseNow()
		sendStream(t, ws, streamRequest{Op: "watch", Session: row.Ref.String(), View: view, Tail: 200, Checkpoint: true, Resume: base})
		var m streamMessage
		if err := gatewayhttp.ReadMessage(ctx, ws, &m, 1<<20); err != nil {
			t.Fatal(err)
		}
		if m.Checkpoint == nil || m.Checkpoint.Cursor != m.Next {
			t.Fatalf("missing checkpoint: %+v", m)
		}
		return m
	}
	first, chat := read("", nil), read("chat", nil)
	if !first.Reset || len(first.Events) != 2 || !chat.Reset || len(chat.Events) != 1 {
		t.Fatal("initial window")
	}
	ingest(t, f, row, store.Event{Offset: 3, Event: engine.Event{Type: engine.TypeToolResult, CallID: "test", Output: "ok"}},
		store.Event{Offset: 4, Event: engine.Event{Type: engine.TypeAssistant, Text: "完成"}})
	for view, before := range map[string]streamMessage{"": first, "chat": chat} {
		next := read(view, before.Checkpoint)
		if next.Reset || next.ResumedFrom != before.Next || len(next.Events) != 1 || next.Events[0].Text != "完成" ||
			(view == "" && (len(next.Updates) != 1 || next.Updates[0].Index != 1 || next.Updates[0].Event.Text != "ok")) ||
			(view == "chat" && len(next.Updates) != 0) {
			t.Fatalf("bad projection %q: %+v", view, next)
		}
		if again := read(view, next.Checkpoint); again.Reset || len(again.Events)+len(again.Updates) != 0 {
			t.Fatalf("duplicate %+v", again)
		}
		before.Checkpoint.Digest = "stale"
		if !read(view, before.Checkpoint).Reset {
			t.Fatal("accepted stale window")
		}
	}
}

func TestSessionFetchRepresentation(t *testing.T) {
	f := newFixture(t)
	row := store.Session{Ref: store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "fetch"}}
	ingest(t, f, row, store.Event{Offset: 1, Event: engine.Event{Type: engine.TypeUser, Text: strings.Repeat("字典", 400)}})
	req := httptest.NewRequest("GET", "/v1/sessions/"+row.Ref.String()+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+readToken)
	req.Header.Set("Accept-Encoding", "gzip, br, zstd")
	req.Header.Set("Accept", sessionMediaType+", application/json")
	rec := httptest.NewRecorder()
	f.gateway.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != sessionMediaType || rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	data, err := gatewayhttp.DecodeSession(rec.Body.Bytes(), 16<<20)
	if err != nil || !strings.Contains(string(data), strings.Repeat("字典", 400)) {
		t.Fatalf("bad compressed fetch: %v", err)
	}
}
