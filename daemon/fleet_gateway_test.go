//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// The daemon reaches the gateway as an ordinary stream client. These tests run
// the real gatewayclient against an httptest WebSocket server, so the wire
// protocol the daemon relies on is checked end to end.

// TestGatewayStreamFeedsRemoteRowsAndRemoteFollow checks that the list pushed
// on the stream becomes the remote feed's rows, and that following one of them
// sends the gateway's transcript as a reset page and returns on completion.
func TestGatewayStreamFeedsRemoteRowsAndRemoteFollow(t *testing.T) {
	watches := make(chan streamproto.Request, 4)
	now := time.Now().Truncate(time.Second)
	row := store.Session{
		Ref: store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "n1"},
		CWD: "/srv", Updated: now, Status: store.StatusCompleted,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/stream" {
			http.NotFound(w, r)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		for {
			var req streamproto.Request
			if err := wsjson.Read(ctx, conn, &req); err != nil {
				return
			}
			switch req.Op {
			case streamproto.OpList:
				err = wsjson.Write(ctx, conn, streamproto.Message{
					Type: streamproto.TypeSessions, Full: true, Total: 1,
					Upsert: []store.Session{row},
				})
			case streamproto.OpWatch:
				watches <- req
				err = wsjson.Write(ctx, conn, streamproto.Message{
					Type: streamproto.TypeTranscript, Session: req.Session,
					Reset: true, Status: store.StatusCompleted, Next: 7,
					Events: []engine.Event{{Type: engine.TypeUser, Text: "hello"}},
				})
			}
			if err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	client, err := gatewayclient.Open(gatewayclient.Options{URL: srv.URL, Token: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := newTestFleet(t, client)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go f.watchGateway(ctx)

	feeds := make(chan FleetFeedMessage, 8)
	go func() {
		_ = f.FollowList(ctx, FleetSourceRemote, func(msg FleetFeedMessage) error {
			feeds <- msg
			return nil
		})
	}()

	key := "r:gpu-1:claude:n1"
	waitFor(t, ctx, "远端 session 进入路由表", func() bool {
		_, ok := f.route(key)
		return ok
	})

	var sawRow bool
	for !sawRow {
		select {
		case msg := <-feeds:
			for _, got := range append(msg.Rows, msg.Upsert...) {
				if got.Key == key && got.NativeID == "n1" {
					sawRow = true
				}
			}
		case <-ctx.Done():
			t.Fatal("远端 feed 没有推送到列表里的 session")
		}
	}

	var updates []ConversationUpdate
	err = f.Follow(ctx, ConversationFollow{
		ConversationRead: ConversationRead{ID: key}, UntilIdle: true,
	}, func(update ConversationUpdate) error {
		updates = append(updates, update)
		return nil
	})
	if err != nil {
		t.Fatalf("follow: %v", err)
	}
	if len(updates) != 1 {
		t.Fatalf("got %d updates, want one reset page: %+v", len(updates), updates)
	}
	got := updates[0]
	if !got.Reset || got.Session != key || got.Status != store.StatusCompleted || got.Next != 7 {
		t.Fatalf("unexpected page: %+v", got)
	}
	if len(got.Events) != 1 || got.Events[0].Text != "hello" {
		t.Fatalf("unexpected events: %+v", got.Events)
	}

	select {
	case req := <-watches:
		if req.Session != "gpu-1:claude:n1" {
			t.Fatalf("watch asked for %q", req.Session)
		}
		if req.View != string(session.ViewFull) || !req.Reset {
			t.Fatalf("watch must reset with the full view, got %+v", req)
		}
	case <-ctx.Done():
		t.Fatal("daemon 没有订阅远端 session")
	}
}

// TestFollowListLocalStartsFull checks the local feed's first frame: the
// window replaces its rows from it, so it must name its source and carry every
// row it has.
func TestFollowListLocalStartsFull(t *testing.T) {
	f, _ := newTestFleet(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	first := make(chan FleetFeedMessage, 1)
	go func() {
		_ = f.FollowList(ctx, FleetSourceLocal, func(msg FleetFeedMessage) error {
			select {
			case first <- msg:
			default:
			}
			<-ctx.Done()
			return ctx.Err()
		})
	}()

	select {
	case msg := <-first:
		if !msg.Full || msg.Source != FleetSourceLocal {
			t.Fatalf("first local frame must be a full snapshot, got %+v", msg)
		}
		if msg.Status != "本机 · mac" {
			t.Fatalf("status = %q", msg.Status)
		}
	case <-ctx.Done():
		t.Fatal("本地 feed 没有发送首帧")
	}
}

// waitFor polls a condition that another goroutine makes true, until the
// context expires.
func waitFor(t *testing.T, ctx context.Context, what string, ok func() bool) {
	t.Helper()
	for !ok() {
		select {
		case <-ctx.Done():
			t.Fatalf("等待%s超时", what)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// TestApplyGatewayListWakesOnlyTheRemoteFeed checks that a remote list update
// does not reach the local feed. The gateway pushes a list message whenever any
// machine's rows change, including this one's, so a local list notice here made
// every open window rebuild all of its rows on every remote update.
func TestApplyGatewayListWakesOnlyTheRemoteFeed(t *testing.T) {
	f, _ := newTestFleet(t, nil)
	f.bus = newBus()
	cursor, _, stop := f.bus.Subscribe()
	defer stop()
	wake, unwatch := f.remoteFeed.watch()
	defer unwatch()

	row := store.Session{Ref: store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "n1"}}
	f.applyGatewayList(context.Background(), streamproto.Message{
		Type: streamproto.TypeSessions, Full: true, Upsert: []store.Session{row},
	}, f.remoteGen)

	select {
	case <-wake:
	default:
		t.Fatal("远端列表更新没有唤醒远端 feed")
	}
	changes := f.bus.ChangesSince(cursor)
	if changes.List || len(changes.Keys) > 0 {
		t.Fatalf("远端列表更新不应发布本机列表通知: %+v", changes)
	}
}

// TestRefreshRemoteWakesTheLocalListOnlyForGroups checks the fallback fetch
// that runs when the gateway cannot push. Its rows are remote rows, which the
// remote feed carries; only a workspace group decides how a local row is
// grouped, so only that change needs the local list rebuilt.
func TestRefreshRemoteWakesTheLocalListOnlyForGroups(t *testing.T) {
	remote := &fakeFleetRemote{groups: []store.WorkspaceGroup{{ID: "g1", Name: "one"}}}
	f, _ := newTestFleet(t, remote)
	f.remoteGroups = remote.groups
	f.bus = newBus()
	cursor, _, stop := f.bus.Subscribe()
	defer stop()
	wake, unwatch := f.remoteFeed.watch()
	defer unwatch()

	f.refreshRemote()

	select {
	case <-wake:
	default:
		t.Fatal("远端兜底刷新没有唤醒远端 feed")
	}
	if changes := f.bus.ChangesSince(cursor); changes.List || len(changes.Keys) > 0 {
		t.Fatalf("分组没变时不应发布本机列表通知: %+v", changes)
	}

	remote.groups = []store.WorkspaceGroup{{ID: "g1", Name: "renamed"}}
	f.refreshRemote()
	if changes := f.bus.ChangesSince(cursor); !changes.List {
		t.Fatalf("分组变化必须重建本机列表: %+v", changes)
	}
}

func TestDiffFleetRows(t *testing.T) {
	a := FleetRow{Key: "a", Session: store.Session{Ref: store.Ref{Engine: "claude"}}}
	b := FleetRow{Key: "b", Session: store.Session{Ref: store.Ref{Engine: "claude"}}}
	changed := FleetRow{Key: "a", Session: store.Session{Ref: store.Ref{Engine: "claude"}, Status: store.StatusInProgress}}

	upsert, removed := diffFleetRows(indexFleetRows([]FleetRow{a, b}), []FleetRow{changed})
	if len(upsert) != 1 || upsert[0].Status != store.StatusInProgress {
		t.Fatalf("upsert = %+v", upsert)
	}
	if len(removed) != 1 || removed[0] != "b" {
		t.Fatalf("removed = %+v", removed)
	}

	upsert, removed = diffFleetRows(indexFleetRows([]FleetRow{a}), []FleetRow{a})
	if len(upsert) != 0 || len(removed) != 0 {
		t.Fatalf("unchanged rows must not be sent: upsert=%+v removed=%+v", upsert, removed)
	}
}

func TestRemoteHistoryCanExceedGatewayWatchLimit(t *testing.T) {
	events := make([]engine.Event, streamproto.MaxWatchTail+2)
	for i := range events {
		events[i] = engine.Event{Type: engine.TypeAssistant, Text: "reply"}
	}
	events[0] = engine.Event{Type: engine.TypeUser, Text: "first message"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("tail") != "6401" || r.URL.Query().Get("skip_canonical") != "true" {
			t.Errorf("expected an expanded raw HTTP window, got %s", r.URL)
			http.Error(w, "invalid query", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(store.Transcript{Status: store.StatusCompleted, Next: 9000, Events: events})
	}))
	defer srv.Close()
	client, err := gatewayclient.Open(gatewayclient.Options{URL: srv.URL, Token: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := newTestFleet(t, client)
	ref := store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "long-thread"}
	earlier := true
	f.gwWatches[ref.String()] = &remoteWatch{
		tail: streamproto.MaxWatchTail, ready: true, earlier: &earlier, status: store.StatusCompleted,
		next: 9000, raw: events[2:], subs: map[chan struct{}]struct{}{},
	}
	key := "r:" + ref.String()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var page ConversationUpdate
	err = f.followRemote(ctx, ConversationFollow{
		ConversationRead: ConversationRead{ID: key, Tail: 6400, Raw: true}, UntilIdle: true,
	}, fleetRoute{machine: ref.Machine, engine: ref.Engine, native: ref.NativeID}, func(update ConversationUpdate) error {
		page = update
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !page.Reset || page.HasEarlier || len(page.Events) != len(events) || page.Events[0].Text != "first message" {
		t.Fatalf("expanded window: reset %t, has earlier %t, %d events", page.Reset, page.HasEarlier, len(page.Events))
	}
}

func TestGatewayWatchResumesCachedAndLiveHistory(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	watches := make(chan streamproto.Request, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		for {
			var req streamproto.Request
			if wsjson.Read(ctx, ws, &req) != nil {
				return
			}
			watches <- req
		}
	}))
	defer srv.Close()
	client, err := gatewayclient.Open(gatewayclient.Options{URL: srv.URL, Token: "test"})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := newTestFleet(t, client)
	f.gwConn, err = client.Stream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer f.gwConn.Close()
	const ref = "gpu-1:codex:reopen"
	page := store.Transcript{Session: "r:" + ref, Next: 8, Events: []engine.Event{{MessageID: "first", Text: "cached", Type: engine.TypeUser}}}
	f.saveHistory(ctx, 0, page.Session, page)
	_, release := f.subscribeRemote(ctx, ref, 10, true)
	defer release()
	expect := func(cursor int64, count int) {
		t.Helper()
		select {
		case req := <-watches:
			if req.Resume == nil || req.Resume.Cursor != cursor || req.Resume.Count != count || req.Reset || req.After != 0 {
				t.Fatalf("expected verified resume at %d: %+v", cursor, req)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	expect(8, 1)
	if f.remoteTranscript(ref).ready {
		t.Fatal("cache marked current without verification")
	}
	reply := streamproto.Message{Type: streamproto.TypeTranscript, Session: ref, ResumedFrom: 8, Next: 11, Events: []engine.Event{{MessageID: "second", Text: "new", Type: engine.TypeAssistant}}}
	f.handleGatewayMessage(ctx, reply, 0)
	f.handleGatewayMessage(ctx, reply, 0)
	got := f.remoteTranscript(ref)
	if !got.ready || len(got.raw) != 2 || got.raw[0].Text != "cached" || got.raw[1].Text != "new" {
		t.Fatalf("suffix was lost or replayed: %+v", got)
	}
	if err = f.resubscribeGatewayWatches(ctx); err != nil {
		t.Fatal(err)
	}
	expect(11, 2)
}
