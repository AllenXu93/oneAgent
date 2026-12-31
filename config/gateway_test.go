package config

import (
	"strings"
	"testing"
)

func TestCheckGateway(t *testing.T) {
	phone := map[string]GatewayToken{"phone": {Secret: "secret", Control: true}}
	for _, tc := range []struct {
		name string
		cfg  Gateway
		want string
	}{
		{name: "tailnet", cfg: Gateway{Mode: "tailnet", Tokens: phone}},
		{name: "default mode", cfg: Gateway{Tokens: phone}},
		{name: "needs a token", cfg: Gateway{Mode: "tailnet"}, want: "at least one token"},
		{name: "empty secret", cfg: Gateway{Tokens: map[string]GatewayToken{"phone": {}}}, want: "needs a secret"},
		{name: "sample secret", cfg: Gateway{Tokens: map[string]GatewayToken{"phone": {Secret: "change-me", Control: true}}}, want: "needs a secret"},
		{name: "unknown mode", cfg: Gateway{Mode: "lan", Tokens: phone}, want: "tailnet or public"},
		{name: "public needs TLS", cfg: Gateway{Mode: "public", Tokens: phone}, want: "needs tls_cert"},
		{name: "public TLS", cfg: Gateway{Mode: "public", Tokens: phone, TLSCert: "c.pem", TLSKey: "k.pem"}},
		{name: "public behind proxy", cfg: Gateway{Mode: "public", Tokens: phone, TrustProxy: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Config{Gateway: tc.cfg}.CheckGateway()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("CheckGateway = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("CheckGateway = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}
