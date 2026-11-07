//go:build darwin || linux

package cli

import (
	"strings"
	"testing"
)

func TestPricingCommand(t *testing.T) {
	h := newHarness(t)

	stdout, code := h.main("pricing")
	if code != 0 {
		t.Fatalf("pricing: exit %d: %s", code, stdout)
	}
	if !strings.Contains(stdout, "claude-sonnet-4.6") || !strings.Contains(stdout, "CACHE-READ/M") {
		t.Fatalf("table misses columns or rows:\n%s", stdout)
	}

	stdout, code = h.main("pricing", "gpt_5.1-codex-max")
	if code != 0 {
		t.Fatalf("pricing model: exit %d: %s", code, stdout)
	}
	if !strings.Contains(stdout, "gpt-5.1-codex") || !strings.Contains(stdout, "cache read $0.125") {
		t.Fatalf("model lookup misses the resolved row:\n%s", stdout)
	}

	stdout, code = h.main("pricing", "mystery-model")
	if code != 0 {
		t.Fatalf("pricing unknown: exit %d: %s", code, stdout)
	}
	if !strings.Contains(stdout, "no rate row") {
		t.Fatalf("unpriced model should say so:\n%s", stdout)
	}
}
