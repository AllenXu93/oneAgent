//go:build darwin || linux

package gateway

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	if err := db.Heartbeat(context.Background(), "gpu-1"); err != nil {
		t.Fatal(err)
	}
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
	return newFixtureWithStore(t, db, allow...)
}

// newFixtureWithStore is newFixture for a store that adds an optional report,
// such as the usage query the in-memory store does not implement.
func newFixtureWithStore(t *testing.T, db store.Store, allow ...string) *fixture {
	t.Helper()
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

func TestRenameRoutesToTheOwningMachine(t *testing.T) {
	f := newFixture(t)
	const path = "/v1/sessions/gpu-1:codex:native/rename"
	if rec := f.request(t, http.MethodPost, path, readToken, `{"title":"shared"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("read-only rename = %d", rec.Code)
	}
	if rec := f.request(t, http.MethodPost, path, controlToken, `{"title":" shared "}`); rec.Code != http.StatusAccepted {
		t.Fatalf("rename = %d: %s", rec.Code, rec.Body)
	}
	if len(f.commands) != 1 || f.commands[0].machine != "gpu-1" ||
		f.commands[0].command.Kind != "rename" || f.commands[0].command.NativeID != "native" ||
		f.commands[0].command.Name != "shared" {
		t.Fatalf("commands = %+v", f.commands)
	}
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

func TestSearchSessionsPagesThroughHistoryOnAllowedMachines(t *testing.T) {
	db := memstore.New()
	now := time.Now().UTC()
	for _, row := range []store.Session{
		{Ref: store.Ref{Machine: "other", Engine: "codex", NativeID: "unlisted"}, Title: "needle", Updated: now},
		{Ref: store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "newest"}, Title: "needle", Updated: now},
		{Ref: store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "needle-tied"}, Updated: now},
		{Ref: store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "old"}, CWD: "/work/NEEDLE", Updated: now.AddDate(0, 0, -20)},
		{Ref: store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "archived"}, Title: "needle", Archived: true, Updated: now},
	} {
		if err := db.WriteBatch(t.Context(), row, nil); err != nil {
			t.Fatal(err)
		}
	}
	f := newFixtureWithStore(t, db, "gpu-1")
	after := ""
	for _, want := range []string{"needle-tied", "newest", "old"} {
		reply := f.request(t, http.MethodGet, "/v1/sessions/search?q=needle&limit=1&after="+url.QueryEscape(after), readToken, "")
		var page struct {
			Sessions []store.Session `json:"sessions"`
			Next     string          `json:"next_cursor"`
			Total    int             `json:"total"`
		}
		if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &page) != nil ||
			page.Total != 3 || len(page.Sessions) != 1 || page.Sessions[0].NativeID != want {
			t.Fatalf("page for %s: %d %s", want, reply.Code, reply.Body)
		}
		after = page.Next
	}
	if after != "" {
		t.Fatal("last page still has a cursor")
	}
	if reply := f.request(t, http.MethodGet, "/v1/sessions/search?q=needle&after=invalid", readToken, ""); reply.Code != http.StatusBadRequest {
		t.Fatalf("invalid cursor returned %d", reply.Code)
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
	if got.Kind != "run" || got.Engine != "codex" || got.Resume != "native" || got.CWD != "/repo" || got.Prompt != "continue" || !got.Force {
		t.Fatalf("unexpected command: %+v", got)
	}
}

func TestQueueReadsTheOwningDaemon(t *testing.T) {
	f := newFixture(t)
	const path = "/v1/sessions/gpu-1:claude:managed/queue"
	f.gateway.dispatch = func(_ context.Context, machine string, command store.Command) (string, error) {
		f.commands = append(f.commands, dispatched{machine: machine, command: command})
		return `[{"turn_id":"A","text":"first","steerable":true},{"turn_id":"B","text":"second","steerable":false}]`, nil
	}
	rec := f.request(t, http.MethodGet, path, readToken, "")
	if rec.Code != http.StatusForbidden || len(f.commands) != 0 {
		t.Fatalf("read token may not read the queue: %d", rec.Code)
	}
	rec = f.request(t, http.MethodGet, path, controlToken, "")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || len(f.commands) != 1 {
		t.Fatalf("queue response: %d %s", rec.Code, rec.Body)
	}
	got := f.commands[0]
	if got.machine != "gpu-1" || got.command.ID != "m1" || got.command.Kind != "queue" {
		t.Fatalf("queue command: %+v", got)
	}
	var body struct{ Result []store.QueuedMessage }
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Result) != 2 ||
		body.Result[0].TurnID != "A" || body.Result[1].TurnID != "B" {
		t.Fatalf("queue response: %+v %v", body, err)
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

// A reader that joins pages asks for the stored events; canonicalizing one
// page alone would number its turns from one.
func TestEventsSkipCanonicalForPageReaders(t *testing.T) {
	db := memstore.New()
	now := time.Now().UTC()
	ref := store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "paged"}
	events := []store.Event{
		{Offset: 1, Event: engine.Event{Time: now, Type: engine.TypeUser, Text: "u1"}},
		{Offset: 2, Event: engine.Event{Time: now.Add(time.Second), Type: engine.TypeUser, Text: "u2"}},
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
	read := func(query string) store.Transcript {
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
		return transcript
	}
	if got := read("?view=raw&all=true"); len(got.Events) != 2 || got.Events[1].Turn != 2 || got.Events[1].TurnID == "" {
		t.Fatalf("canonical page = %+v", got.Events)
	}
	if got := read("?view=raw&after=1&skip_canonical=true"); len(got.Events) != 1 ||
		got.Events[0].Turn != 0 || got.Events[0].TurnOrder != 2 || got.Events[0].Position != 2 ||
		got.Events[0].TurnID != "history_"+store.NativeMessageIdentity(ref, 2, 0) {
		t.Fatalf("raw transcript lost its backend turn identity: %+v", got.Events)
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

// A machine's heartbeat is how the phone learns which computers exist.
func TestMachinesListHeartbeats(t *testing.T) {
	rec := newFixture(t).request(t, http.MethodGet, "/v1/machines", readToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", rec.Code, rec.Body)
	}
	var body []store.MachineStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 1 || body[0].Machine != "gpu-1" || !body[0].Online {
		t.Fatalf("unexpected machines: %+v", body)
	}

	// A token limited to another machine must not learn about this one.
	rec = newFixture(t, "other").request(t, http.MethodGet, "/v1/machines", readToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("restricted: got %d, want 200: %s", rec.Code, rec.Body)
	}
	body = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 0 {
		t.Fatalf("restricted token saw %+v", body)
	}
}

// usageStore adds the optional usage report the in-memory store lacks.
type usageStore struct {
	*memstore.Store
	opts store.UsageOptions
}

func (s *usageStore) Usage(_ context.Context, opts store.UsageOptions) ([]store.UsageRow, error) {
	s.opts = opts
	return []store.UsageRow{
		{Machine: "gpu-1", Engine: "claude", Model: "opus", Calls: 1},
		{Machine: "other", Engine: "codex", Model: "gpt", Calls: 2},
	}, nil
}

func TestUsageFiltersToAllowedMachines(t *testing.T) {
	db := &usageStore{Store: memstore.New()}
	f := newFixtureWithStore(t, db, "gpu-1")
	rec := f.request(t, http.MethodGet, "/v1/usage?from=2026-11-01&to=2026-11-17&engine=claude", readToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", rec.Code, rec.Body)
	}
	var body []store.UsageRow
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 1 || body[0].Machine != "gpu-1" {
		t.Fatalf("unexpected usage: %+v", body)
	}
	if db.opts.Engine != "claude" {
		t.Fatalf("engine = %q, want claude", db.opts.Engine)
	}
	from, _ := time.ParseInLocation("2006-01-02", "2026-11-01", time.Local)
	if !db.opts.From.Equal(from) {
		t.Fatalf("from = %v, want %v", db.opts.From, from)
	}

	if rec := f.request(t, http.MethodGet, "/v1/usage?machine=other", readToken, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("other machine: got %d, want 403", rec.Code)
	}
	if rec := f.request(t, http.MethodGet, "/v1/usage?from=nope", readToken, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad from: got %d, want 400", rec.Code)
	}
}

func TestInteractiveCreateRequiresControlAndUpdatedDaemon(t *testing.T) {
	f := newFixture(t)
	const path = "/v1/sessions/interactive"
	const body = `{"machine":"gpu-1","engine":"claude","cwd":"/repo","prompt":"test"}`
	if rec := f.request(t, http.MethodPost, path, readToken, body); rec.Code != http.StatusForbidden || len(f.commands) != 0 {
		t.Fatal(rec.Code)
	}
	if rec := f.request(t, http.MethodPost, path, controlToken, body); rec.Code != http.StatusAccepted || len(f.commands) != 1 {
		t.Fatal(rec.Code)
	}
	cmd := f.commands[0].command
	if !cmd.Interactive || cmd.RequiredVersion() != 16 {
		t.Fatal(cmd)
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

// Only an explicit copy can use this route. A missing field must never turn
// the request into a plain resume against the original conversation.
func TestCopyRouteRejectsPlainResumeAndRequiresNewDaemon(t *testing.T) {
	f := newFixture(t)
	const path = "/v1/sessions/copy-history"
	rec := f.request(t, http.MethodPost, path, controlToken,
		`{"machine":"gpu-1","engine":"agy","cwd":"/repo","resume":"source","prompt":"next"}`)
	if rec.Code != http.StatusBadRequest || len(f.commands) != 0 {
		t.Fatalf("plain resume dispatched: %d %+v", rec.Code, f.commands)
	}
	rec = f.request(t, http.MethodPost, path, controlToken,
		`{"machine":"gpu-1","engine":"agy","cwd":"/repo","resume":"source","fork":true,"fork_at":"agy-copy:msg_selected","prompt":"next"}`)
	if rec.Code != http.StatusAccepted || len(f.commands) != 1 || f.commands[0].command.RequiredVersion() != 9 {
		t.Fatalf("copy protocol: %d %+v", rec.Code, f.commands)
	}
}

func TestExplicitForkRoutePreservesBoundary(t *testing.T) {
	f := newFixture(t)
	const base = `{"machine":"gpu-1","engine":"agy","cwd":"/repo","resume":"source","prompt":"next"`
	for _, suffix := range []string{`}`, `,"target":{"kind":"end","id":"unexpected"}}`, `,"target":{"kind":"after"}}`, `,"fork":true,"target":{"kind":"after","id":"reply"}}`} {
		r := f.request(t, http.MethodPost, "/v1/sessions/fork", controlToken, base+suffix)
		if r.Code != http.StatusBadRequest || len(f.commands) != 0 {
			t.Fatalf("dispatched invalid target: %s %d", suffix, r.Code)
		}
	}
	const body = base + `,"target":{"kind":"after","id":"reply"}}`
	r := f.request(t, http.MethodPost, "/v1/sessions", controlToken, body)
	if r.Code != http.StatusBadRequest || len(f.commands) != 0 {
		t.Fatal("ordinary run accepted fork target")
	}
	r = f.request(t, http.MethodPost, "/v1/sessions/fork", controlToken, body)
	if r.Code != http.StatusAccepted || len(f.commands) != 1 {
		t.Fatalf("explicit fork: %d %s", r.Code, r.Body)
	}
	cmd := f.commands[0].command
	if cmd.Kind != "fork" || cmd.RequiredVersion() != 10 || cmd.ForkTarget.ID != "reply" {
		t.Fatalf("bad fork: %+v", cmd)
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

// Workspaces are read with a read token; merging them changes what every client
// sees, so it needs a control token. Two workspaces with different git addresses
// cannot be merged; directory workspaces can.
func TestWorkspaceGroupRoutesSplitReadAndControl(t *testing.T) {
	ctx := context.Background()
	db := memstore.New()
	for _, key := range []string{"name:a", "name:b", "git:example.com/oneagent"} {
		if err := db.WriteMachine(ctx, "gpu-1", store.MachineInfo{Workspaces: []store.WorkspaceRef{
			{Key: key, Name: key, Path: "/tmp/" + key},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	f := newFixtureWithStore(t, db)
	if rec := f.request(t, http.MethodGet, "/v1/workspaces", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: got %d, want 401", rec.Code)
	}
	rec := f.request(t, http.MethodGet, "/v1/workspaces", readToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read: got %d, want 200", rec.Code)
	}
	var groups []store.WorkspaceGroup
	if err := json.Unmarshal(rec.Body.Bytes(), &groups); err != nil || len(groups) != 3 {
		t.Fatalf("groups = %+v, %v", groups, err)
	}

	a, b, repo := store.WorkspaceIDFor("name:a"), store.WorkspaceIDFor("name:b"), store.WorkspaceIDFor("git:example.com/oneagent")
	body := func(ids ...string) string {
		raw, _ := json.Marshal(map[string]any{"ids": ids})
		return string(raw)
	}
	if rec = f.request(t, http.MethodPost, "/v1/workspaces/merge", readToken, body(a, b)); rec.Code != http.StatusForbidden {
		t.Fatalf("read token merge: got %d, want 403", rec.Code)
	}
	if rec = f.request(t, http.MethodPost, "/v1/workspaces/merge", controlToken, body(a, repo)); rec.Code != http.StatusBadRequest {
		t.Fatalf("different repositories: got %d, want 400 (body %s)", rec.Code, rec.Body)
	}
	if rec = f.request(t, http.MethodPost, "/v1/workspaces/merge", controlToken, body(a, b)); rec.Code != http.StatusOK {
		t.Fatalf("merge: got %d, want 200 (body %s)", rec.Code, rec.Body)
	}
	var merged store.WorkspaceGroup
	if err := json.Unmarshal(rec.Body.Bytes(), &merged); err != nil || merged.ID != a || len(merged.Members) != 2 {
		t.Fatalf("merged = %+v, %v", merged, err)
	}
	// One ID with a name names that workspace; this is how the desktop's 新建
	// makes a single-machine workspace the head of a multi-machine one.
	named, _ := json.Marshal(map[string]any{"ids": []string{repo}, "name": "oneAgent shared"})
	if rec = f.request(t, http.MethodPost, "/v1/workspaces/merge", controlToken, string(named)); rec.Code != http.StatusOK {
		t.Fatalf("name one workspace: got %d, want 200 (body %s)", rec.Code, rec.Body)
	}
	var renamed store.WorkspaceGroup
	if err := json.Unmarshal(rec.Body.Bytes(), &renamed); err != nil || renamed.ID != repo || renamed.Name != "oneAgent shared" {
		t.Fatalf("renamed = %+v, %v", renamed, err)
	}
}

// A machine's registry can only be written by its own daemon, so a directory
// change is dispatched to that machine instead of written to the store.
func TestWorkspaceCreationDispatchRequiresControl(t *testing.T) {
	f := newFixture(t)
	const body = `{"machine":"gpu-1","name":"project","paths":["/repo/project"],"create_missing":true}`
	if rec := f.request(t, http.MethodPost, "/v1/workspaces/create", readToken, body); rec.Code != http.StatusForbidden {
		t.Fatalf("read token: got %d, want 403", rec.Code)
	}
	rec := f.request(t, http.MethodPost, "/v1/workspaces/create", controlToken, body)
	if rec.Code != http.StatusAccepted || len(f.commands) != 1 {
		t.Fatalf("expected one command, status=202: %d %s", rec.Code, rec.Body)
	}
	got := f.commands[0]
	if got.machine != "gpu-1" || got.command.Kind != "workspace_create" || !got.command.CreateMissing || got.command.RequiredVersion() != 12 {
		t.Fatalf("unexpected command: %+v", got)
	}
}

func TestWorkspaceDirectoriesDispatchToTheOwningMachine(t *testing.T) {
	f := newFixture(t)
	const body = `{"machine":"gpu-1","name":"oneAgent","paths":["/repo/oneAgent","/repo/docs"]}`
	if rec := f.request(t, http.MethodPost, "/v1/workspaces/directories", readToken, body); rec.Code != http.StatusForbidden {
		t.Fatalf("read token: got %d, want 403", rec.Code)
	}
	rec := f.request(t, http.MethodPost, "/v1/workspaces/directories", controlToken, body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("got %d, want 202: %s", rec.Code, rec.Body)
	}
	if len(f.commands) != 1 {
		t.Fatalf("dispatched %d commands, want 1", len(f.commands))
	}
	got := f.commands[0]
	if got.machine != "gpu-1" || got.command.Kind != "workspace_dirs" || got.command.Name != "oneAgent" ||
		len(got.command.Paths) != 2 || got.command.Paths[0] != "/repo/oneAgent" || got.command.Paths[1] != "/repo/docs" {
		t.Fatalf("unexpected command: %+v", got)
	}
	if rec = f.request(t, http.MethodPost, "/v1/workspaces/directories", controlToken,
		`{"machine":"gpu-1","name":"oneAgent","paths":[]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty paths: got %d, want 400", rec.Code)
	}
}

func TestNewRejectsExampleCredential(t *testing.T) {
	_, err := New(Options{Store: memstore.New(), Tokens: map[string]Token{"phone": {Secret: "change-me", Control: true}}})
	if err == nil || strings.Contains(err.Error(), "change-me") {
		t.Fatal("gateway must reject a sample secret without echoing it")
	}
}
