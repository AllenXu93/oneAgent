//go:build darwin || linux

package daemonclient

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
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

func TestProbeOnlyOnFirstLocalCatalogRequest(t *testing.T) {
	type request struct {
		Machine string `json:"machine"`
		Startup bool   `json:"startup"`
	}
	requests := make(chan request, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		requests <- req
		_, _ = w.Write([]byte("[]"))
	}))
	defer server.Close()
	transport := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	defer transport.CloseIdleConnections()
	client := &ConversationClient{http: &http.Client{Transport: transport}}
	for _, want := range []request{{Machine: "remote"}, {Startup: true}, {}, {}} {
		if _, err := client.EnginesFor(t.Context(), want.Machine); err != nil {
			t.Fatal(err)
		}
		if got := <-requests; got != want {
			t.Fatalf("request = %+v, want %+v", got, want)
		}
	}
}

func TestRecoverInterruptedReadsOnly(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int
	}{
		{"list", 2}, {"exhausted", 3}, {"status", 2}, {"receipt", 1}, {"send", 1}, {"start", 1}, {"invalid", 1}, {"review-invalid", 1}, {"cancel", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if tc.name == "invalid" || tc.name == "review-invalid" {
					http.Error(w, "invalid", 400)
					return
				}
				if n == 1 || tc.name == "exhausted" {
					if tc.name == "cancel" {
						cancel()
					}
					w.Header().Set("Content-Length", "100")
					_, _ = w.Write([]byte(`{"rows":[`))
					return
				}
				_, _ = w.Write([]byte(`{}`))
			}))
			defer srv.Close()
			client := &ConversationClient{http: &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
			}}}}
			defer client.Close()
			var err error
			switch tc.name {
			case "review-invalid":
				_, err = client.Review(ctx, daemonapi.ReviewAction{Action: "loop-start"})
				if err == nil || err.Error() != "invalid" {
					t.Fatalf("expected the daemon's review message, got %v", err)
				}
			case "receipt":
				_, err = client.SendReceipt(ctx, daemonapi.FleetSendReceipt{})
			case "send":
				_, err = client.Send(ctx, daemonapi.FleetSend{})
			case "start", "status":
				_, err = client.Review(ctx, daemonapi.ReviewAction{Action: "loop-" + tc.name})
			default:
				_, err = client.List(ctx)
			}
			if calls.Load() != int32(tc.want) || (err == nil) != (tc.want == 2) {
				t.Fatalf("calls=%d err=%v", calls.Load(), err)
			}
		})
	}
}
