//go:build darwin || linux

package daemonclient

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A daemon that restarts removes its socket for a moment. A request made in
// that window waits for the listener instead of failing the view.
func TestConversationClientWaitsForDaemonSocket(t *testing.T) {
	// A Unix socket path has a short limit, and t.TempDir is too long for one.
	dir, err := os.MkdirTemp("/tmp", "oa-sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "daemon.sock")
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	})}
	go func() {
		time.Sleep(120 * time.Millisecond)
		listener, err := net.Listen("unix", path)
		if err != nil {
			return
		}
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() { _ = server.Close() })

	client := &ConversationClient{http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}}
	body, err := client.request(context.Background(), "/fleet/machines", struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	body.Close()
}
