//go:build darwin || linux

package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/store"
)

func TestCommandWakeDuringPoll(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	var loops sync.WaitGroup
	defer loops.Wait()
	defer cancel()
	db := memstore.New()
	d := newMachine(t, db, "owner").d
	d.sink = db
	connections := make(chan *websocket.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		connections <- ws
	}))
	defer server.Close()
	client, err := gatewayclient.Open(gatewayclient.Options{URL: server.URL, Token: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := client.MachineTerminalStream(ctx, d.cfg.Machine)
	if err != nil {
		t.Fatal(err)
	}
	ws := <-connections
	// The reader may already have closed both ends on cancellation.
	defer func() {
		_ = ws.CloseNow()
		_ = stream.Close()
	}()
	loops.Go(func() { d.serveDraftWatches(ctx, nil, stream, client, true) })
	finished := make(chan struct{})
	release := make(chan struct{})
	// A notification while the first empty pass is returning must cause
	// another claim without waiting for the fallback timer.
	d.every(ctx, &loops, "commands", time.Hour, d.commandWake, func(ctx context.Context) error {
		if err := d.commandsOnce(ctx); err != nil {
			t.Error(err)
		}
		select {
		case finished <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	})
	wait := func() {
		t.Helper()
		select {
		case <-finished:
		case <-ctx.Done():
			t.Fatal("command loop did not run")
		}
	}
	wait()
	// A malformed steer must return the manager's rejection, never a synthetic success.
	id, err := db.Enqueue(ctx, d.cfg.Machine, store.Command{Kind: "steer"})
	if err != nil {
		t.Fatal(err)
	}
	if err = wsjson.Write(ctx, ws, streamproto.Request{Op: streamproto.OpCommandsReady}); err != nil {
		t.Fatal(err)
	}
	// The peer reads the close frame after forwarding the notification.
	if err := ws.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	close(release)
	wait()
	_, failure, done, err := db.Result(ctx, id)
	if err != nil || !done || !strings.Contains(failure, "queued turn") {
		t.Fatalf("unexpected receipt: done=%v error=%q err=%v", done, failure, err)
	}
}
