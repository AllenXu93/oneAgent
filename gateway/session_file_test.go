//go:build darwin || linux

package gateway

import (
	"net/http"
	"net/url"
	"testing"
)

// The phone asks the gateway; the gateway asks the machine that owns the
// session, which resolves the path against the session's own CWD.
func TestSessionFileDispatchesToTheSourceMachine(t *testing.T) {
	f := newFixture(t)
	rec := f.request(t, http.MethodGet,
		"/v1/sessions/gpu-1:claude:managed/file?path="+url.QueryEscape("src/main.go"), readToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(f.commands) != 1 {
		t.Fatalf("dispatched %d commands", len(f.commands))
	}
	got := f.commands[0]
	if got.machine != "gpu-1" || got.command.Kind != "read_file" ||
		got.command.Engine != "claude" || got.command.NativeID != "managed" || got.command.Path != "src/main.go" {
		t.Fatalf("command = %+v", got)
	}
	if got.command.RequiredVersion() != 11 {
		t.Fatalf("version = %d", got.command.RequiredVersion())
	}
}

func TestSessionFileNeedsAPath(t *testing.T) {
	f := newFixture(t)
	rec := f.request(t, http.MethodGet, "/v1/sessions/gpu-1:claude:managed/file", readToken, "")
	if rec.Code != http.StatusBadRequest || len(f.commands) != 0 {
		t.Fatalf("status = %d, commands = %d", rec.Code, len(f.commands))
	}
}
