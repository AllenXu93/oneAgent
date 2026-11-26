//go:build darwin || linux

package gateway

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

func listedReadAt(t *testing.T, f *fixture, ref string) time.Time {
	t.Helper()
	rec := f.request(t, http.MethodGet, "/v1/sessions", readToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: got %d, want 200: %s", rec.Code, rec.Body)
	}
	var body struct {
		Sessions []store.Session `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, row := range body.Sessions {
		if row.Ref.String() == ref {
			return row.ReadAt
		}
	}
	t.Fatalf("session %s is not in the list", ref)
	return time.Time{}
}

func TestMarkReadShowsOnTheNextList(t *testing.T) {
	f := newFixture(t)
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	rec := f.request(t, http.MethodPost, "/v1/sessions/gpu-1:claude:managed/read", controlToken,
		`{"at":"`+at.Format(time.RFC3339Nano)+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("mark read: got %d, want 200: %s", rec.Code, rec.Body)
	}
	if got := listedReadAt(t, f, "gpu-1:claude:managed"); !got.Equal(at) {
		t.Fatalf("read_at = %v, want %v", got, at)
	}
}

func TestMarkReadNeedsAControlToken(t *testing.T) {
	f := newFixture(t)
	rec := f.request(t, http.MethodPost, "/v1/sessions/gpu-1:claude:managed/read", readToken, `{"at":"2026-01-01T00:00:00Z"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", rec.Code)
	}
}

func TestMarkReadsSkipsSessionsOnMachinesTheGatewayDoesNotServe(t *testing.T) {
	f := newFixture(t, "gpu-1")
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	body, err := json.Marshal(map[string]any{"marks": map[string]time.Time{
		"gpu-1:claude:managed": at,
		"gpu-1:codex:native":   at,
		"other:claude:native":  at,
	}})
	if err != nil {
		t.Fatal(err)
	}
	rec := f.request(t, http.MethodPost, "/v1/sessions/read", controlToken, string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("mark reads: got %d, want 200: %s", rec.Code, rec.Body)
	}
	for _, ref := range []string{"gpu-1:claude:managed", "gpu-1:codex:native"} {
		if got := listedReadAt(t, f, ref); !got.Equal(at) {
			t.Fatalf("%s read_at = %v, want %v", ref, got, at)
		}
	}
}
