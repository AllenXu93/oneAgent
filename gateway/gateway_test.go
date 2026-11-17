//go:build darwin || linux

package gateway

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/store"
)

const (
	readToken    = "read-secret"
	controlToken = "control-secret"
	ingestToken  = "ingest-secret"
)

type dispatched struct {
	machine string
	command store.Command
}

type fixture struct {
	gateway  *Gateway
	commands []dispatched
}

func newFixture(t *testing.T, allow ...string) *fixture {
	t.Helper()
	db := memstore.New()
	now := time.Now().UTC()
	rows := []store.Session{
		{Ref: store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "managed"}, CWD: "/repo", WorkspaceID: "git:example.com/oneagent", ManagedID: "m1", Status: store.StatusInProgress, Updated: now},
		{Ref: store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "native"}, CWD: "/repo", WorkspaceID: "name:other", Status: store.StatusCompleted, Updated: now.Add(-time.Minute)},
	}
	for _, row := range rows {
		events := []store.Event{{Offset: 0, Index: 0, Event: engine.Event{
			Type: engine.TypeUser, Text: "hello " + row.Engine, Time: now,
		}}}
		if err := db.WriteBatch(context.Background(), row, events); err != nil {
			t.Fatal(err)
		}
	}
	f := &fixture{}
	gw, err := New(Options{
		Store: db,
		Mode:  ModeTailnet,
		Tokens: map[string]Token{
			"read":    {Secret: readToken},
			"control": {Secret: controlToken, Control: true},
			"ingest":  {Secret: ingestToken, Ingest: true, Machine: "gpu-1"},
		},
		AllowMachines: allow,
		Dispatch: func(_ context.Context, machine string, command store.Command) (string, error) {
			f.commands = append(f.commands, dispatched{machine: machine, command: command})
			return `{"mode":"started"}`, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.gateway = gw
	return f
}

func (f *fixture) request(t *testing.T, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	f.gateway.ServeHTTP(rec, req)
	return rec
}

func TestListNeedsAReadToken(t *testing.T) {
	f := newFixture(t)
	if rec := f.request(t, http.MethodGet, "/v1/sessions", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without a token: got %d, want 401", rec.Code)
	}
	rec := f.request(t, http.MethodGet, "/v1/sessions", readToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("with a read token: got %d, want 200: %s", rec.Code, rec.Body)
	}
	var body struct {
		Sessions []store.Session `json:"sessions"`
		Total    int             `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Sessions) != 2 || body.Total != 2 {
		t.Fatalf("got %d sessions (total %d), want 2", len(body.Sessions), body.Total)
	}
}

// The desktop refreshes a multi-megabyte session list every few seconds; a
// client that asks for gzip must get a compressed body.
func TestListIsGzippedWhenAccepted(t *testing.T) {
	f := newFixture(t)
	req := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)
	req.Header.Set("Authorization", "Bearer "+readToken)
	req.Header.Set("Accept-Encoding", "br, gzip")
	rec := httptest.NewRecorder()
	f.gateway.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("content encoding = %q, want gzip", got)
	}
	if got := rec.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Fatalf("vary = %q", got)
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Sessions []store.Session `json:"sessions"`
	}
	if err := json.NewDecoder(zr).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Sessions) != 2 {
		t.Fatalf("got %d sessions, want 2", len(body.Sessions))
	}
}

func TestListFiltersByWorkspaceID(t *testing.T) {
	f := newFixture(t)
	rec := f.request(t, http.MethodGet, "/v1/sessions?workspace_id=git:example.com/oneagent", readToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", rec.Code, rec.Body)
	}
	var body struct {
		Sessions []store.Session `json:"sessions"`
		Total    int             `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Sessions) != 1 || body.Total != 1 {
		t.Fatalf("got %d sessions (total %d), want 1", len(body.Sessions), body.Total)
	}
	if body.Sessions[0].NativeID != "managed" {
		t.Fatalf("got session %q, want managed", body.Sessions[0].NativeID)
	}
}

func TestReadTokenCannotSend(t *testing.T) {
	f := newFixture(t)
	rec := f.request(t, http.MethodPost, "/v1/sessions/gpu-1:claude:managed/messages", readToken, `{"text":"next"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", rec.Code)
	}
	if len(f.commands) != 0 {
		t.Fatalf("dispatched %d commands, want 0", len(f.commands))
	}
}

func TestEncodedRefIsAccepted(t *testing.T) {
	f := newFixture(t)
	rec := f.request(t, http.MethodGet, "/v1/sessions/gpu-1%3Aclaude%3Amanaged", readToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("encoded ref = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestSendUsesTheManagedID(t *testing.T) {
	f := newFixture(t)
	rec := f.request(t, http.MethodPost, "/v1/sessions/gpu-1:claude:managed/messages", controlToken, `{"text":"next"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("got %d, want 202: %s", rec.Code, rec.Body)
	}
	if len(f.commands) != 1 {
		t.Fatalf("dispatched %d commands, want 1", len(f.commands))
	}
	got := f.commands[0]
	if got.machine != "gpu-1" || got.command.Kind != "send" || got.command.ID != "m1" || got.command.Text != "next" {
		t.Fatalf("unexpected command: %+v", got)
	}
}

func TestSendAdoptsACollectedSession(t *testing.T) {
	f := newFixture(t)
	rec := f.request(t, http.MethodPost, "/v1/sessions/gpu-1:codex:native/messages", controlToken, `{"text":"continue"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("got %d, want 202: %s", rec.Code, rec.Body)
	}
	got := f.commands[0].command
	if got.Kind != "run" || got.Engine != "codex" || got.Resume != "native" || got.CWD != "/repo" || got.Prompt != "continue" {
		t.Fatalf("unexpected command: %+v", got)
	}
}

// The desktop controls a managed session through the same routes the phone
// uses, so steer and remove queue operations need a route too.
func TestManagedControlsDispatchTheirCommand(t *testing.T) {
	cases := []struct {
		path   string
		kind   string
		body   string
		turnID string
	}{
		{"/v1/sessions/gpu-1:claude:managed/steer", "steer", `{"turn_id":"t1"}`, "t1"},
		{"/v1/sessions/gpu-1:claude:managed/remove", "remove", `{"turn_id":"t1"}`, "t1"},
		{"/v1/sessions/gpu-1:claude:managed/cancel", "cancel", `{"turn_id":"t1"}`, "t1"},
		{"/v1/sessions/gpu-1:claude:managed/stop", "stop", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			f := newFixture(t)
			rec := f.request(t, http.MethodPost, tc.path, controlToken, tc.body)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("got %d, want 202: %s", rec.Code, rec.Body)
			}
			if len(f.commands) != 1 {
				t.Fatalf("dispatched %d commands, want 1", len(f.commands))
			}
			got := f.commands[0].command
			if got.Kind != tc.kind || got.ID != "m1" || got.TurnID != tc.turnID {
				t.Fatalf("unexpected command: %+v", got)
			}
		})
	}
}

// A caller that knows the managed ID (as the desktop does) can name it on the
// command, so a stale row does not redirect the operation.
func TestManagedControlsAcceptTheManagedID(t *testing.T) {
	f := newFixture(t)
	rec := f.request(t, http.MethodPost, "/v1/sessions/gpu-1:claude:managed/cancel", controlToken,
		`{"turn_id":"t1","managed_id":"m9"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("got %d, want 202: %s", rec.Code, rec.Body)
	}
	if got := f.commands[0].command; got.ID != "m9" {
		t.Fatalf("command = %+v, want managed id m9", got)
	}
}

func TestArchiveKeepsTheManagedID(t *testing.T) {
	f := newFixture(t)
	rec := f.request(t, http.MethodPost, "/v1/sessions/gpu-1:claude:managed/archive", controlToken, `{"archived":true}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("got %d, want 202: %s", rec.Code, rec.Body)
	}
	got := f.commands[0].command
	if got.Kind != "archive" || got.ID != "m1" || !got.Archived {
		t.Fatalf("unexpected command: %+v", got)
	}
}

// all=true asks for the complete transcript; the default stays a small page
// for the phone.
func TestEventsAllSkipsTheDefaultTail(t *testing.T) {
	db := memstore.New()
	now := time.Now().UTC()
	ref := store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "long"}
	events := make([]store.Event, 250)
	for i := range events {
		events[i] = store.Event{Offset: int64(i), Index: 0, Event: engine.Event{
			Time: now, Type: engine.TypeUser, Text: "hello",
		}}
	}
	if err := db.WriteBatch(context.Background(), store.Session{Ref: ref, CWD: "/repo", Status: store.StatusCompleted, Updated: now}, events); err != nil {
		t.Fatal(err)
	}
	gw, err := New(Options{
		Store: db, Mode: ModeTailnet,
		Tokens: map[string]Token{"control": {Secret: controlToken, Control: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	read := func(query string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/sessions/"+ref.String()+"/events"+query, nil)
		req.Header.Set("Authorization", "Bearer "+controlToken)
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: got %d: %s", query, rec.Code, rec.Body)
		}
		var transcript store.Transcript
		if err := json.Unmarshal(rec.Body.Bytes(), &transcript); err != nil {
			t.Fatal(err)
		}
		return len(transcript.Events)
	}
	if got := read("?view=raw"); got != 200 {
		t.Fatalf("default page = %d events, want 200", got)
	}
	if got := read("?view=raw&all=true"); got != 250 {
		t.Fatalf("all = %d events, want 250", got)
	}
}

func TestEventsUseTheRequestedView(t *testing.T) {
	f := newFixture(t)
	rec := f.request(t, http.MethodGet, "/v1/sessions/gpu-1:claude:managed/events?view=chat", readToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", rec.Code, rec.Body)
	}
	var transcript store.Transcript
	if err := json.Unmarshal(rec.Body.Bytes(), &transcript); err != nil {
		t.Fatal(err)
	}
	if len(transcript.Events) != 1 || transcript.Events[0].Text != "hello claude" {
		t.Fatalf("unexpected events: %+v", transcript.Events)
	}
	if rec := f.request(t, http.MethodGet, "/v1/sessions/gpu-1:claude:managed/events?view=nope", readToken, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad view: got %d, want 400", rec.Code)
	}
}

func TestAllowMachinesLimitsReads(t *testing.T) {
	f := newFixture(t, "other")
	if rec := f.request(t, http.MethodGet, "/v1/sessions/gpu-1:claude:managed", readToken, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", rec.Code)
	}
	rec := f.request(t, http.MethodGet, "/v1/sessions", readToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", rec.Code, rec.Body)
	}
	var body struct {
		Sessions []store.Session `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Sessions) != 0 {
		t.Fatalf("got %d sessions, want 0", len(body.Sessions))
	}
}

func TestCreateDispatchesARun(t *testing.T) {
	f := newFixture(t)
	rec := f.request(t, http.MethodPost, "/v1/sessions", controlToken,
		`{"machine":"gpu-1","engine":"claude","cwd":"/repo","prompt":"fix the tests"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("got %d, want 202: %s", rec.Code, rec.Body)
	}
	got := f.commands[0].command
	if got.Kind != "run" || got.Engine != "claude" || got.CWD != "/repo" || got.Prompt != "fix the tests" {
		t.Fatalf("unexpected command: %+v", got)
	}
}

func TestHealthNeedsNoToken(t *testing.T) {
	f := newFixture(t)
	rec := f.request(t, http.MethodGet, "/healthz", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rec.Code)
	}
	var body struct {
		OK   bool   `json:"ok"`
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.OK || body.Mode != string(ModeTailnet) {
		t.Fatalf("unexpected health: %+v", body)
	}
}
