//go:build darwin || linux

package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/gatewayhttp"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/httpsink"
)

func TestSyncOverTLS(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		f := newFixture(t)
		text := strings.Repeat("会话内容\n", 1024)
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.TLS == nil {
				t.Error("missing TLS")
			}
			if (r.Header.Get("Accept-Encoding") == "identity") != disabled {
				t.Error("unexpected response compression preference")
			}
			want := ""
			if r.URL.Path == "/v1/ingest/sessions" && !disabled {
				want = gatewayhttp.SessionEncoding
				if r.ContentLength >= int64(len(text)) {
					t.Errorf("no size reduction: %d bytes", r.ContentLength)
				}
			}
			if got := r.Header.Get("Content-Encoding"); got != want {
				t.Errorf("%s encoding %q, want %q", r.URL.Path, got, want)
			}
			f.gateway.ServeHTTP(w, r)
		}))
		defer srv.Close()
		sink, err := httpsink.Open(httpsink.Options{URL: srv.URL, Machine: "gpu-1", Token: ingestToken, Client: srv.Client(), RequireTLS: true, DisableCompression: disabled})
		if err != nil {
			t.Fatal(err)
		}
		defer sink.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err = sink.Heartbeat(ctx, "gpu-1"); err != nil {
			t.Fatal(err)
		}
		ref := store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "sync"}
		if err = sink.WriteBatch(ctx, store.Session{Ref: ref}, []store.Event{{Event: engine.Event{Type: engine.TypeUser, Text: text}}}); err != nil {
			t.Fatal(err)
		}
		reader, err := gatewayclient.Open(gatewayclient.Options{URL: srv.URL, Token: readToken, Client: srv.Client(), RequireTLS: true, DisableCompression: disabled})
		if err != nil {
			t.Fatal(err)
		}
		page, err := reader.Read(ctx, fleet.ReadParams{Ref: ref, Raw: true})
		if err != nil || len(page.Events) != 1 || page.Events[0].Text != text {
			t.Fatalf("transcript mismatch: %v", err)
		}
	}
}

func TestInvalidCompressedWritesAreNotApplied(t *testing.T) {
	f := newFixture(t)
	body := `{"machine":"gpu-1","engine":"claude","cwd":"/repo","prompt":"start"}`
	zip := func(text string) []byte {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		if _, err := w.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	corrupt := zip(body)
	corrupt[len(corrupt)-1] ^= 1
	for _, tc := range []struct {
		name, encoding string
		data           []byte
		status         int
	}{
		{"checksum", "gzip", corrupt, 400},
		{"truncated", "gzip", corrupt[:len(corrupt)-4], 400},
		{"extra", "gzip", zip(body + "{}"), 400},
		{"unsupported", "br", []byte(body), 415},
		{"stacked", "gzip, gzip", zip(body), 415},
		{"expanded", "gzip", zip(body + strings.Repeat(" ", store.CommandBodyLimit)), 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/v1/sessions", bytes.NewReader(tc.data))
			req.Header.Set("Authorization", "Bearer "+controlToken)
			req.Header.Set("Content-Encoding", tc.encoding)
			w := httptest.NewRecorder()
			f.gateway.ServeHTTP(w, req)
			if w.Code != tc.status || len(f.commands) != 0 {
				t.Fatalf("status=%d writes=%d", w.Code, len(f.commands))
			}
		})
	}
}

func TestTLSRequiredAndNoRedirectDowngrade(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Errorf("received plaintext request: %s", r.URL.Path) }))
	defer plain.Close()
	if _, err := gatewayclient.Open(gatewayclient.Options{URL: plain.URL, Token: readToken, RequireTLS: true}); err == nil {
		t.Fatal("accepted HTTP reader")
	}
	if _, err := httpsink.Open(httpsink.Options{URL: plain.URL, Machine: "gpu-1", Token: ingestToken, RequireTLS: true}); err == nil {
		t.Fatal("accepted HTTP uploader")
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	client, err := gatewayclient.Open(gatewayclient.Options{URL: srv.URL, Token: readToken, Client: srv.Client(), RequireTLS: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err = client.Machines(ctx); err == nil || !strings.Contains(err.Error(), "redirect outside") {
		t.Fatalf("HTTP redirect: %v", err)
	}
	if _, err = client.Stream(ctx); err == nil || !strings.Contains(err.Error(), "redirect outside") {
		t.Fatalf("WebSocket redirect: %v", err)
	}
}

func TestDictionaryResponseAndInvalidUpload(t *testing.T) {
	f := newFixture(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/v1/sessions", nil)
	req.Header.Set("Authorization", "Bearer "+readToken)
	req.Header.Set("Accept-Encoding", gatewayhttp.SupportedEncodings)
	f.gateway.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Header().Get("Content-Encoding") != gatewayhttp.SessionEncoding {
		t.Fatalf("response: %d %v", rec.Code, rec.Header())
	}
	if _, err := gatewayhttp.DecodeSession(rec.Body.Bytes(), 1<<20); err != nil {
		t.Fatal(err)
	}
	data, ok := gatewayhttp.EncodeSession([]byte(uploadBody("gpu-1", "invalid", strings.Repeat("output", 2048))))
	if !ok {
		t.Fatal("missing dictionary frame")
	}
	data[len(data)-1] ^= 1
	req = httptest.NewRequest("POST", "/v1/ingest/sessions", bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+ingestToken)
	req.Header.Set("Content-Encoding", gatewayhttp.SessionEncoding)
	rec = httptest.NewRecorder()
	f.gateway.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("accepted damaged upload: %d", rec.Code)
	}
	if _, err := f.gateway.store.GetSession(t.Context(), store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "invalid"}); err == nil {
		t.Fatal("stored a damaged session")
	}
}
