//go:build darwin || linux

package gateway

import (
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
		{Ref: store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "managed"}, CWD: "/repo", ManagedID: "m1", Status: store.StatusInProgress, Updated: now},
		{Ref: store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "native"}, CWD: "/repo", Status: store.StatusCompleted, Updated: now.Add(-time.Minute)},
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
