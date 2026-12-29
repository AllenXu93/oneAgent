//go:build darwin || linux

package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/store"
)

func TestMessageSearch(t *testing.T) {
	storetest.EachWithCoordinator(t, func(t *testing.T, db store.Store, _ string) {
		now := time.Now().UTC()
		add := func(machine, id string, messages ...engine.Event) {
			row := store.Session{Ref: store.Ref{Machine: machine, Engine: "codex", NativeID: id}, Updated: now, Title: "only metadata"}
			events := make([]store.Event, len(messages))
			for i, event := range messages {
				event.Time = now.Add(time.Duration(i) * time.Second)
				events[i] = store.Event{Offset: int64(i + 1), Event: event}
			}
			if err := db.WriteBatch(t.Context(), row, events); err != nil {
				t.Fatal(err)
			}
		}
		const term = "搜索%_A."
		hidden := "hidden " + term
		messages := []engine.Event{
			{Type: "user", Text: engine.WrapTaskContext("visible", hidden)},
			{Type: "tool", Text: hidden, Output: hidden}, {Type: "thinking", Text: hidden}, {Type: "assistant", Text: "搜索XXAx"},
		}
		for i := 0; i < 31; i++ {
			messages = append(messages, engine.Event{Type: "assistant", Text: "hello " + term})
		}
		messages = append(messages, engine.Event{Type: "user", Text: engine.WrapTaskContext(strings.Repeat("你", 200)+term+strings.Repeat("好", 400), "private")})
		// More than one page of raw matches must not hide actual results or
		// reveal a cursor to a user searching only for injected content.
		for i := 0; i < 36; i++ {
			messages = append(messages, engine.Event{Type: "user", Text: engine.WrapTaskContext("visible", hidden)})
		}
		add("allowed", "one", messages...)
		add("other", "two", engine.Event{Type: "user", Text: hidden})
		f := newFixtureWithStore(t, db, "allowed")
		const path = "/v1/messages/search"
		if rec := f.request(t, http.MethodPost, path, ingestToken, `{"q":"visible"}`); rec.Code != http.StatusForbidden {
			t.Fatalf("ingest token read search results: %d", rec.Code)
		}
		for body, status := range map[string]int{`{"q":"  "}`: 400, `{"q":"a","after":"-1"}`: 400, `{"q":"a","machine":"other"}`: 403} {
			if rec := f.request(t, http.MethodPost, path, readToken, body); rec.Code != status {
				t.Fatalf("%s: %d", body, rec.Code)
			}
		}
		after := ""
		seen := map[int64]bool{}
		for i, want := range []int{30, 2} {
			rec := f.request(t, http.MethodPost, path, readToken, `{"q":"搜索%_a.","after":"`+after+`"}`)
			var result struct {
				Hits []store.MessageMatch
				Next string `json:"next_cursor"`
			}
			if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(rec.Body.Bytes(), &result) != nil || len(result.Hits) != want || (result.Next == "") != (i == 1) {
				t.Fatalf("page %d: %d, %d hits, cursor %q, %.180s", i, rec.Code, len(result.Hits), result.Next, rec.Body.String())
			}
			for _, hit := range result.Hits {
				if seen[hit.ID] || hit.ID == 0 || hit.Session.Machine != "allowed" || hit.Match != term || strings.Contains(hit.Before, "hidden") || hit.Time.IsZero() {
					t.Fatalf("bad hit %+v", hit)
				}
				seen[hit.ID] = true
			}
			if first := result.Hits[0]; i == 0 && (first.Role != "user" || first.Before != "…"+strings.Repeat("你", 160) || first.After != strings.Repeat("好", 320)+"…") {
				t.Fatalf("excerpt: %+v", first)
			}
			if i == 0 {
				rec := f.request(t, http.MethodGet, "/v1/sessions/allowed:codex:one/events?view=chat&tail=8&before="+result.Next, readToken, "")
				if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "hello "+term) {
					t.Fatalf("preview: %d, %.180s", rec.Code, rec.Body.String())
				}
			}
			after = result.Next
		}
		for _, body := range []string{`{"q":"hidden"}`, `{"q":"only metadata"}`, `{"q":"搜索","engine":"claude"}`, `{"q":"private"}`} {
			rec := f.request(t, http.MethodPost, path, readToken, body)
			if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"hits":[]`) || !strings.Contains(rec.Body.String(), `"next_cursor":""`) {
				t.Fatalf("%s: %.180s", body, rec.Body.String())
			}
		}
	})
}
