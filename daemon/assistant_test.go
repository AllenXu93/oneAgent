//go:build darwin || linux

package daemon

import (
	"context"
	"io"
	"testing"

	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
)

type assistantRemote struct{ fakeFleetRemote }

func (r *assistantRemote) Assistant(_ context.Context, p gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error) {
	return gatewayapi.AssistantSnapshot{ThreadID: p.ThreadID, Enabled: true}, nil
}

func TestAssistantDaemonSocket(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f, _ := newTestFleet(t, &assistantRemote{})
	d := daemon{sessions: f.manager, log: io.Discard}
	ready := make(chan struct{})
	close(ready)
	stop, err := d.serveConversations(ctx, f.conversations, f, ready, cancel)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	client, err := ConnectConversations(ctx, Options{StateDir: f.manager.Root(), Config: f.cfg}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	p := gatewayapi.AssistantRequest{Op: "open", ThreadID: "thread-123"}
	out, err := client.Assistant(ctx, p)
	if err != nil || !out.Enabled || out.ThreadID != p.ThreadID {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err = client.Assistant(ctx, gatewayapi.AssistantRequest{Op: "models", HostID: "other", Config: &gatewayapi.AssistantChange{APIKey: "draft"}}); err == nil {
		t.Fatal("forwarded model credentials to a remote host")
	}
	f.remoteCfgMu.Lock()
	f.remoteOn = false
	f.remoteCfgMu.Unlock()
	if _, err = client.Assistant(ctx, p); err == nil {
		t.Fatal("read without remote mode")
	}
}
