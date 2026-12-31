//go:build darwin || linux

package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/store"
)

func TestSteerWakesMachineAfterEnqueue(t *testing.T) {
	db := newFixture(t).gateway.store
	g, err := New(Options{Store: db, Tokens: map[string]Token{
		"owner": {Secret: ingestToken, Ingest: true, Machine: "gpu-1"},
		"phone": {Secret: controlToken, Control: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	ref := store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "managed"}
	g.live.watch(ref, true)
	defer g.live.watch(ref, false)
	server := httptest.NewServer(g)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	client, err := gatewayclient.Open(gatewayclient.Options{URL: server.URL, Token: ingestToken})
	if err != nil {
		t.Fatal(err)
	}
	pub, err := client.MachineTerminalStream(ctx, ref.Machine)
	if err != nil {
		t.Fatal(err)
	}
	// The server may have already closed the stream during cleanup.
	defer func() { _ = pub.Close() }()
	// The first watch confirms that the machine stream is registered.
	if req, err := pub.ReceiveWatch(ctx); err != nil || req.Op != streamproto.OpWatch {
		t.Fatalf("watch: %+v %v", req, err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/sessions/"+ref.String()+"/steer", strings.NewReader(`{"turn_id":"queued"}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+controlToken)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); g.ServeHTTP(rec, req) }()
	if hint, err := pub.ReceiveWatch(ctx); err != nil || hint != (streamproto.Request{Op: "commands_ready"}) {
		t.Fatalf("wake: %+v %v", hint, err)
	}
	id, data, err := db.Claim(ctx, ref.Machine)
	var cmd store.Command
	if err != nil || id == 0 || json.Unmarshal(data, &cmd) != nil || cmd.Kind != "steer" || cmd.TurnID != "queued" {
		t.Fatalf("claim: %d %s %v", id, data, err)
	}
	select {
	case <-done:
		t.Fatal("acknowledged before Finish")
	default:
	}
	if err = db.Finish(ctx, id, `{"mode":"steered"}`, ""); err != nil {
		t.Fatal(err)
	}
	<-done
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "steered") {
		t.Fatalf("receipt: %d %s", rec.Code, rec.Body.String())
	}
}

func TestCommandWakeIsScopedAndCoalesced(t *testing.T) {
	live := newLiveDrafts()
	owner := &liveMachine{commands: make(chan struct{}, 1)}
	other := &liveMachine{commands: make(chan struct{}, 1)}
	live.machines["owner"] = owner
	live.machines["other"] = other
	live.machines["old"] = &liveMachine{}
	live.wakeCommands("offline")
	live.wakeCommands("old")
	live.wakeCommands("owner")
	live.wakeCommands("owner")
	if len(owner.commands) != 1 || len(other.commands) != 0 {
		t.Fatal("expected one wake for the owner only")
	}
}
