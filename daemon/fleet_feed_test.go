//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// A CLI writing its transcript publishes a list notice on every append. The
// feed merges notices while waiting for a pause in them, but a running turn may
// never pause; the merge must give up waiting and send anyway.
func TestListFeedRefreshesWhileNoticesKeepComing(t *testing.T) {
	f, db := newTestFleet(t, nil)
	f.bus = newBus()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	commit := func(title string) {
		now := time.Now().UTC()
		err := db.Commit(ctx, local.Key{Engine: "claude", NativeID: "n1"}, local.Step{
			Path: "/tmp/n1.jsonl", Offset: 1, Updated: now, Size: 1, ModTime: now, Complete: true,
			Meta: engine.SessionMeta{CWD: "/work", Title: title},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	commit("first")
	msgs := make(chan FleetFeedMessage, 16)
	go func() {
		_ = f.followLocalRows(ctx, func(m FleetFeedMessage) error {
			msgs <- m
			return nil
		})
	}()
	select {
	case <-msgs:
	case <-time.After(5 * time.Second):
		t.Fatal("no first message")
	}

	// Publish faster than the merge's quiet period, so it never sees a pause.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				f.bus.PublishList()
			}
		}
	}()
	time.Sleep(200 * time.Millisecond)
	commit("second")
	select {
	case m := <-msgs:
		if len(m.Upsert) == 0 {
			t.Fatalf("message without the changed row: %+v", m)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("continuous notices starved the list feed")
	}
}

// A burst that names a session the feed already sent is read by ref. A
// subagent transcript, or one in an excluded directory, changes no row; a
// session the feed has never sent is a new row and needs the whole list.
func TestScopeFromReadsOnlyTheNamedRows(t *testing.T) {
	f, db := newTestFleet(t, nil)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, one := range []struct{ native, parent string }{{"n1", ""}, {"n2", ""}, {"sub", "n1"}, {"new", ""}} {
		if err := db.Commit(ctx, local.Key{Engine: "claude", NativeID: one.native}, local.Step{
			Path: "/tmp/" + one.native + ".jsonl", Offset: 1, Updated: now, Size: 1, ModTime: now,
			Complete: true, Parent: one.parent, Meta: engine.SessionMeta{CWD: "/work", Title: one.native},
		}); err != nil {
			t.Fatal(err)
		}
	}
	last := map[string]FleetRow{
		"claude:n1": {Key: "claude:n1", Session: store.Session{Ref: store.Ref{Engine: "claude", NativeID: "n1"}, Title: "n1"}},
		"claude:n2": {Key: "claude:n2", Session: store.Session{Ref: store.Ref{Engine: "claude", NativeID: "n2"}, Title: "n2"}},
	}
	scope := f.scopeFrom(ctx, indexSentRows(last), []string{"claude:n2"}, false)
	if scope.mode != scopeSome || len(scope.refs) != 1 || scope.refs[0].NativeID != "n2" {
		t.Fatalf("scope = %+v", scope)
	}
	if keys := scope.previous[scope.refs[0]]; len(keys) != 1 || keys[0] != "claude:n2" {
		t.Fatalf("previous keys = %+v", keys)
	}
	if got := f.scopeFrom(ctx, indexSentRows(last), []string{"claude:sub"}, false); got.mode != scopeNone {
		t.Fatalf("subagent scope = %+v", got)
	}
	if got := f.scopeFrom(ctx, indexSentRows(last), []string{"claude:new"}, false); got.mode != scopeWholeList {
		t.Fatalf("new session scope = %+v", got)
	}
	if got := f.scopeFrom(ctx, indexSentRows(last), nil, false); got.mode != scopeWholeList {
		t.Fatalf("unnamed list scope = %+v", got)
	}
}

// A managed conversation keeps the ID of its first run, and a running turn's
// reconcile publishes that ID rather than the current run's. It names the row
// the feed already sent, so the burst is a partial read.
func TestScopeFromKnowsTheConversationID(t *testing.T) {
	f, _ := newTestFleet(t, nil)
	last := map[string]FleetRow{
		"conv1": {Key: "conv1", Session: store.Session{
			Ref: store.Ref{Engine: "claude", NativeID: "n1"}, ConversationID: "conv1", ManagedID: "run2",
		}},
	}
	scope := f.scopeFrom(context.Background(), indexSentRows(last), []string{"conv1"}, false)
	if scope.mode != scopeSome || len(scope.refs) != 1 || scope.refs[0].NativeID != "n1" {
		t.Fatalf("scope = %+v", scope)
	}
}

// A conversation's row moves on to its newest run, but an older run keeps
// publishing its own ID on every reconcile pass. That ID is not the row's key,
// so the feed resolves it to the session and reads the row the window already
// holds instead of rebuilding every row.
func TestScopeFromResolvesAnOlderRunID(t *testing.T) {
	f, db := newTestFleet(t, nil)
	ctx := context.Background()
	const native = "d004a560-ff2f-4911-9e5a-c3a015efbcd0"
	const oldRun, newRun = "aaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbb"
	now := time.Now().UTC()
	if err := db.Commit(ctx, local.Key{Engine: "claude", NativeID: native}, local.Step{
		Path: "/tmp/n1.jsonl", Offset: 1, Updated: now, Size: 1, ModTime: now, Complete: true,
		Meta: engine.SessionMeta{CWD: "/work", Title: "客户端"},
	}); err != nil {
		t.Fatal(err)
	}
	writeRun := func(id, status string, created time.Time) {
		dir := filepath.Join(f.manager.Root(), id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(session.Session{
			ID: id, Machine: "mac", Origin: "managed", Engine: "claude",
			NativeID: native, Status: status, Created: created, Updated: created,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "metadata.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeRun(oldRun, session.StatusCancelled, now.Add(-time.Hour))
	writeRun(newRun, session.StatusCompleted, now)
	// The conversation has no run that started it, so its row keeps the
	// engine-qualified key rather than a run ID.
	key := "claude:" + native
	last := map[string]FleetRow{
		key: {Key: key, Session: store.Session{
			Ref: store.Ref{Engine: "claude", NativeID: native}, ConversationID: key, ManagedID: newRun,
		}},
	}
	scope := f.scopeFrom(ctx, indexSentRows(last), []string{oldRun}, false)
	if scope.mode != scopeSome || len(scope.refs) != 1 || scope.refs[0].NativeID != native {
		t.Fatalf("scope = %+v", scope)
	}
	if got := scope.previous[scope.refs[0]]; len(got) != 1 || got[0] != key {
		t.Fatalf("previous keys = %+v", got)
	}
	// An ID that names no run changes nothing.
	if got := f.scopeFrom(ctx, indexSentRows(last), []string{"cccccccccccccccccccccccc"}, false); got.mode != scopeNone {
		t.Fatalf("unknown run scope = %+v", got)
	}
}

// A fast writer names its session once per commit. The burst limit counts
// sessions, so a repeated key must stay a partial read instead of rebuilding
// every row.
func TestScopeFromCountsSessionsNotNotices(t *testing.T) {
	f, _ := newTestFleet(t, nil)
	last := map[string]FleetRow{
		"claude:n1": {Key: "claude:n1", Session: store.Session{Ref: store.Ref{Engine: "claude", NativeID: "n1"}}},
	}
	keys := make([]string, 0, maxScopedKeys*2)
	for range maxScopedKeys * 2 {
		keys = append(keys, "claude:n1")
	}
	scope := f.scopeFrom(context.Background(), indexSentRows(last), keys, false)
	if scope.mode != scopeSome || len(scope.refs) != 1 {
		t.Fatalf("scope = %+v", scope)
	}
}

// A scoped build replaces the rows it read, removes a row that no longer
// appears, and names a new key together with the old one in one message.
func TestMergeScopedRowsReplacesMovedKeys(t *testing.T) {
	row := func(key, title string) FleetRow {
		return FleetRow{Key: key, Session: store.Session{
			Ref: store.Ref{Engine: "claude", NativeID: "n1"}, Title: title,
		}}
	}
	ref := store.Ref{Engine: "claude", NativeID: "n1"}
	last := map[string]FleetRow{"old": row("old", "first"), "other": row("other", "kept")}
	index := indexSentRows(last)
	upsert, removed := mergeScopedRows(index, []FleetRow{row("new", "second")}, map[store.Ref][]string{ref: {"old"}})
	if len(upsert) != 1 || upsert[0].Key != "new" || len(removed) != 1 || removed[0] != "old" {
		t.Fatalf("upsert = %+v, removed = %+v", upsert, removed)
	}
	if len(index.byBusKey["old"]) != 0 || len(index.byBusKey["new"]) != 1 || len(index.byRef[ref]) != 2 {
		t.Fatalf("stale index after move: %+v", index)
	}
	if _, ok := last["old"]; ok {
		t.Fatal("the old key stayed in the window's rows")
	}
	if last["new"].Title != "second" || last["other"].Title != "kept" {
		t.Fatalf("rows = %+v", last)
	}
}

// While a turn runs, a transcript append changes one row. The feed reads that
// session, not every session in the store.
func TestListFeedSendsOnlyTheChangedRow(t *testing.T) {
	f, db := newTestFleet(t, nil)
	f.bus = newBus()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	commit := func(native, title string, at time.Time) {
		if err := db.Commit(ctx, local.Key{Engine: "claude", NativeID: native}, local.Step{
			Path: "/tmp/" + native + ".jsonl", Offset: 1, Updated: at, Size: 1, ModTime: at, Complete: true,
			Meta: engine.SessionMeta{CWD: "/work", Title: title},
		}); err != nil {
			t.Fatal(err)
		}
	}
	commit("n1", "first", time.Now().Add(-time.Minute))
	commit("n2", "other", time.Now().Add(-2*time.Minute))
	msgs := make(chan FleetFeedMessage, 16)
	go func() {
		_ = f.followLocalRows(ctx, func(m FleetFeedMessage) error {
			msgs <- m
			return nil
		})
	}()
	select {
	case m := <-msgs:
		if !m.Full || len(m.Rows) != 2 {
			t.Fatalf("first message = %+v", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no first message")
	}
	commit("n1", "second", time.Now())
	f.bus.PublishConversations("claude:n1")
	select {
	case m := <-msgs:
		if m.Full || len(m.Upsert) != 1 || len(m.Removed) != 0 {
			t.Fatalf("partial message = %+v", m)
		}
		if got := m.Upsert[0]; got.NativeID != "n1" || got.Title != "second" {
			t.Fatalf("upserted row = %+v", got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("no message for the changed row")
	}
}

func TestScopeFromSingleNoticeCost(t *testing.T) {
	f, _ := newTestFleet(t, nil)
	cost := func(n int) float64 {
		last := make(map[string]FleetRow, n)
		for i := range n {
			id := strconv.Itoa(i)
			last[id] = FleetRow{Key: id, Session: store.Session{Ref: store.Ref{Engine: "codex", NativeID: id}, ManagedID: "run" + id}}
		}
		index := indexSentRows(last)
		return testing.AllocsPerRun(5, func() {
			scope := f.scopeFrom(t.Context(), index, []string{"codex:1"}, false)
			if scope.mode != scopeSome || len(scope.refs) != 1 || scope.refs[0].NativeID != "1" {
				t.Fatalf("wrong scope %+v", scope)
			}
		})
	}
	small, large := cost(10), cost(5000)
	t.Logf("allocations per notice: 10 rows %.0f, 5000 rows %.0f", small, large)
	if large > small*2 {
		t.Fatal("single notice rebuilds the whole index")
	}
}
