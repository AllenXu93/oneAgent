//go:build darwin || linux

package gateway

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/store"
)

func TestSummaryHistoryPagesWholeTurns(t *testing.T) {
	storetest.EachWithCoordinator(t, func(t *testing.T, db store.Store, _ string) {
		f := newFixtureWithStore(t, db)
		row := store.Session{Ref: store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "summary-page"}}
		now := time.Now().UTC()
		var events []store.Event
		add := func(kind, body string) {
			events = append(events, store.Event{Offset: int64(len(events) + 1), Event: engine.Event{Type: kind, Text: body, Time: now}})
		}
		add("user", "first")
		add("assistant", strings.Repeat("A", 301))
		add("user", "second")
		for range 425 {
			add("thinking", "step")
		}
		add("assistant", strings.Repeat("B", 301))
		ingest(t, f, row, events...)
		read := func(query string) store.Transcript {
			t.Helper()
			resp := f.request(t, http.MethodGet, "/v1/sessions/"+row.Ref.String()+"/events?"+query, readToken, "")
			var page store.Transcript
			if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &page) != nil {
				t.Fatalf("read %s: %d %s", query, resp.Code, resp.Body)
			}
			return page
		}
		page := read("view=summary&tail=1")
		if len(page.Events) != 0 || len(page.Turns) != 1 || page.Turns[0].User != "second" || len(page.Turns[0].Reply) != 301 || page.Turns[0].ReplyTruncated || !page.HasEarlier || page.Previous == 0 {
			t.Fatalf("newest: %+v", page)
		}
		older := read("view=summary&tail=1&before=" + strconv.FormatInt(page.Previous, 10))
		if len(older.Turns) != 1 || older.Turns[0].User != "first" || older.HasEarlier || older.Previous != 0 || !older.Turns[0].ReplyTruncated || len(older.Turns[0].Reply) >= 301 {
			t.Fatalf("older: %+v", older)
		}
		for _, query := range []string{"view=summary&include_replies=true", "view=summary&include_replies=true&tail=1&before=" + strconv.FormatInt(page.Previous, 10)} {
			full := read(query)
			if len(full.Events) != 0 || len(full.Turns) == 0 || full.Turns[0].ReplyTruncated || full.Turns[0].Reply != strings.Repeat("A", 301) {
				t.Fatalf("expected whole first reply without trace for %s: %+v", query, full.Turns)
			}
		}
		detail := read("view=turn&turn_key=" + older.Turns[0].Key)
		if detail.Turn == nil || detail.Turn.Key != older.Turns[0].Key || len(detail.Turn.Blocks) != 2 || len(detail.Turn.Blocks[1].Text) != 301 {
			t.Fatalf("detail: %+v", detail.Turn)
		}
		if both := read("view=summary"); len(both.Turns) != 2 || both.HasEarlier || both.Previous != 0 {
			t.Fatalf("whole conversation: %+v", both)
		}
	})
}

func TestSummaryHistoryGroupsLateEventsWithTheirOriginalTurn(t *testing.T) {
	storetest.EachWithCoordinator(t, func(t *testing.T, db store.Store, _ string) {
		f := newFixtureWithStore(t, db)
		row := store.Session{Ref: store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "interleaved"}}
		now := time.Now().UTC()
		ingest(t, f, row,
			store.Event{Offset: 1, Event: engine.Event{Time: now, Type: "user", TurnID: "turn_a", Text: "A"}},
			store.Event{Offset: 2, Event: engine.Event{Time: now, Type: "user", TurnID: "turn_b", Text: "B"}},
			store.Event{Offset: 3, Event: engine.Event{Time: now, Type: "assistant", TurnID: "turn_a", Text: "late answer"}},
		)
		path := "/v1/sessions/" + row.Ref.String() + "/events?view=summary&tail=1"
		var latest, previous store.Transcript
		resp := f.request(t, http.MethodGet, path, readToken, "")
		if err := json.Unmarshal(resp.Body.Bytes(), &latest); err != nil || len(latest.Turns) != 1 || latest.Turns[0].User != "B" || latest.Previous == 0 {
			t.Fatalf("latest: %s", resp.Body)
		}
		resp = f.request(t, http.MethodGet, path+"&before="+strconv.FormatInt(latest.Previous, 10), readToken, "")
		if err := json.Unmarshal(resp.Body.Bytes(), &previous); err != nil || len(previous.Turns) != 1 || previous.Turns[0].Reply != "late answer" || previous.HasEarlier {
			t.Fatalf("previous: %s", resp.Body)
		}
		if r := f.request(t, http.MethodGet, path+"&before=999999999", readToken, ""); r.Code != 409 {
			t.Fatalf("bad cursor: %d %s", r.Code, r.Body)
		}
	})
}

func TestOrderedSummaryBudgetPaginatesWithoutCuttingOrSkippingTurns(t *testing.T) {
	storetest.EachWithCoordinator(t, func(t *testing.T, db store.Store, _ string) {
		f := newFixtureWithStore(t, db)
		row := store.Session{Ref: store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "ordered-page"}}
		answer := strings.Repeat("内容", 90000) + "末段"
		var events []store.Event
		for _, prompt := range []string{"first", "second", "third"} {
			for _, e := range []engine.Event{{Type: "user", Text: prompt}, {Type: "assistant", Text: "progress"}, {Type: "thinking", Text: "secret"}, {Type: "assistant", Text: answer}} {
				e.TurnID = "turn_" + prompt
				e.Time = time.Now().UTC()
				events = append(events, store.Event{Offset: int64(len(events) + 1), Event: e})
			}
		}
		ingest(t, f, row, events...)
		before := int64(0)
		for i, prompt := range []string{"third", "second", "first"} {
			path := "/v1/sessions/" + row.Ref.String() + "/events?view=summary&ordered=true&include_replies=true"
			if before != 0 {
				path += "&before=" + strconv.FormatInt(before, 10)
			}
			response := f.request(t, http.MethodGet, path, readToken, "")
			var page store.Transcript
			if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &page) != nil || !page.Ordered || len(page.Turns) != 1 ||
				(i < 2) != page.HasEarlier || len(page.Events) != 0 || strings.Contains(response.Body.String(), "secret") {
				t.Fatalf("page %d: HTTP %d, turns=%d, hasEarlier=%t", i, response.Code, len(page.Turns), page.HasEarlier)
			}
			b := page.Turns[0].Blocks
			if len(b) != 4 || b[0].Text != prompt || b[1].Text != "progress" || b[2].Steps == nil || b[3].Text != answer {
				t.Fatalf("wrong blocks on page %d: %d", i, len(b))
			}
			before = page.Previous
		}
	})
}
