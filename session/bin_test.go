//go:build darwin || linux

package session

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
)

// A Manager created without a config must not undo the paths a host already set; most
// commands create one only to reach the state directory.
func TestManagerKeepsBinOverridesWhenGivenNoConfig(t *testing.T) {
	t.Cleanup(func() { engine.SetBinOverrides(nil) })
	engine.SetBinOverrides(map[string]string{"bintest": "/opt/bintest/bin"})

	if _, err := NewManager(Options{StateDir: filepath.Join(t.TempDir(), "state")}); err != nil {
		t.Fatal(err)
	}
	if got := engine.ConfiguredBin("bintest"); got != "/opt/bintest/bin" {
		t.Fatalf("configured bin = %q", got)
	}
}

// Run resolves the configured binary and stores it, so the worker uses the same path
// later without reading the config.
func TestRunStoresTheConfiguredBinary(t *testing.T) {
	h := newHarness(t)
	t.Cleanup(func() { engine.SetBinOverrides(nil) })
	engine.SetBinOverrides(map[string]string{"claude": h.fake})

	started, err := h.manager.Run(context.Background(), RunParams{
		Engine: "claude",
		CWD:    filepath.Dir(h.fake),
		Turn:   TurnSpec{Prompt: "hello"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if started.Binary != h.fake {
		t.Fatalf("binary = %q, want %q", started.Binary, h.fake)
	}
	h.waitFor(started.ID, StatusCompleted)
}
