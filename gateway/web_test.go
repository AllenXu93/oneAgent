//go:build darwin || linux

package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRootRedirectsToApp(t *testing.T) {
	f := newFixture(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	f.gateway.ServeHTTP(w, req)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/app/" {
		t.Fatalf("GET / = %d %q, want 302 /app/", w.Code, w.Header().Get("Location"))
	}
}

func TestWebServesBuiltClient(t *testing.T) {
	if _, ok := webIndex(); !ok {
		t.Skip("web client is not built")
	}
	f := newFixture(t)
	for _, tc := range []struct {
		path        string
		code        int
		contentType string
		body        string
	}{
		{path: "/app/", code: http.StatusOK, contentType: "text/html", body: `id="app"`},
		{path: "/app/some/deep/page", code: http.StatusOK, contentType: "text/html", body: `id="app"`},
		{path: "/app/icon.svg", code: http.StatusOK, contentType: "image/svg+xml", body: "<svg"},
		{path: "/app/manifest.webmanifest", code: http.StatusOK, contentType: "application/manifest+json", body: "oneAgent"},
		{path: "/app/missing.js", code: http.StatusNotFound},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		w := httptest.NewRecorder()
		f.gateway.ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Fatalf("GET %s = %d, want %d", tc.path, w.Code, tc.code)
		}
		if tc.contentType != "" && !strings.Contains(w.Header().Get("Content-Type"), tc.contentType) {
			t.Fatalf("GET %s content type = %q, want %q", tc.path, w.Header().Get("Content-Type"), tc.contentType)
		}
		if tc.body != "" && !strings.Contains(w.Body.String(), tc.body) {
			t.Fatalf("GET %s body does not contain %q", tc.path, tc.body)
		}
	}
}
