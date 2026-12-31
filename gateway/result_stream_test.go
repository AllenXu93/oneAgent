//go:build darwin || linux

package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnreview"
	"github.com/AllenXu93/oneAgent/store"
)

func TestStreamResultUpdatesAfterTranscriptIsSettled(t *testing.T) {
	f := newFixture(t)
	server := httptest.NewServer(f.gateway)
	defer server.Close()
	ref := store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "managed"}
	turn := "turn_result_stream_123"
	now := time.Now().UTC().Add(time.Second)
	ingest(t, f, store.Session{Ref: ref, CWD: "/repo", Updated: now},
		store.Event{Offset: 20, Event: engine.Event{Type: engine.TypeAssistant, TurnID: turn, Turn: 1, Time: now, Text: "done"}})
	ws := dialStream(t, server, readToken)
	sendStream(t, ws, streamRequest{Op: "watch", Session: ref.String(), View: "full"})
	first := readStream(t, ws)
	if first.Type != streamproto.TypeTranscript || first.Events[len(first.Events)-1].TurnID != turn {
		t.Fatalf("initial watch: %+v", first)
	}
	exchange := func(status string, artifacts []turnresult.Asset) {
		t.Helper()
		payload, err := json.Marshal(resultSummaryUpload{Ref: ref, Turn: turn, Result: turnresult.Reply{
			Review: turnreview.Reply{Summary: turnreview.Summary{Status: status}}, Artifacts: artifacts,
		}})
		if err != nil {
			t.Fatal(err)
		}
		post := f.request(t, http.MethodPost, "/v1/ingest/turn-results", ingestToken, string(payload))
		if post.Code != http.StatusOK {
			t.Fatalf("summary ingest: %d %s", post.Code, post.Body)
		}
		got := readStream(t, ws)
		if got.Type != streamproto.TypeTurnResults || got.Session != ref.String() || len(got.Results) != 1 ||
			got.Results[0].TurnID != turn || got.Results[0].Result.Review.Summary.Status != status ||
			len(got.Results[0].Result.Artifacts) != len(artifacts) || got.Next != 0 || len(got.Events) != 0 {
			t.Fatalf("summary push: %+v", got)
		}
	}
	exchange("ready", []turnresult.Asset{{ID: "file_published_ex", Name: "report", Status: "ready"}})
	exchange("ready", nil)
}

func TestStreamResultCanWatchNotificationTurnOutsideWindow(t *testing.T) {
	f := newFixture(t)
	server := httptest.NewServer(f.gateway)
	defer server.Close()
	const refKey = "gpu-1:claude:managed"
	ref, err := store.ParseRef(refKey)
	if err != nil {
		t.Fatal(err)
	}
	const turn = "turn_old_notification"
	payload, err := json.Marshal(resultSummaryUpload{Ref: ref, Turn: turn, Result: turnresult.Reply{
		Review: turnreview.Reply{Summary: turnreview.Summary{Status: turnreview.StatusEmpty}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	rec := f.request(t, http.MethodPost, "/v1/ingest/turn-results", ingestToken, string(payload))
	if rec.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	ws := dialStream(t, server, readToken)
	sendStream(t, ws, streamRequest{Op: "watch", Session: refKey, View: "full", Tail: 1, TurnID: turn})
	first := readStream(t, ws)
	if first.Type != streamproto.TypeTranscript || len(first.Events) != 1 || first.Events[0].TurnID == turn {
		t.Fatalf("notification did not expand transcript window: %+v", first)
	}
	next := readStream(t, ws)
	if next.Type != streamproto.TypeTurnResults || len(next.Results) != 1 || next.Results[0].TurnID != turn {
		t.Fatalf("notification result: %+v", next)
	}
}

func TestStreamIncludesOlderResultsInExpandedWindow(t *testing.T) {
	f := newFixture(t)
	server := httptest.NewServer(f.gateway)
	defer server.Close()
	ref := store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "managed"}
	now := time.Now().UTC()
	var events []store.Event
	for i := 1; i <= 80; i++ {
		events = append(events, store.Event{Offset: int64(i + 1), Event: engine.Event{
			Type: engine.TypeAssistant, Time: now.Add(time.Duration(i) * time.Millisecond),
			TurnID: fmt.Sprintf("turn_history_%08d", i), Turn: i, Text: "done",
		}})
	}
	ingest(t, f, store.Session{Ref: ref, CWD: "/repo", Updated: now}, events...)
	oldest := events[0].Event.TurnID
	db := f.gateway.store.(store.TurnResultStore)
	if err := db.PutTurnSummary(t.Context(), ref, oldest, turnresult.Reply{
		Artifacts: []turnresult.Asset{{ID: "file_history_12345", Name: "old report", Status: "ready"}},
	}); err != nil {
		t.Fatal(err)
	}
	ws := dialStream(t, server, readToken)
	sendStream(t, ws, streamRequest{Op: "watch", Session: ref.String(), View: "full", Tail: 100})
	if got := readStream(t, ws); got.Type != streamproto.TypeTranscript || len(got.Events) < len(events) {
		t.Fatalf("initial transcript: %s, %d events", got.Type, len(got.Events))
	}
	if got := readStream(t, ws); got.Type != streamproto.TypeTurnResults || len(got.Results) != 1 || got.Results[0].TurnID != oldest {
		t.Fatalf("old result did not arrive: %+v", got)
	}
}
