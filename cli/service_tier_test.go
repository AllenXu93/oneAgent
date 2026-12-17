//go:build darwin || linux

package cli

import (
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
)

func TestResolveCodexServiceTier(t *testing.T) {
	cases := []struct {
		tier    string
		fast    bool
		want    string
		wantErr bool
	}{
		{"", false, "", false},
		{"", true, engine.CodexFast, false},
		{"fast", false, engine.CodexFast, false},
		{"priority", false, engine.CodexFast, false},
		{"priority", true, engine.CodexFast, false},
		{"default", false, engine.CodexStandard, false},
		{"standard", false, engine.CodexStandard, false},
		{"default", true, "", true},
		{"standard", true, "", true},
		{"turbo", false, "", true},
	}
	for _, tc := range cases {
		got, err := resolveCodexServiceTier(tc.tier, tc.fast)
		if tc.wantErr {
			if err == nil {
				t.Errorf("resolveCodexServiceTier(%q, %v) = %q, want error", tc.tier, tc.fast, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("resolveCodexServiceTier(%q, %v) = (%q, %v), want (%q, nil)", tc.tier, tc.fast, got, err, tc.want)
		}
	}
}
