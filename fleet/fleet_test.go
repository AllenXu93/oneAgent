package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

func TestListGetRead(t *testing.T) {
	ctx := context.Background()
	db := memstore.New()
	ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
	row := store.Session{Ref: ref, CWD: "/work", Updated: time.Now()}
	if err := db.WriteBatch(ctx, row, []store.Event{{Event: engine.Event{Type: "user", Text: "hello"}}}); err != nil {
		t.Fatal(err)
	}
	if got, _, err := List(ctx, db, store.SessionQuery{Machine: "b", Limit: 10}); err != nil || len(got) != 0 {
		t.Fatalf("other machine: %+v %v", got, err)
	}
	if got, _, err := List(ctx, db, store.SessionQuery{Limit: 10}); err != nil || len(got) != 1 || got[0].Address != "a:claude:s1" {
		t.Fatalf("list: %+v %v", got, err)
	}
	if got, err := Get(ctx, db, ref); err != nil || got.CWD != "/work" {
		t.Fatalf("get: %+v %v", got, err)
	}
	got, err := Read(ctx, db, ReadParams{Ref: ref})
	if err != nil || got.Session != "a:claude:s1" || len(got.Events) != 1 || got.Events[0].Text != "hello" {
		t.Fatalf("read: %+v %v", got, err)
	}
	if again, _ := Read(ctx, db, ReadParams{Ref: ref, After: got.Next}); len(again.Events) != 0 {
		t.Fatalf("after the cursor: %+v", again)
	}
	if _, err = Read(ctx, db, ReadParams{Ref: store.Ref{Machine: "a", Engine: "claude", NativeID: "none"}}); err == nil {
		t.Fatal("missing session read")
	}
}

func TestDispatchOffline(t *testing.T) {
	_, err := Dispatch(context.Background(), memstore.New(), "gone", store.Command{Kind: "stop", ID: "x"})
	if !errors.Is(err, ErrOffline) {
		t.Fatalf("err = %v", err)
	}
}

// A remote transcript is shown in the same views as a local one.
func TestReadViews(t *testing.T) {
	ctx := context.Background()
	db := memstore.New()
	ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
	events := []store.Event{
		{Index: 0, Event: engine.Event{Type: engine.TypeUser, Text: "go"}},
		{Index: 1, Event: engine.Event{Type: engine.TypeThinking, Text: "hm"}},
		{Index: 2, Event: engine.Event{Type: engine.TypeToolUse, Tool: "Bash", CallID: "t", Input: []byte(`{"command":"ls"}`)}},
		{Index: 3, Event: engine.Event{Type: engine.TypeToolResult, CallID: "t", Output: "files", OutputBytes: 5}},
		{Index: 4, Event: engine.Event{Type: engine.TypeAssistant, Text: "done"}},
	}
	if err := db.WriteBatch(ctx, store.Session{Ref: ref, CWD: "/w", Updated: time.Now()}, events); err != nil {
		t.Fatal(err)
	}
	kinds := func(view session.View) string {
		got, err := Read(ctx, db, ReadParams{Ref: ref, View: view})
		if err != nil {
			t.Fatal(err)
		}
		var parts []string
		for _, e := range got.Events {
			parts = append(parts, e.Type)
		}
		return strings.Join(parts, " ")
	}
	if got := kinds(session.ViewDefault); got != "user tool assistant" {
		t.Fatalf("default = %s", got)
	}
	if got := kinds(session.ViewChat); got != "user assistant" {
		t.Fatalf("chat = %s", got)
	}
	if got := kinds(session.ViewFull); got != "user thinking tool_use tool_result assistant" {
		t.Fatalf("full = %s", got)
	}
}

// Rows written before the rename still read as the current event names.
func TestReadNormalizesOldEventNames(t *testing.T) {
	ctx := context.Background()
	db := memstore.New()
	ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "old"}
	events := []store.Event{
		{Index: 0, Event: engine.Event{Type: "text", Text: "hi"}},
		{Index: 1, Event: engine.Event{Type: "status", Text: "模型: m"}},
	}
	if err := db.WriteBatch(ctx, store.Session{Ref: ref, Updated: time.Now()}, events); err != nil {
		t.Fatal(err)
	}
	got, err := Read(ctx, db, ReadParams{Ref: ref})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Events) != 2 || got.Events[0].Type != engine.TypeAssistant || got.Events[1].Type != engine.TypeNotice {
		t.Fatalf("events = %+v", got.Events)
	}
}

// recordingReader remembers how many events each read asked for.
type recordingReader struct {
	store.Reader
	asked []int
}

func (r *recordingReader) ReadEvents(ctx context.Context, ref store.Ref, after int64, tail int) ([]engine.Event, int64, error) {
	r.asked = append(r.asked, tail)
	return r.Reader.ReadEvents(ctx, ref, after, tail)
}

// A tail reads only what can fill the page, and the page is the same as a full read's.
func TestReadTailFetchesLittle(t *testing.T) {
	ctx := context.Background()
	db := memstore.New()
	ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
	var events []store.Event
	// One chat message per 100 events, so the first window cannot fill a page of 5.
	const total = 2000
	for i := 0; i < total; i++ {
		kind, text := engine.TypeThinking, "hm"
		if i%100 == 0 {
			kind, text = engine.TypeAssistant, fmt.Sprintf("reply %d", i)
		}
		events = append(events, store.Event{Index: i, Event: engine.Event{Type: kind, Text: text}})
	}
	if err := db.WriteBatch(ctx, store.Session{Ref: ref, Updated: time.Now()}, events); err != nil {
		t.Fatal(err)
	}
	whole, err := Read(ctx, db, ReadParams{Ref: ref, Raw: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		p     ReadParams
		first int // the most events the first read may ask for
		last  string
		count int
	}{
		{"raw", ReadParams{Ref: ref, Tail: 5, Raw: true}, 6, "hm", 5},
		{"full", ReadParams{Ref: ref, Tail: 5, View: session.ViewFull}, 6, "hm", 5},
		{"chat", ReadParams{Ref: ref, Tail: 5, View: session.ViewChat}, 5 * chatOverfetch, "reply 1900", 5},
		{"chat larger than the session", ReadParams{Ref: ref, Tail: 500, View: session.ViewChat}, 500 * chatOverfetch, "reply 1900", 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := &recordingReader{Reader: db}
			got, err := Read(ctx, reader, tc.p)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Events) != tc.count || got.Events[len(got.Events)-1].Text != tc.last {
				t.Fatalf("%d events, last %+v", len(got.Events), got.Events[len(got.Events)-1])
			}
			if (tc.name == "raw" || tc.name == "full") && !got.HasEarlier {
				t.Fatal("bounded window omitted older events without reporting it")
			}
			if got.Next != whole.Next {
				t.Fatalf("next = %d, want %d", got.Next, whole.Next)
			}
			if reader.asked[0] == 0 || reader.asked[0] > tc.first {
				t.Fatalf("first read asked for %d events", reader.asked[0])
			}
		})
	}
	if _, err = Read(ctx, db, ReadParams{Ref: ref, After: 1, Tail: 1}); err == nil {
		t.Fatal("a tail after a cursor was accepted")
	}
}

// The queued command says the version it needs, so an old daemon can tell.
func TestDispatchStampsTheVersion(t *testing.T) {
	db := memstore.New()
	if err := db.Heartbeat(context.Background(), "m"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		command store.Command
		want    int
	}{
		{store.Command{Kind: "stop", ID: "x"}, 1},
		{store.Command{Kind: "run", Fork: true}, 2},
		{store.Command{Kind: "run", Images: []string{"/tmp/photo.png"}}, 1},
		{store.Command{Kind: "run", Images: []string{"data:image/png;base64,cG5n"}}, 5},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		_, _ = Dispatch(ctx, db, "m", tc.command)
		cancel()
		_, payload, err := db.Claim(context.Background(), "m")
		if err != nil {
			t.Fatal(err)
		}
		var got store.Command
		if err = json.Unmarshal(payload, &got); err != nil || got.Version != tc.want {
			t.Fatalf("%s: %s, %v", tc.command.Kind, payload, err)
		}
	}
}

// An aged-out turn can still be opened by the key a summary or a notification
// kept. Only the pages that hold it are read, and a turn that crosses a page
// boundary is assembled from both.
func TestFindTurnReadsThePagesThatHoldIt(t *testing.T) {
	ctx := context.Background()
	db := memstore.New()
	ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
	const total = 5000
	at := time.Now().UTC()
	events := make([]store.Event, total)
	for i := range events {
		events[i] = store.Event{Index: i, Event: engine.Event{
			Type: engine.TypeAssistant, Text: "filler", TurnID: "turn_fill", Turn: 1, Time: at,
		}}
	}
	events[0].Event = engine.Event{Type: engine.TypeUser, Text: "old ask", TurnID: "turn_old", Turn: 2, Time: at}
	events[1].Event = engine.Event{Type: engine.TypeAssistant, Text: "old reply", TurnID: "turn_old", Turn: 2, Time: at}
	// This turn straddles the boundary between the two stored pages.
	events[999].Event = engine.Event{Type: engine.TypeUser, Text: "split ask", TurnID: "turn_split", Turn: 3, Time: at}
	events[1000].Event = engine.Event{Type: engine.TypeAssistant, Text: "split reply", TurnID: "turn_split", Turn: 3, Time: at}
	if err := db.WriteBatch(ctx, store.Session{Ref: ref, Updated: at}, events); err != nil {
		t.Fatal(err)
	}
	page := func(ctx context.Context, before int64, tail int) (store.Transcript, error) {
		return Read(ctx, db, ReadParams{Ref: ref, Raw: true, SkipCanonical: true, Before: before, Tail: tail})
	}
	for _, tc := range []struct {
		key    string
		blocks []string
	}{
		{"id:turn_old", []string{"old ask", "old reply"}},
		{"turn_split", []string{"split ask", "split reply"}},
	} {
		turn, err := FindTurn(ctx, page, tc.key, "", "")
		if err != nil {
			t.Fatalf("%s: %v", tc.key, err)
		}
		if turn.Key != "id:"+strings.TrimPrefix(tc.key, "id:") || len(turn.Blocks) != len(tc.blocks) {
			t.Fatalf("%s: turn %+v", tc.key, turn)
		}
		for i, text := range tc.blocks {
			if turn.Blocks[i].Text != text {
				t.Fatalf("%s: block %d = %q, want %q", tc.key, i, turn.Blocks[i].Text, text)
			}
		}
	}
	if _, err := FindTurn(ctx, page, "id:missing", "", ""); !errors.Is(err, store.ErrTurnNotFound) {
		t.Fatalf("missing turn: %v", err)
	}
	// An ordinal key belongs to one window and names no durable turn, so it is
	// rejected without reading the store.
	unused := func(context.Context, int64, int) (store.Transcript, error) {
		t.Fatal("an n: key was looked up")
		return store.Transcript{}, nil
	}
	if _, err := FindTurn(ctx, unused, "n:3", "", ""); !errors.Is(err, store.ErrTurnNotFound) {
		t.Fatalf("ordinal key: %v", err)
	}
}
