package localassistant

import (
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
)

func TestBundledAssistant(t *testing.T) {
	a := Paths("/home", config.GatewayRoute{URL: "https://example.com", Token: "one"})
	b := Paths("/home", config.GatewayRoute{URL: "https://example.com", Token: "two"})
	if a.Dir == b.Dir || a.Socket == b.Socket {
		t.Fatal("same namespace after credential change")
	}
	path := filepath.Join(t.TempDir(), "a.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p gatewayapi.AssistantRequest
		if r.URL.Path != "/assistant" || r.Header.Get("X-Assistant-Owner") != Owner || r.Header.Get("Authorization") != "" || json.NewDecoder(r.Body).Decode(&p) != nil || p.Op != "settings" {
			t.Error("unexpected request")
		}
		w.Write([]byte(`{"enabled":true,"threads":[],"messages":[],"settings":{"key_set":true,"model":"k3"}}`))
	})}
	go srv.Serve(l)
	defer srv.Close()
	out, err := Call(t.Context(), path, gatewayapi.AssistantRequest{Op: "settings"})
	if err != nil || !out.Local || !out.Enabled || out.Settings == nil || !out.Settings.KeySet {
		t.Fatalf("%+v %v", out, err)
	}
}
