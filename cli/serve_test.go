//go:build darwin || linux

package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/config"
)

func TestGatewayTokensKeepsEveryScope(t *testing.T) {
	cfg := config.Config{Gateway: config.Gateway{Tokens: map[string]config.GatewayToken{
		"phone":   {Secret: "p", Control: true},
		"macbook": {Secret: "m", Ingest: true, Machine: "macbook"},
	}}}
	tokens := gatewayTokens(cfg)
	if got := tokens["phone"]; got.Secret != "p" || !got.Control || got.Ingest {
		t.Fatalf("phone = %+v", got)
	}
	if got := tokens["macbook"]; got.Secret != "m" || got.Control || !got.Ingest || got.Machine != "macbook" {
		t.Fatalf("macbook = %+v", got)
	}
}

func TestServeTokenDoesNotStartServer(t *testing.T) {
	var out bytes.Buffer
	cmd := serveCommand(&options{config: "/does/not/exist"})
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"token"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if len(strings.Fields(out.String())) != 1 || len(strings.TrimSpace(out.String())) < 52 {
		t.Fatal("expected one device token")
	}
}
