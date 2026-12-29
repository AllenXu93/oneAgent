package httpsink

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

type recorded struct {
	path string
	auth string
	body []byte
}

func newServer(t *testing.T, respond func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, func() []recorded) {
	t.Helper()
	var (
		mu   sync.Mutex
		seen []recorded
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, recorded{path: r.URL.Path, auth: r.Header.Get("Authorization"), body: body})
		mu.Unlock()
		respond(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []recorded {
		mu.Lock()
		defer mu.Unlock()
		return append([]recorded(nil), seen...)
	}
}

func ok(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/ingest/commands/claim" {
		_, _ = w.Write([]byte(`{"id":7,"payload":{"kind":"run","engine":"claude"}}`))
		return
	}
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func TestSinkPostsEachCall(t *testing.T) {
	srv, seen := newServer(t, ok)
	sink, err := Open(Options{URL: srv.URL, Token: "secret", Machine: "mac"})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	ctx := context.Background()
	if err = sink.Heartbeat(ctx, "mac"); err != nil {
		t.Fatal(err)
	}
	row := store.Session{
		Ref: store.Ref{Machine: "mac", Engine: "claude", NativeID: "n1"}, CWD: "/repo",
		Status: store.StatusCompleted, Updated: time.Now().UTC(), ParentThreadID: "parent", AgentPath: "/root/worker",
		ProjectID: "native-project", ProjectName: "原生项目", ProjectPath: "/native/project",
	}
	event := store.Event{Offset: 10, Index: 2, Event: engine.Event{Type: engine.TypeUser, Text: "hello"}}
	if err = sink.WriteBatch(ctx, row, []store.Event{event}); err != nil {
		t.Fatal(err)
	}
	if err = sink.DeleteSession(ctx, row.Ref); err != nil {
		t.Fatal(err)
	}
	if err = sink.WriteMachine(ctx, "mac", store.MachineInfo{}); err != nil {
		t.Fatal(err)
	}
	id, payload, err := sink.Claim(ctx, "mac")
	if err != nil {
		t.Fatal(err)
	}
	if id != 7 || !strings.Contains(string(payload), `"kind":"run"`) {
		t.Fatalf("claim = %d %s", id, payload)
	}
	if err = sink.Finish(ctx, 7, `{"ok":true}`, ""); err != nil {
		t.Fatal(err)
	}

	got := seen()
	wantPaths := []string{
		"/v1/ingest/heartbeat", "/v1/ingest/sessions", "/v1/ingest/sessions/delete",
		"/v1/ingest/machine", "/v1/ingest/commands/claim", "/v1/ingest/commands/7/finish",
	}
	if len(got) != len(wantPaths) {
		t.Fatalf("requests = %d, want %d", len(got), len(wantPaths))
	}
	for i, path := range wantPaths {
		if got[i].path != path {
			t.Errorf("request %d path = %q, want %q", i, got[i].path, path)
		}
		if got[i].auth != "Bearer secret" {
			t.Errorf("request %d auth = %q", i, got[i].auth)
		}
	}

	var batch struct {
		Session store.Session `json:"session"`
		Events  []store.Event `json:"events"`
	}
	if err = json.Unmarshal(got[1].body, &batch); err != nil {
		t.Fatal(err)
	}
	if batch.Session.NativeID != "n1" || batch.Session.ParentThreadID != "parent" || batch.Session.AgentPath != "/root/worker" || batch.Session.ProjectID != "native-project" || batch.Session.ProjectName != "原生项目" || batch.Session.ProjectPath != "/native/project" || batch.Session.CWD != "/repo" || len(batch.Events) != 1 || batch.Events[0].Event.Text != "hello" {
		t.Fatalf("batch = %+v", batch)
	}
	var finish map[string]string
	if err = json.Unmarshal(got[5].body, &finish); err != nil {
		t.Fatal(err)
	}
	if finish["machine"] != "mac" || finish["output"] != `{"ok":true}` {
		t.Fatalf("finish body = %+v", finish)
	}
}

func TestSinkReportsGatewayErrors(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"this token can only upload machine other"}`))
	})
	sink, err := Open(Options{URL: srv.URL, Token: "secret", Machine: "mac"})
	if err != nil {
		t.Fatal(err)
	}
	err = sink.Heartbeat(context.Background(), "mac")
	if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "can only upload") {
		t.Fatalf("error = %v", err)
	}
}

func TestOpenValidatesOptions(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts Options
		want string
	}{
		{name: "url", opts: Options{Token: "t", Machine: "m"}, want: "url"},
		{name: "scheme", opts: Options{URL: "ftp://x", Token: "t", Machine: "m"}, want: "url"},
		{name: "token", opts: Options{URL: "https://x", Machine: "m"}, want: "token"},
		{name: "machine", opts: Options{URL: "https://x", Token: "t"}, want: "machine"},
		{name: "ca", opts: Options{URL: "https://x", Token: "t", Machine: "m", CA: "/does/not/exist"}, want: "read ca"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Open(tc.opts); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Open = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

func TestSinkTrustsAConfiguredCA(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(ok))
	defer srv.Close()
	cert := srv.Certificate()
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	path := filepath.Join(t.TempDir(), "gateway.pem")
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	sink, err := Open(Options{URL: srv.URL, Token: "secret", Machine: "mac", CA: path})
	if err != nil {
		t.Fatal(err)
	}
	if err = sink.Heartbeat(context.Background(), "mac"); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyGatewayKeepsUncompressedBatches(t *testing.T) {
	srv, seen := newServer(t, ok)
	s, err := Open(Options{URL: srv.URL, Token: "secret", Machine: "mac"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Heartbeat(t.Context(), "mac"); err != nil {
		t.Fatal(err)
	}
	row := store.Session{Ref: store.Ref{Machine: "mac", Engine: "codex", NativeID: "test"}}
	if err = s.WriteBatch(t.Context(), row, []store.Event{{Event: engine.Event{Text: strings.Repeat("abc", 2048)}}}); err != nil {
		t.Fatal(err)
	}
	if got := seen(); len(got) != 2 || !json.Valid(got[1].body) {
		t.Fatal("legacy gateway expected one heartbeat and a plain JSON batch")
	}
}
