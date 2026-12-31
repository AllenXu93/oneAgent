package gateway

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
)

func TestAssistantRelay(t *testing.T) {
	g, err := New(Options{Store: memstore.New(), AllowMachines: []string{"mini"}, Tokens: map[string]Token{
		"host":   {Secret: "host", Control: true, AssistantOwner: "owner"},
		"phone":  {Secret: "phone", Control: true, AssistantOwner: "owner"},
		"other":  {Secret: "other", Control: true, AssistantOwner: "other"},
		"read":   {Secret: "read", AssistantOwner: "owner"},
		"upload": {Secret: "upload", Ingest: true, AssistantOwner: "owner"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(g)
	defer server.Close()
	api := func(token string) *gatewayclient.Client {
		c, e := gatewayclient.Open(gatewayclient.Options{URL: server.URL, Token: token})
		if e != nil {
			t.Fatal(e)
		}
		return c
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	hello := gatewayapi.AssistantHello{Nonce: "01abcdefghijklmn01abcdefghijklmn", Machine: "mini"}
	id := gatewayapi.AssistantHostID(hello.Nonce)
	req := gatewayapi.AssistantRequest{HostID: id, Op: "open", ThreadID: "thread001"}
	started := make(chan struct{})
	stop, disconnect := context.WithCancel(ctx)
	defer disconnect()
	host := api("host")
	waiting := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- host.ServeAssistant(stop, hello, func(ctx context.Context, p gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error) {
			if p.ThreadID == "slow" {
				close(waiting)
				<-ctx.Done()
				return gatewayapi.AssistantSnapshot{}, ctx.Err()
			}
			return gatewayapi.AssistantSnapshot{ThreadID: p.ThreadID, Settings: &gatewayapi.AssistantSettings{URL: "private"}}, nil
		}, func() { close(started) })
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("connect: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	phone := api("phone")
	for {
		directory, e := phone.Assistant(ctx, gatewayapi.AssistantRequest{Op: "hosts"})
		if e != nil {
			t.Fatal(e)
		}
		if len(directory.Hosts) == 1 && directory.Hosts[0].ID == id {
			break
		}
		time.Sleep(time.Millisecond)
	}
	for _, token := range []string{"other", "read", "upload"} {
		if _, e := api(token).Assistant(ctx, req); e == nil {
			t.Fatalf("unauthorized %s", token)
		}
	}
	for _, p := range []gatewayapi.AssistantRequest{{Op: "settings"}, {Op: "save"}, {Op: "share"}, {Op: "create", AllSessions: true}, {Op: "send", Config: &gatewayapi.AssistantChange{APIKey: "secret"}}} {
		p.HostID = id
		if _, e := phone.Assistant(ctx, p); e == nil {
			t.Fatalf("accepted %s", p.Op)
		}
	}
	lost := make(chan error, 1)
	go func() { p := req; p.ThreadID = "slow"; _, err := phone.Assistant(ctx, p); lost <- err }()
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	s, e := phone.Assistant(ctx, req)
	if e != nil || s.Host == nil || s.Host.ID != id || s.ThreadID != req.ThreadID || s.Settings != nil {
		t.Fatalf("response %+v %v", s, e)
	}
	disconnect()
	select {
	case e := <-lost:
		if e == nil {
			t.Fatal("in-flight call succeeded after disconnect")
		}
	case <-ctx.Done():
		t.Fatal("in-flight call hung")
	}
	<-done
}
