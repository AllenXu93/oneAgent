package engine

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Auto-selection follows the drivers' declared order rather than their names, so a
// host no longer hard-codes claude, codex, agy, pi.
func TestPreferredOrder(t *testing.T) {
	var ids []string
	for _, d := range Preferred() {
		ids = append(ids, d.ID())
	}
	if want := []string{"claude", "codex", "agy", "pi"}; !slices.Equal(ids, want) {
		t.Fatalf("Preferred = %v, want %v", ids, want)
	}
}

// versionScript is a fake CLI that answers --version and nothing else.
func binScript(t *testing.T, version string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-cli")
	body := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo '" + version + "'; fi\n"
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConfiguredBinaryResolvesEverywhere(t *testing.T) {
	bin := binScript(t, "9.8.7")
	t.Setenv("ONEAGENT_BIN_CLAUDE", bin)
	t.Cleanup(func() { SetBinOverrides(nil) })

	path, err := Binary(claudeDriver{}, "")
	if err != nil || path != bin {
		t.Fatalf("Binary = %q, %v", path, err)
	}
	detected, err := Detect(claudeDriver{}, DetectParams{})
	if err != nil || detected.Path != bin || detected.Version != "9.8.7" {
		t.Fatalf("Detect = %+v, %v", detected, err)
	}

	// A caller's own override still wins, for a test or a remote command.
	other := binScript(t, "1.0.0")
	if path, err = Binary(claudeDriver{}, other); err != nil || path != other {
		t.Fatalf("explicit override = %q, %v", path, err)
	}
}

func TestConfiguredBinaryFromTheConfigFile(t *testing.T) {
	fromEnv := binScript(t, "1.0.0")
	fromConfig := binScript(t, "2.0.0")
	t.Setenv("ONEAGENT_BIN_PI", fromEnv)
	t.Cleanup(func() { SetBinOverrides(nil) })
	SetBinOverrides(map[string]string{"pi": fromConfig, "claude": fromConfig})

	if path, _ := Binary(piDriver{}, ""); path != fromEnv {
		t.Fatalf("the environment should win: %q", path)
	}
	if path, _ := Binary(claudeDriver{}, ""); path != fromConfig {
		t.Fatalf("the config file should be used: %q", path)
	}
}

// TestStartResolvesTheBinary runs a turn with no Request.Bin: the driver finds the
// configured CLI itself.
func TestStartResolvesTheBinary(t *testing.T) {
	h := newHarness(t, claudeDriver{}, "ok")
	configured := h.request(true).Bin // this test binary, driven by FAKE_CLI
	t.Cleanup(func() { SetBinOverrides(nil) })
	SetBinOverrides(map[string]string{"claude": configured})

	req := h.request(true)
	req.Bin = ""
	o := h.run(req)
	if o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	if !o.hasText(fakeProcess) {
		t.Fatalf("events = %+v", o.events)
	}
}
