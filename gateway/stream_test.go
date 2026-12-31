//go:build darwin || linux

package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// dialStream opens an authenticated stream against the test gateway.
func dialStream(t *testing.T, ts *httptest.Server, token string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/stream"
	opts := &websocket.DialOptions{}
	if token != "" {
		opts.HTTPHeader = http.Header{"Authorization": {"Bearer " + token}}
	}
	ws, _, err := websocket.Dial(ctx, url, opts)
	if err != nil {
		t.Fatal(err)
	}
	// Use the same bound as the production gateway client for an event page.
	ws.SetReadLimit(16 << 20)
	t.Cleanup(func() { _ = ws.CloseNow() })
	return ws
}

func sendStream(t *testing.T, ws *websocket.Conn, req streamRequest) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := wsjson.Write(ctx, ws, req); err != nil {
		t.Fatal(err)
	}
}

func readStream(t *testing.T, ws *websocket.Conn) streamMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var msg streamMessage
	if err := wsjson.Read(ctx, ws, &msg); err != nil {
		t.Fatal(err)
	}
	return msg
}

func TestLiveDraftFollowsViewerAndIsReplacedByOfficialReply(t *testing.T) {
	f := newFixture(t)
	server := httptest.NewServer(f.gateway)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	publisher := "ws" + strings.TrimPrefix(server.URL, "http") + "/v1/ingest/stream"
	options := &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + ingestToken}}}
	invalid, response, err := websocket.Dial(ctx, publisher+"?machine=other", options)
	if err == nil {
		invalid.CloseNow()
		t.Fatal("upload token connected as another machine")
	}
	if response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong-machine response: %v, %v", response, err)
	}
	owner, _, err := websocket.Dial(ctx, publisher+"?machine=gpu-1", options)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.CloseNow()
	viewer := dialStream(t, server, readToken)
	const key = "gpu-1:claude:managed"
	sendStream(t, viewer, streamRequest{Op: "watch", Session: key, Deltas: true})
	initial := readStream(t, viewer)
	if initial.Type != streamproto.TypeTranscript {
		t.Fatalf("first page: %+v", initial)
	}
	var request streamproto.Request
	if err = wsjson.Read(ctx, owner, &request); err != nil || request.Op != streamproto.OpWatch || request.Session != key {
		t.Fatalf("publisher watch: %+v, %v", request, err)
	}
	now := time.Now().UTC()
	draft := engine.Event{Type: engine.TypeAssistantDelta, StreamID: "reply", Time: now, Text: "hel"}
	if err = wsjson.Write(ctx, owner, streamMessage{Type: streamproto.TypeDrafts, Session: key, Events: []engine.Event{draft}}); err != nil {
		t.Fatal(err)
	}
	live := readStream(t, viewer)
	if live.Type != streamproto.TypeDrafts || len(live.Events) != 1 || live.Events[0].Text != "hel" || live.Next != 0 {
		t.Fatalf("live frame: %+v", live)
	}
	row := store.Session{Ref: store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "managed"}, ManagedID: "m1",
		Status: store.StatusCompleted, Updated: now}
	ingest(t, f, row, store.Event{Offset: 5, Event: engine.Event{
		Type: engine.TypeAssistant, StreamID: "reply", Time: now, Text: "hello",
	}})
	if page := readStream(t, viewer); page.Type != streamproto.TypeTranscript || len(page.Events) != 1 || page.Events[0].Text != "hello" {
		t.Fatalf("official reply: %+v", page)
	}
	if cleared := readStream(t, viewer); cleared.Type != streamproto.TypeDrafts || len(cleared.Events) != 0 {
		t.Fatalf("draft was not dropped after the official reply: %+v", cleared)
	}
	sendStream(t, viewer, streamRequest{Op: "unwatch", Session: key})
	if err = wsjson.Read(ctx, owner, &request); err != nil || request.Op != streamproto.OpUnwatch || request.Session != key {
		t.Fatalf("publisher unwatch: %+v, %v", request, err)
	}
}

// ingest posts one batch through the gateway, the same path a daemon uses. That
// is what wakes the stream.
func ingest(t *testing.T, f *fixture, row store.Session, events ...store.Event) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"session": row, "events": events})
	if err != nil {
		t.Fatal(err)
	}
	rec := f.request(t, http.MethodPost, "/v1/ingest/sessions", ingestToken, string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("ingest: %d %s", rec.Code, rec.Body)
	}
}

func TestFullListSubscriptionKeepsOldSessions(t *testing.T) {
	db := memstore.New()
	now := time.Now().UTC()
	for i := range 3000 {
		row := store.Session{Ref: store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: fmt.Sprint(i)},
			Updated: now.Add(-time.Duration(i) * time.Minute)}
		if err := db.WriteBatch(t.Context(), row, nil); err != nil {
			t.Fatal(err)
		}
	}
	f := newFixtureWithStore(t, db)
	ts := httptest.NewServer(f.gateway)
	defer ts.Close()
	ws := dialStream(t, ts, readToken)
	sendStream(t, ws, streamRequest{Op: "list", AllSessions: true})
	got := readStream(t, ws)
	if got.Type != "sessions" || !got.Full || !got.AllSessions || len(got.Upsert) != 3000 || got.Total != 3000 {
		t.Fatalf("full list: type=%s full=%v all=%v rows=%d total=%d", got.Type, got.Full, got.AllSessions, len(got.Upsert), got.Total)
	}
}

func TestStreamPushesTheListAndATranscript(t *testing.T) {
	f := newFixture(t)
	ts := httptest.NewServer(f.gateway)
	defer ts.Close()

	ws := dialStream(t, ts, readToken)
	sendStream(t, ws, streamRequest{Op: "list", Limit: 10})
	got := readStream(t, ws)
	if got.Type != "sessions" || len(got.Upsert) != 2 || got.Total != 2 {
		t.Fatalf("list = %+v", got)
	}
	if !got.Full {
		t.Fatalf("the first list must replace the client's rows: %+v", got)
	}

	const key = "gpu-1:claude:managed"
	sendStream(t, ws, streamRequest{Op: "watch", Session: key, View: "chat"})
	got = readStream(t, ws)
	if got.Type != "transcript" || !got.Reset || got.Session != key {
		t.Fatalf("first transcript = %+v", got)
	}
	if len(got.Events) != 1 || got.Events[0].Text != "hello claude" {
		t.Fatalf("events = %+v", got.Events)
	}
	firstCursor := got.Next
	if firstCursor == 0 {
		t.Fatal("the first transcript has no cursor")
	}

	now := time.Now().UTC()
	row := store.Session{
		Ref: store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "managed"},
		CWD: "/repo", ManagedID: "m1", Status: store.StatusInProgress, Updated: now,
	}
	ingest(t, f, row, store.Event{Offset: 5, Index: 0, Event: engine.Event{
		Time: now, Type: engine.TypeAssistant, Text: "a new answer",
	}})

	// The list changes with the upload, then the watched transcript grows.
	list := readStream(t, ws)
	if list.Type != "sessions" || len(list.Upsert) != 1 || list.Upsert[0].NativeID != "managed" {
		t.Fatalf("list update = %+v", list)
	}
	if list.Full {
		t.Fatalf("a later list patches the client's rows: %+v", list)
	}
	page := readStream(t, ws)
	if page.Type != "transcript" || page.Reset || len(page.Events) != 1 ||
		page.Events[0].Text != "a new answer" {
		t.Fatalf("transcript update = %+v", page)
	}
	if page.Next <= firstCursor {
		t.Fatalf("cursor did not move: %d → %d", firstCursor, page.Next)
	}

	// A second client that already holds the first page asks for what follows.
	// The empty answer still confirms the cursor it is at.
	resumed := dialStream(t, ts, readToken)
	sendStream(t, resumed, streamRequest{Op: "watch", Session: key, View: "chat", After: page.Next})
	got = readStream(t, resumed)
	if got.Type != "transcript" || got.Reset || len(got.Events) != 0 || got.Next != page.Next {
		t.Fatalf("resume = %+v", got)
	}
	ingest(t, f, row, store.Event{Offset: 6, Index: 0, Event: engine.Event{
		Time: now.Add(time.Second), Type: engine.TypeAssistant, Text: "one more",
	}})
	// The resumed connection has only the list and the watch; skip the list.
	for {
		got = readStream(t, resumed)
		if got.Type == "transcript" {
			break
		}
	}
	if got.Reset || len(got.Events) != 1 || got.Events[0].Text != "one more" {
		t.Fatalf("resumed append = %+v", got)
	}
}

// A transcript replaced under the same cursor (a reparse inserts the history
// again with new row IDs) is sent as a reset, so the client does not keep the
// conversation twice.
func TestStreamResetsATranscriptAfterAReparse(t *testing.T) {
	f := newFixture(t)
	ts := httptest.NewServer(f.gateway)
	defer ts.Close()

	ws := dialStream(t, ts, controlToken)
	sendStream(t, ws, streamRequest{Op: "watch", Session: "gpu-1:claude:managed", View: "chat"})
	got := readStream(t, ws)
	if !got.Reset || len(got.Events) != 1 {
		t.Fatalf("first transcript = %+v", got)
	}

	old := time.Now().UTC().Add(-time.Hour)
	row := store.Session{
		Ref: store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "managed"},
		CWD: "/repo", ManagedID: "m1", Status: store.StatusCompleted, Updated: old,
	}
	ingest(t, f, row, store.Event{Offset: 9, Index: 0, Event: engine.Event{
		Time: old, Type: engine.TypeUser, Text: "replayed",
	}})

	for {
		got = readStream(t, ws)
		if got.Type == "transcript" {
			break
		}
	}
	if !got.Reset {
		t.Fatalf("a replayed page must reset the client transcript: %+v", got)
	}
	if len(got.Events) != 2 {
		t.Fatalf("events = %+v", got.Events)
	}
}

// A client that reloaded a transcript over HTTP asks the server to rebuild its
// window with reset, so the next push starts from what the client actually has.
func TestStreamResetsAnExistingWatchOnRequest(t *testing.T) {
	f := newFixture(t)
	ts := httptest.NewServer(f.gateway)
	defer ts.Close()

	ws := dialStream(t, ts, readToken)
	watch := streamRequest{Op: "watch", Session: "gpu-1:claude:managed", View: "chat"}
	sendStream(t, ws, watch)
	if got := readStream(t, ws); !got.Reset || len(got.Events) != 1 {
		t.Fatalf("first transcript = %+v", got)
	}

	watch.Reset = true
	sendStream(t, ws, watch)
	got := readStream(t, ws)
	if !got.Reset || len(got.Events) != 1 || got.Events[0].Text != "hello claude" {
		t.Fatalf("forced transcript = %+v", got)
	}

	// The rebuilt watch still sees later uploads as appends, not replays.
	now := time.Now().UTC()
	row := store.Session{
		Ref: store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "managed"},
		CWD: "/repo", ManagedID: "m1", Status: store.StatusInProgress, Updated: now,
	}
	ingest(t, f, row, store.Event{Offset: 7, Index: 0, Event: engine.Event{
		Time: now, Type: engine.TypeAssistant, Text: "after the rebuild",
	}})
	for {
		got = readStream(t, ws)
		if got.Type == "transcript" {
			break
		}
	}
	if got.Reset || len(got.Events) != 1 || got.Events[0].Text != "after the rebuild" {
		t.Fatalf("append after reset = %+v", got)
	}
}

func TestStreamNeedsAReadToken(t *testing.T) {
	f := newFixture(t)
	ts := httptest.NewServer(f.gateway)
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/stream"
	if _, _, err := websocket.Dial(ctx, url, nil); err == nil {
		t.Fatal("a stream without a token was accepted")
	}
	// An upload-only token is not a reader either.
	if _, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + ingestToken}},
	}); err == nil {
		t.Fatal("an ingest token was accepted as a stream reader")
	}
}

func TestStreamWatchResetsAfterDirectStoreReplacesEvents(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, _ string) {
		ctx := t.Context()
		g := newFixtureWithStore(t, db).gateway
		ref := store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "rewrite"}
		// Keep event times identical so only cursor invalidation can detect the
		// replacement. A same-time append must remain incremental.
		at := time.Now().UTC()
		row := store.Session{Ref: ref, CWD: "/work", Status: store.StatusCompleted, Updated: at}
		write := func(events ...store.Event) {
			t.Helper()
			if err := db.WriteBatch(ctx, row, events); err != nil {
				t.Fatal(err)
			}
		}
		remove := func() {
			t.Helper()
			if err := db.DeleteSession(ctx, ref); err != nil {
				t.Fatal(err)
			}
		}
		record := func(offset int64, text string) store.Event {
			return store.Event{Offset: offset, Event: engine.Event{Type: engine.TypeUser, Time: at, Text: text}}
		}
		refresh := func(w *streamWatch, reset bool, events ...string) streamMessage {
			t.Helper()
			msg, changed, err := g.refreshStreamWatch(ctx, w)
			if err != nil || !changed || msg.Reset != reset || len(msg.Events) != len(events) {
				t.Fatalf("expected reset=%t, events=%v, got %+v (changed %t, error %v)", reset, events, msg, changed, err)
			}
			for i, event := range msg.Events {
				if event.Text != events[i] {
					t.Fatalf("event %d = %q, want %q", i, event.Text, events[i])
				}
			}
			return msg
		}

		write(record(0, "first"))
		w := &streamWatch{key: ref.String(), ref: ref, tail: 20, view: session.ViewFull}
		first := refresh(w, true, "first")
		validResume := &streamWatch{key: ref.String(), ref: ref, tail: 20, view: session.ViewFull, resume: first.Next}
		write(record(80, "append"))
		appended := refresh(w, false, "append")
		refresh(validResume, false, "append")

		remove()
		write(record(0, "replacement"))
		refresh(w, true, "replacement")
		staleResume := &streamWatch{key: ref.String(), ref: ref, tail: 20, view: session.ViewFull, resume: appended.Next}
		refresh(staleResume, true, "replacement")

		remove()
		write()
		if msg := refresh(w, true); msg.Next != 0 {
			t.Fatalf("empty replacement left cursor %d", msg.Next)
		}
		write(record(0, "after empty"))
		refresh(w, false, "after empty")

		remove()
		refresh(w, true)
		if msg, changed, err := g.refreshStreamWatch(ctx, w); changed || err != nil {
			t.Fatalf("refresh during replacement = %+v (changed %t, error %v)", msg, changed, err)
		}
		write(record(0, "restored"))
		refresh(w, true, "restored")
	})
}

func TestHistoryPagesBeyondLiveWindow(t *testing.T) {
	storetest.EachWithCoordinator(t, func(t *testing.T, db store.Store, _ string) {
		testHistoryPagesBeyondLiveWindow(t, newFixtureWithStore(t, db))
	})
}

func testHistoryPagesBeyondLiveWindow(t *testing.T, f *fixture) {
	row := store.Session{Ref: store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "long"}}
	const count = streamproto.MaxWatchTail + 37
	now := time.Now().UTC()
	for offset := 0; offset < count; offset += 800 {
		events := make([]store.Event, min(800, count-offset))
		for i := range events {
			n := offset + i + 1
			events[i] = store.Event{Offset: int64(n), Event: engine.Event{Type: engine.TypeUser, Text: strconv.Itoa(n), Time: now}}
		}
		ingest(t, f, row, events...)
	}
	server := httptest.NewServer(f.gateway)
	defer server.Close()
	device := dialStream(t, server, readToken)
	sendStream(t, device, streamRequest{Op: "watch", Session: row.Ref.String(), View: "full", Tail: 200})
	first := readStream(t, device)
	if len(first.Events) != 200 || first.Previous <= 0 {
		t.Fatalf("initial page: %d events, previous %d", len(first.Events), first.Previous)
	}
	want := count - 200
	for before := first.Previous; before != 0; {
		response := f.request(t, http.MethodGet, "/v1/sessions/"+row.Ref.String()+"/events?before="+strconv.FormatInt(before, 10)+"&tail=200", readToken, "")
		var page store.Transcript
		if err := json.Unmarshal(response.Body.Bytes(), &page); response.Code != http.StatusOK || err != nil {
			t.Fatalf("older page: %d %s, %v", response.Code, response.Body, err)
		}
		if len(page.Events) > 200 || page.Next >= before || page.Previous >= before {
			t.Fatalf("invalid cursor page: %d events, before %d next %d previous %d", len(page.Events), before, page.Next, page.Previous)
		}
		for i := len(page.Events) - 1; i >= 0; i-- {
			if page.Events[i].Text != strconv.Itoa(want) {
				t.Fatalf("history skipped or duplicated event %d: %q", want, page.Events[i].Text)
			}
			want--
		}
		before = page.Previous
	}
	if want != 0 {
		t.Fatalf("history stopped with %d events left", want)
	}
	ingest(t, f, row, store.Event{Offset: count + 1, Event: engine.Event{Type: engine.TypeAssistant, Text: "new reply", Time: now}})
	if msg := readStream(t, device); msg.Reset || len(msg.Events) != 1 || msg.Events[0].Text != "new reply" {
		t.Fatalf("pagination interrupted the active watch: %+v", msg)
	}
}

func TestStreamHubTargetsOnlyChangedSubscriptions(t *testing.T) {
	ref := store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "first"}
	other := ref
	other.NativeID = "other"
	hub := newStreamHub()
	match, unrelated := &streamWatch{ref: ref}, &streamWatch{ref: other}
	detail := &streamConn{wake: make(chan struct{}, 1), watches: map[string]*streamWatch{ref.String(): match, other.String(): unrelated}}
	list := &streamConn{wake: make(chan struct{}, 1), list: &streamList{}}
	hub.add(detail)
	hub.add(list)
	hub.publish(ref, streamResults)
	if match.dirty.Load() != uint32(streamResults) || unrelated.dirty.Load() != 0 || len(detail.wake) != 1 || len(list.wake) != 0 {
		t.Fatal("a result woke unrelated subscriptions")
	}
	hub.publish(ref, streamTranscript|streamListChanged)
	if match.dirty.Load() != uint32(streamResults|streamTranscript) || unrelated.dirty.Load() != 0 || len(list.wake) != 1 || !list.listDirty {
		t.Fatal("a transcript update did not reach the matched detail and list")
	}
}

// A summary watch sends folded rows instead of events, and a turn watch sends
// the blocks of the one row it names. Both use the same keys a client folding
// the window itself would get.
func TestStreamServesSummaryAndTurnViews(t *testing.T) {
	f := newFixture(t)
	server := httptest.NewServer(f.gateway)
	defer server.Close()
	now := time.Now().UTC()
	row := store.Session{
		Ref: store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "views"}, ManagedID: "m2",
		Status: store.StatusCompleted, Updated: now,
	}
	ingest(t, f, row,
		store.Event{Offset: 1, Event: engine.Event{Type: engine.TypeUser, Text: "build", TurnID: "turn_a", Turn: 1, Time: now}},
		store.Event{Offset: 2, Event: engine.Event{Type: engine.TypeToolUse, Tool: "shell", CallID: "c1", TurnID: "turn_a", Turn: 1, Time: now.Add(time.Second)}},
		store.Event{Offset: 3, Event: engine.Event{Type: engine.TypeToolResult, Tool: "shell", CallID: "c1", Output: "ok", TurnID: "turn_a", Turn: 1, Time: now.Add(2 * time.Second)}},
		store.Event{Offset: 4, Event: engine.Event{Type: engine.TypeAssistant, Text: "built", TurnID: "turn_a", Turn: 1, Time: now.Add(3 * time.Second)}},
		store.Event{Offset: 5, Event: engine.Event{Type: engine.TypeUser, Text: "ship", TurnID: "turn_b", Turn: 2, Time: now.Add(4 * time.Second)}},
	)
	viewer := dialStream(t, server, readToken)
	sendStream(t, viewer, streamRequest{Op: "watch", Session: row.Ref.String(), View: streamproto.ViewSummary})
	msg := readStream(t, viewer)
	if msg.Type != streamproto.TypeTranscript || msg.View != streamproto.ViewSummary || !msg.Reset || len(msg.Events) != 0 {
		t.Fatalf("summary frame = %+v", msg)
	}
	if len(msg.Turns) != 2 {
		t.Fatalf("turns = %+v", msg.Turns)
	}
	if got := msg.Turns[0]; got.Key != "id:turn_a" || got.User != "build" || got.Reply != "built" || got.Tools != 1 {
		t.Fatalf("first turn = %+v", got)
	}
	if msg.Turns[1].Status != "running" {
		t.Fatalf("unfinished turn = %+v", msg.Turns[1])
	}

	// A new turn extends the window; the summary replaces the client's rows
	// with the whole list, not only what changed.
	ingest(t, f, row,
		store.Event{Offset: 6, Event: engine.Event{Type: engine.TypeUser, Text: "done?", TurnID: "turn_b", Turn: 2, Time: now.Add(5 * time.Second)}},
		store.Event{Offset: 7, Event: engine.Event{Type: engine.TypeAssistant, Text: "shipped", TurnID: "turn_b", Turn: 2, Time: now.Add(6 * time.Second)}},
	)
	update := readStream(t, viewer)
	if update.Type != streamproto.TypeTranscript || !update.Reset || len(update.Turns) != 2 {
		t.Fatalf("summary update = %+v", update)
	}
	if last := update.Turns[len(update.Turns)-1]; last.Key != "id:turn_b" || last.Reply != "shipped" || last.Status != "done" {
		t.Fatalf("updated turn = %+v", last)
	}

	sendStream(t, viewer, streamRequest{
		Op: "watch", Session: row.Ref.String(), View: streamproto.ViewTurn, TurnID: "id:turn_a",
	})
	one := readStream(t, viewer)
	if one.Type != streamproto.TypeTranscript || one.View != streamproto.ViewTurn || one.Turn == nil {
		t.Fatalf("turn frame = %+v", one)
	}
	if one.Turn.Key != "id:turn_a" || len(one.Turn.Blocks) == 0 || len(one.Events) != 0 {
		t.Fatalf("turn = %+v", one.Turn)
	}
}

// A summary watch keeps its accumulated window bounded: a small append is
// folded incrementally, and passing twice the requested tail re-reads the
// window instead of folding everything since it opened. It also prices a
// usage row with the session's model when the CLI did not name one.
func TestSummaryWatchKeepsABoundedWindow(t *testing.T) {
	db := memstore.New()
	if err := db.Heartbeat(context.Background(), "gpu-1"); err != nil {
		t.Fatal(err)
	}
	f := newFixtureWithStore(t, db)
	now := time.Now().UTC()
	row := store.Session{
		Ref:    store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "bounded"},
		Status: store.StatusCompleted, Model: "session-model", Updated: now,
	}
	const tail = 4
	var events []store.Event
	for i := 1; i <= tail; i++ {
		events = append(events, store.Event{Offset: int64(i), Event: engine.Event{
			Type: engine.TypeUser, Text: "first " + strconv.Itoa(i),
			TurnID: "turn_" + strconv.Itoa(i), Turn: i, Time: now.Add(time.Duration(i) * time.Second),
		}})
	}
	if err := db.WriteBatch(context.Background(), row, events); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	w := &streamWatch{key: row.Ref.String(), ref: row.Ref, view: session.ViewSummary, tail: tail}
	msg, changed, err := f.gateway.refreshStreamWatch(ctx, w)
	if err != nil || !changed || len(msg.Turns) != tail {
		t.Fatalf("initial summary: %d turns, changed %t, error %v", len(msg.Turns), changed, err)
	}
	if len(w.raw) > tail || w.model != "session-model" {
		t.Fatalf("window = %d events, model %q", len(w.raw), w.model)
	}
	if err := db.WriteBatch(context.Background(), row, []store.Event{
		{Offset: tail + 1, Event: engine.Event{Type: engine.TypeUser, Text: "last", TurnID: "turn_last", Turn: tail + 1, Time: now.Add(time.Minute)}},
		{Offset: tail + 2, Event: engine.Event{
			Type: engine.TypeAssistant, Text: "answer", TurnID: "turn_last", Turn: tail + 1,
			Time: now.Add(time.Minute + time.Second), Usage: &engine.TokenUsage{Input: 100, Output: 20},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	msg, changed, err = f.gateway.refreshStreamWatch(ctx, w)
	if err != nil || !changed {
		t.Fatalf("summary refresh: changed %t, error %v", changed, err)
	}
	if len(w.raw) != tail+2 {
		t.Fatalf("incremental summary window = %d events, want %d", len(w.raw), tail+2)
	}
	last := msg.Turns[len(msg.Turns)-1]
	if last.Key != "id:turn_last" || len(last.Cost.ByModel) != 1 || last.Cost.ByModel[0].Model != "session-model" {
		t.Fatalf("usage used the wrong model fallback: %+v", last)
	}

	// Growing past twice the requested window re-reads the window instead of
	// folding an ever longer history.
	var more []store.Event
	for i := 0; i < 2; i++ {
		turn := "turn_more_" + strconv.Itoa(i)
		at := now.Add(2*time.Minute + time.Duration(i)*time.Second)
		more = append(more,
			store.Event{Offset: int64(tail + 3 + i*2), Event: engine.Event{Type: engine.TypeUser, Text: "more", TurnID: turn, Turn: tail + 2 + i, Time: at}},
			store.Event{Offset: int64(tail + 4 + i*2), Event: engine.Event{Type: engine.TypeAssistant, Text: "ok", TurnID: turn, Turn: tail + 2 + i, Time: at.Add(time.Second)}},
		)
	}
	if err := db.WriteBatch(context.Background(), row, more); err != nil {
		t.Fatal(err)
	}
	msg, changed, err = f.gateway.refreshStreamWatch(ctx, w)
	if err != nil || !changed {
		t.Fatalf("overflow refresh: changed %t, error %v", changed, err)
	}
	if len(w.raw) > w.foldLimit() {
		t.Fatalf("summary window grew to %d events past limit %d", len(w.raw), w.foldLimit())
	}
	if len(msg.Turns) == 0 || msg.Turns[len(msg.Turns)-1].Key != "id:turn_more_1" {
		t.Fatalf("summary after reset = %+v", msg.Turns)
	}
}

// A turn view can name a row older than the watch window. The store still has
// it, so the watch reads that turn instead of failing the subscription.
func TestTurnWatchFindsATurnOutsideTheWindow(t *testing.T) {
	db := memstore.New()
	if err := db.Heartbeat(context.Background(), "gpu-1"); err != nil {
		t.Fatal(err)
	}
	f := newFixtureWithStore(t, db)
	now := time.Now().UTC()
	row := store.Session{
		Ref:    store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "aged"},
		Status: store.StatusCompleted, Updated: now,
	}
	if err := db.WriteBatch(context.Background(), row, []store.Event{
		{Offset: 1, Event: engine.Event{Type: engine.TypeUser, Text: "build", TurnID: "turn_a", Turn: 1, Time: now}},
		{Offset: 2, Event: engine.Event{Type: engine.TypeAssistant, Text: "built", TurnID: "turn_a", Turn: 1, Time: now.Add(time.Second)}},
		{Offset: 3, Event: engine.Event{Type: engine.TypeUser, Text: "ship", TurnID: "turn_b", Turn: 2, Time: now.Add(2 * time.Second)}},
	}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// The window holds only turn_b.
	w := &streamWatch{key: row.Ref.String(), ref: row.Ref, view: session.ViewTurn, turnKey: "id:turn_a", tail: 1}
	msg, changed, err := f.gateway.refreshStreamWatch(ctx, w)
	if err != nil || !changed || !msg.Reset || msg.Turn == nil {
		t.Fatalf("aged-out turn: changed %t, reset %t, turn %+v, error %v", changed, msg.Reset, msg.Turn, err)
	}
	if msg.Turn.Key != "id:turn_a" || len(msg.Turn.Blocks) != 2 ||
		msg.Turn.Blocks[0].Text != "build" || msg.Turn.Blocks[1].Text != "built" {
		t.Fatalf("aged-out turn = %+v", msg.Turn)
	}

	missing := &streamWatch{key: row.Ref.String(), ref: row.Ref, view: session.ViewTurn, turnKey: "id:missing", tail: 1}
	if _, _, err = f.gateway.refreshStreamWatch(ctx, missing); err == nil || !strings.Contains(err.Error(), "not in the transcript") {
		t.Fatalf("missing turn error = %v", err)
	}
}

func TestStreamRefreshesOrderedWindowAfterLateEvent(t *testing.T) {
	f := newFixture(t)
	row := store.Session{Ref: store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "ordered"}}
	now := time.Now().UTC()
	event := func(offset int64, when time.Time, kind, text string) store.Event {
		return store.Event{Offset: offset, Event: engine.Event{Time: when, Type: kind, Text: text}}
	}
	ingest(t, f, row,
		event(10, now, engine.TypeUser, "old prompt"),
		event(30, now.Add(time.Minute), engine.TypeAssistant, "old reply"),
		event(40, now.Add(2*time.Minute), engine.TypeUser, "new prompt"),
		event(50, now.Add(3*time.Minute), engine.TypeAssistant, "new reply"),
	)
	watch := &streamWatch{ref: row.Ref, view: session.ViewFull, tail: 2}
	first, _, err := f.gateway.refreshStreamWatch(t.Context(), watch)
	if err != nil || len(first.Events) != 2 {
		t.Fatalf("initial stream window: %+v, %v", first, err)
	}
	ingest(t, f, row, event(20, now.Add(time.Second), engine.TypeThinking, "arrived late"))
	second, changed, err := f.gateway.refreshStreamWatch(t.Context(), watch)
	if err != nil || !changed || !second.Reset || len(second.Events) != 2 ||
		second.Events[0].TurnID != first.Events[0].TurnID || second.Events[0].Position != first.Events[0].Position+1 {
		t.Fatalf("late history did not reset the stream window: %+v, changed=%v err=%v", second, changed, err)
	}
	reopened := &streamWatch{ref: row.Ref, view: session.ViewFull, tail: 2}
	fresh, _, err := f.gateway.refreshStreamWatch(t.Context(), reopened)
	if err != nil || !reflect.DeepEqual(second.Events, fresh.Events) || second.Next != fresh.Next {
		t.Fatalf("reconnect shows another transcript: %+v, %v", fresh, err)
	}
}

func TestOpenWebSocketReceivesPlainTextSameOffsetRevision(t *testing.T) {
	storetest.EachWithCoordinator(t, func(t *testing.T, db store.Store, _ string) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := db.Heartbeat(ctx, "gpu-1"); err != nil {
			t.Fatal(err)
		}
		f := newFixtureWithStore(t, db)
		server := httptest.NewServer(f.gateway)
		defer server.Close()

		now := time.Now().UTC().Truncate(time.Second)
		ref := store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "same-offset-ws-rev"}
		postBatch := func(gen int64, text string) {
			t.Helper()
			payload, err := json.Marshal(batchRequest{
				Session: store.Session{
					Ref: ref, CWD: "/tmp/ws-rev", Status: store.StatusCompleted,
					Updated: now.Add(time.Duration(gen) * time.Second), SourceGeneration: gen,
				},
				Events: []store.Event{
					{Offset: 1, Event: engine.Event{Time: now, Type: engine.TypeAssistant, Text: "first"}},
					{Offset: 2, Event: engine.Event{Time: now.Add(time.Second), Type: engine.TypeAssistant, Text: text}},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/ingest/sessions", strings.NewReader(string(payload)))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+ingestToken)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("ingest gen %d status = %d", gen, resp.StatusCode)
			}
		}

		postBatch(2, "old plain text")
		viewer := dialStream(t, server, readToken)
		sendStream(t, viewer, streamRequest{Op: "watch", Session: ref.String()})
		initial := readStream(t, viewer)
		if initial.Type != streamproto.TypeTranscript || len(initial.Events) != 2 || initial.Events[1].Text != "old plain text" {
			t.Fatalf("initial stream page: %+v", initial)
		}

		// Replace offset 2 at a higher generation with plain text (no Parts).
		postBatch(3, "revised plain text")

		updated := readStream(t, viewer)
		if updated.Type != streamproto.TypeTranscript || !updated.Reset || len(updated.Events) != 2 || updated.Events[1].Text != "revised plain text" {
			t.Fatalf("open websocket did not receive plain-text same-offset revision: %+v", updated)
		}
	})
}
