package source

import (
	"context"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// TestUnreadIsDecidedWhenTheTurnEnds: a running session's streaming updates
// must not light the unread dot; only the finished turn is unread.
func TestUnreadIsDecidedWhenTheTurnEnds(t *testing.T) {
	now := time.Now()
	read := now.Add(-time.Hour)
	s := &Sessions{prefs: uiPrefs{
		Initialized: true,
		ReadAt:      map[string]time.Time{"k": read},
	}}

	running := model.Session{Key: "k", Active: true, Updated: now}
	s.applyPrefs(&running)
	if running.Unread {
		t.Fatal("a running turn is unread before it ends")
	}

	done := model.Session{Key: "k", Active: false, Updated: now}
	s.applyPrefs(&done)
	if !done.Unread {
		t.Fatal("a finished turn after the last read is unread")
	}

	old := model.Session{Key: "k", Active: false, Updated: read}
	s.applyPrefs(&old)
	if old.Unread {
		t.Fatal("a session read after its last update is not unread")
	}
}

// TestUnreadIgnoresTheTailOfTheTurnAlreadyRead: a collector writes the last
// events of a turn moments after the window marked it read; that is the same
// turn, while a genuinely later message is still unread.
func TestUnreadIgnoresTheTailOfTheTurnAlreadyRead(t *testing.T) {
	read := time.Now()
	s := &Sessions{prefs: uiPrefs{
		Initialized: true,
		ReadAt:      map[string]time.Time{"k": read},
	}}

	tail := model.Session{Key: "k", Updated: read.Add(25 * time.Millisecond)}
	s.applyPrefs(&tail)
	if tail.Unread {
		t.Fatal("the tail of the turn that was read is not unread")
	}

	next := model.Session{Key: "k", Updated: read.Add(3 * time.Second)}
	s.applyPrefs(&next)
	if !next.Unread {
		t.Fatal("a message after the read mark is unread")
	}
}

// TestSetArchivedWritesTheLocalStore: the desktop's archive is the CLI's
// archive for a collected session, not just a window preference.
func TestSetArchivedWritesTheLocalStore(t *testing.T) {
	db, err := local.Open(t.TempDir(), "mac")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	now := time.Now().UTC()
	key := local.Key{Engine: "claude", NativeID: "n1"}
	err = db.Commit(ctx, key, local.Step{
		Path: "one.jsonl", Offset: 1, Complete: true, Updated: now,
		Meta: engine.SessionMeta{CWD: "/repo"},
		Events: []store.Event{{Offset: 1, Index: 0, Event: engine.Event{
			Time: now, Type: engine.TypeUser, Text: "hi",
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := &Sessions{local: db}
	s.routes = map[string]route{"c:claude:n1": {kind: routeLocal, engine: "claude", native: "n1"}}

	if err := s.SetArchived(ctx, "c:claude:n1", true); err != nil {
		t.Fatal(err)
	}
	row, err := db.GetSession(ctx, store.Ref{Engine: "claude", NativeID: "n1"})
	if err != nil {
		t.Fatal(err)
	}
	if !row.Archived {
		t.Fatal("the local store was not archived")
	}

	if err := s.SetArchived(ctx, "c:claude:n1", false); err != nil {
		t.Fatal(err)
	}
	row, err = db.GetSession(ctx, store.Ref{Engine: "claude", NativeID: "n1"})
	if err != nil {
		t.Fatal(err)
	}
	if row.Archived {
		t.Fatal("the local store was not unarchived")
	}
}

func TestMapRowRoutes(t *testing.T) {
	const machine = "mac"
	cases := []struct {
		name string
		row  store.Session
		key  string
		kind routeKind
	}{
		{
			name: "managed on this machine",
			row: store.Session{
				Ref: store.Ref{Machine: machine, Engine: "claude", NativeID: "n1"},
				CWD: "/repo", Title: "Managed", ManagedID: "abc",
			},
			key: "abc", kind: routeManaged,
		},
		{
			name: "collected on this machine",
			row: store.Session{
				Ref: store.Ref{Machine: machine, Engine: "codex", NativeID: "n2"},
				CWD: "/repo", Title: "Collected",
			},
			key: "codex:n2", kind: routeLocal,
		},
		{
			name: "another machine",
			row: store.Session{
				Ref: store.Ref{Machine: "linux", Engine: "agy", NativeID: "n3"},
				CWD: "/repo", Title: "Remote",
			},
			key: "r:linux:agy:n3", kind: routeRemote,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			view, route := mapRow(tc.row, machine)
			if view.Key != tc.key {
				t.Fatalf("key = %q, want %q", view.Key, tc.key)
			}
			if route.kind != tc.kind {
				t.Fatalf("kind = %v, want %v", route.kind, tc.kind)
			}
			if view.Remote != (tc.kind == routeRemote) {
				t.Fatalf("remote = %v", view.Remote)
			}
			if route.native != tc.row.NativeID {
				t.Fatalf("route native = %q, want %q", route.native, tc.row.NativeID)
			}
		})
	}
}

func TestMapRowFallsBackToTheDirectoryAsTitle(t *testing.T) {
	view, _ := mapRow(store.Session{
		Ref: store.Ref{Machine: "mac", Engine: "claude", NativeID: "n1"},
		CWD: "/repo/oneAgent",
	}, "mac")
	if view.Title != "oneAgent" {
		t.Fatalf("title = %q, want oneAgent", view.Title)
	}
}

// TestCorrectActivityUsesTheNewestEvent stands in for a CLI that touches its
// session file long after the last message: the list must show the message
// time, not the file time, and leave a session with no events alone.
func TestCorrectActivityUsesTheNewestEvent(t *testing.T) {
	db, err := local.Open(t.TempDir(), "mac")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().UTC()
	spoke := now.Add(-72 * time.Hour)
	key := local.Key{Engine: "claude", NativeID: "n1"}
	err = db.Commit(context.Background(), key, local.Step{
		Path: "one.jsonl", Offset: 10, Complete: true,
		Updated: now, // the file was touched now
		Events: []store.Event{
			{Offset: 1, Index: 0, Event: engine.Event{Time: spoke, Type: engine.TypeUser, Text: "hi"}},
			{Offset: 2, Index: 0, Event: engine.Event{Time: spoke.Add(time.Minute), Type: engine.TypeAssistant, Text: "ok"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	rows := []store.Session{
		{Ref: store.Ref{Machine: "mac", Engine: "claude", NativeID: "n1"}, Updated: now},
		{Ref: store.Ref{Machine: "mac", Engine: "claude", NativeID: "n2"}, Updated: now},
	}
	s := &Sessions{local: db}
	s.correctActivity(context.Background(), rows)

	if want := spoke.Add(time.Minute); !rows[0].Updated.Equal(want) {
		t.Fatalf("updated = %v, want the last event at %v", rows[0].Updated, want)
	}
	if !rows[1].Updated.Equal(now) {
		t.Fatalf("a session without events kept %v, want %v", rows[1].Updated, now)
	}
}

// TestUnreadUsesStoredEventsNotTheFileTime: a session file can be touched for
// metadata long after its last message and after the window marked the session
// read. When the row is older than correctActivity's lookback, the unread check
// must still trust the events, or the dot never goes away.
func TestUnreadUsesStoredEventsNotTheFileTime(t *testing.T) {
	db, err := local.Open(t.TempDir(), "mac")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()

	now := time.Now().UTC()
	read := now.Add(-60 * 24 * time.Hour)
	touched := read.Add(3 * time.Hour)
	commit := func(id string, updated time.Time, events ...time.Time) {
		step := local.Step{Path: id + ".jsonl", Offset: 10, Complete: true, Updated: updated}
		for i, at := range events {
			step.Events = append(step.Events, store.Event{Offset: int64(i + 1), Event: engine.Event{
				Time: at, Type: engine.TypeAssistant, Text: "ok",
			}})
		}
		if err := db.Commit(ctx, local.Key{Engine: "codex", NativeID: id}, step); err != nil {
			t.Fatal(err)
		}
	}
	// The last event is the one the window read; only the file moved later.
	commit("read", touched, read.Add(-time.Minute))
	// A real message came after the read mark, then the file moved again.
	commit("new", touched, read.Add(time.Minute))
	// No stored events: the file time is all there is and stays unread.

	s := &Sessions{local: db, prefs: uiPrefs{
		Initialized: true,
		ReadAt: map[string]time.Time{
			"c:codex:read": read,
			"c:codex:new":  read,
			"c:codex:none": read,
		},
	}}
	routes := map[string]route{
		"c:codex:read": {kind: routeLocal, engine: "codex", native: "read"},
		"c:codex:new":  {kind: routeLocal, engine: "codex", native: "new"},
		"c:codex:none": {kind: routeLocal, engine: "codex", native: "none"},
	}
	rows := []model.Session{
		{Key: "c:codex:read", Engine: "codex", Updated: touched},
		{Key: "c:codex:new", Engine: "codex", Updated: touched},
		{Key: "c:codex:none", Engine: "codex", Updated: touched},
	}
	for i := range rows {
		s.applyPrefs(&rows[i])
	}

	s.correctUnread(ctx, rows, routes)

	if rows[0].Unread {
		t.Fatal("a metadata rewrite did not make the session unread")
	}
	if want := read.Add(-time.Minute); !rows[0].Updated.Equal(want) {
		t.Fatalf("read row updated = %v, want its last event %v", rows[0].Updated, want)
	}
	if !rows[1].Unread {
		t.Fatal("a message after the read mark is unread")
	}
	if rows[2].Unread != true || !rows[2].Updated.Equal(touched) {
		t.Fatalf("row without events = %+v, want the file time kept and unread", rows[2])
	}
}

// TestNativeContinuationClearsAFailedStatus: a managed send can fail (or be
// refused as busy) because another process owns the conversation, and that
// process then keeps talking. The newer native event means the conversation went
// on, so the row must not keep saying failed or busy.
func TestNativeContinuationClearsAFailedStatus(t *testing.T) {
	db, err := local.Open(t.TempDir(), "mac")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()

	now := time.Now().UTC()
	failedAt := now.Add(-time.Hour)
	continued := failedAt.Add(10 * time.Minute)
	before := failedAt.Add(-10 * time.Minute)
	commit := func(id string, at time.Time) {
		err := db.Commit(ctx, local.Key{Engine: "codex", NativeID: id}, local.Step{
			Path: id + ".jsonl", Offset: 1, Complete: true, Updated: at,
			Events: []store.Event{{Offset: 1, Event: engine.Event{Time: at, Type: engine.TypeAssistant, Text: "ok"}}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	commit("continued", continued)
	commit("before", before)
	commit("busy", continued)
	commit("timeout", continued)

	rows := []store.Session{
		{Ref: store.Ref{Engine: "codex", NativeID: "continued"}, ManagedID: "m1", Status: store.StatusFailed, State: "done", Updated: continued},
		{Ref: store.Ref{Engine: "codex", NativeID: "before"}, ManagedID: "m2", Status: store.StatusFailed, State: "done", Updated: failedAt},
		{Ref: store.Ref{Engine: "codex", NativeID: "none"}, ManagedID: "m3", Status: store.StatusFailed, State: "done", Updated: failedAt},
		{Ref: store.Ref{Engine: "codex", NativeID: "busy"}, ManagedID: "m4", Status: store.StatusIncomplete, IncompleteReason: store.ReasonBusy, State: "done", Updated: continued},
		{Ref: store.Ref{Engine: "codex", NativeID: "timeout"}, ManagedID: "m5", Status: store.StatusIncomplete, IncompleteReason: store.ReasonTimeout, State: "done", Updated: continued},
	}
	s := &Sessions{local: db}
	s.followNativeAfterFailureAt(ctx, rows, func(id string) (time.Time, bool) {
		return failedAt, id != ""
	})

	if rows[0].Status != store.StatusCompleted {
		t.Fatalf("continued row status = %q, want completed", rows[0].Status)
	}
	if !rows[0].Updated.Equal(continued) {
		t.Fatalf("continued row updated = %v, want %v", rows[0].Updated, continued)
	}
	if rows[1].Status != store.StatusFailed || !rows[1].Updated.Equal(failedAt) {
		t.Fatalf("event before the failure = %+v, want failed", rows[1])
	}
	if rows[2].Status != store.StatusFailed {
		t.Fatalf("row without events status = %q, want failed", rows[2].Status)
	}
	if rows[3].Status != store.StatusCompleted || rows[3].IncompleteReason != "" {
		t.Fatalf("busy row = %+v, want completed without a reason", rows[3])
	}
	if rows[4].Status != store.StatusIncomplete || rows[4].IncompleteReason != store.ReasonTimeout {
		t.Fatalf("timeout row = %+v, want it left alone", rows[4])
	}
}
