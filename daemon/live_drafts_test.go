//go:build darwin || linux

package daemon

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/coder/websocket"
)

func TestDatabaseDaemonUsesSeparateGatewayForLiveDrafts(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, databaseURL string) {
		m := newMachine(t, nil, "direct")
		m.cfg.Database.URL = databaseURL
		m.writeClaude("native", claudeLine("/work", "stored via database"))
		m.sync()
		connected := make(chan struct{}, 1)
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodGet || req.URL.Path != "/v1/ingest/stream" ||
				req.URL.Query().Get("machine") != m.cfg.Machine ||
				req.Header.Get("Authorization") != "Bearer draft-token" {
				t.Errorf("unexpected gateway request: %s %s", req.Method, req.URL.Path)
				http.Error(w, "only the machine draft stream is expected", http.StatusForbidden)
				return
			}
			conn, err := websocket.Accept(w, req, nil)
			if err != nil {
				t.Errorf("accept machine draft stream: %v", err)
				return
			}
			defer conn.CloseNow()
			connected <- struct{}{}
			// A machine with no active viewer has no drafts to send.
			if _, _, err = conn.Read(req.Context()); err == nil {
				t.Error("machine sent drafts before any viewer watched its session")
			}
		}))
		defer gateway.Close()
		m.cfg.LiveDrafts = config.Upload{URL: gateway.URL, Token: "draft-token"}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		done := make(chan error, 1)
		go func() {
			done <- Run(ctx, Options{
				Config: m.cfg, StateDir: m.state, Log: io.Discard,
				Open: func(context.Context) (store.Sink, error) { return keepOpen{db}, nil },
			})
		}()
		defer func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("daemon: %v", err)
			}
		}()
		select {
		case <-connected:
		case <-ctx.Done():
			t.Fatal("daemon did not dial the configured draft gateway")
		}
		ref := store.Ref{Machine: m.cfg.Machine, Engine: "claude", NativeID: "native"}
		waitFor(t, ctx, "official upload through the database", func() bool {
			return slices.Equal(eventTexts(t, db, ref), []string{"stored via database"})
		})
	})
}
