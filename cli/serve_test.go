//go:build darwin || linux

package cli

import (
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
