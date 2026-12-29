//go:build darwin || linux

package gateway

import (
	"github.com/AllenXu93/oneAgent/store"
	"net/http"
	"testing"
)

func TestBrowseDirectoriesPermissions(t *testing.T) {
	f := newFixture(t, "gpu-1")
	const path = "/v1/machines/gpu-1/directories"
	for _, tc := range []struct {
		token, url, body string
		status           int
	}{
		{readToken, path, "{}", 403},
		{controlToken, "/v1/machines/other/directories", "{}", 403},
		{controlToken, path, `{"path":"a\u0000b"}`, 400},
	} {
		if rec := f.request(t, http.MethodPost, tc.url, tc.token, tc.body); rec.Code != tc.status || len(f.commands) != 0 {
			t.Fatalf("%d %s", rec.Code, rec.Body.String())
		}
	}
	rec := f.request(t, http.MethodPost, path, controlToken, `{"path":"/work","after":"app"}`)
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || len(f.commands) != 1 {
		t.Fatalf("%d: %s", rec.Code, rec.Body.String())
	}
	got := f.commands[0]
	if got.machine != "gpu-1" || got.command.Kind != "browse_dirs" || got.command.Path != "/work" || got.command.After != "app" || got.command.RequiredVersion() != 15 {
		t.Fatal(got)
	}
	if err := f.gateway.store.WriteMachine(t.Context(), "gpu-1", store.MachineInfo{CommandVersion: 14}); err != nil {
		t.Fatal(err)
	}
	if rec := f.request(t, http.MethodPost, path, controlToken, "{}"); rec.Code != 409 || len(f.commands) != 1 {
		t.Fatal(rec.Code)
	}
}
