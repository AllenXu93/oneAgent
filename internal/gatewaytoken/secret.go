// Package gatewaytoken defines the device secret policy shared by the config
// loader and embedded gateway servers.
package gatewaytoken

import (
	"crypto/rand"
	"strings"
)

// Generate creates an independent device secret with at least 256 bits of entropy.
func Generate() string { return rand.Text() + rand.Text() }

// Valid rejects blank, malformed and documented example credentials. Existing
// operator-assigned tokens keep working without an arbitrary length cutoff.
func Valid(secret string) bool {
	if strings.TrimSpace(secret) != secret || strings.ContainsAny(secret, "<>\r\n\t ") {
		return false
	}
	switch strings.ToLower(secret) {
	case "", "...", "change-me", "change-me-too", "change-me-three", "use-a-separate-token":
		return false
	}
	return true
}
