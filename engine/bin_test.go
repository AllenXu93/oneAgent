package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Auto-selection follows the drivers' declared order rather than their names, so a
// host no longer hard-codes claude, codex, agy, pi.
func TestPreferredOrder(t *testing.T) {
	var ids []string
	for _, d := range Preferred() {
		ids = append(ids, d.ID())
	}
	if want := []string{"claude", "codex", "agy", "pi", "grok"}; !slices.Equal(ids, want) {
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

// TestStartResolvesTheBinary runs a turn with no Request.Bin on every driver: the
// driver finds the configured CLI itself.
func TestStartResolvesTheBinary(t *testing.T) {
	for _, d := range All() {
		t.Run(d.ID(), func(t *testing.T) {
			h := newHarness(t, d, "ok")
			configured := h.request(true).Bin // this test binary, driven by FAKE_CLI
			t.Cleanup(func() { SetBinOverrides(nil) })
			SetBinOverrides(map[string]string{d.ID(): configured})

			req := h.request(true)
			req.Bin = ""
			o := h.run(req)
			if o.result.Err != nil {
				t.Fatal(o.result.Err)
			}
			if !o.hasText(fakeProcess) {
				t.Fatalf("events = %+v", o.events)
			}
		})
	}
}

// TestCompactResolvesTheBinary does the same for compaction, which resolves its binary
// separately.
func TestCompactResolvesTheBinary(t *testing.T) {
	for _, d := range All() {
		compactor, ok := d.(Compactor)
		if !ok {
			continue
		}
		t.Run(d.ID(), func(t *testing.T) {
			h := newHarness(t, d, "ok")
			configured := h.request(true).Bin
			t.Cleanup(func() { SetBinOverrides(nil) })
			SetBinOverrides(map[string]string{d.ID(): configured})

			req := h.request(true)
			req.Bin = ""
			req.Resume = "old-session"
			o := &outcome{}
			turn, err := compactor.Compact(context.Background(), req, o.sink(nil))
			if err != nil {
				t.Fatal(err)
			}
			if result := waitResult(t, turn); result.Err != nil {
				t.Fatal(result.Err)
			}
		})
	}
}

// TestFirstReplySecondsSerializes keeps the unit in the JSON name: a Go duration would
// go out as nanoseconds.
func TestFirstReplySecondsSerializes(t *testing.T) {
	data, err := json.Marshal(Capabilities{FirstReplySeconds: 45})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"first_reply_seconds":45`) || strings.Contains(string(data), "latency") {
		t.Fatalf("capabilities = %s", data)
	}
}

// A model's own first-reply estimate wins over the engine's, and an unlisted model
// falls back to it. Claude's proxy model is declared by the driver, not the host.
func TestFirstReplySecondsPerModel(t *testing.T) {
	caps := Capabilities{
		FirstReplySeconds:      20,
		ModelFirstReplySeconds: map[string]int{"slow-model": 45},
	}
	if got := caps.FirstReplySecondsFor("slow-model"); got != 45 {
		t.Errorf("listed model = %d", got)
	}
	if got := caps.FirstReplySecondsFor("other"); got != 20 {
		t.Errorf("unlisted model = %d", got)
	}
	if got := (Capabilities{}).FirstReplySecondsFor("any"); got != 0 {
		t.Errorf("undeclared engine = %d", got)
	}
	claude := claudeDriver{}.Capabilities()
	if got := claude.FirstReplySecondsFor("openai/gpt-5.6-luna"); got != 45 {
		t.Errorf("claude proxy model = %d", got)
	}
	if got := claude.FirstReplySecondsFor("claude-sonnet-5"); got != 0 {
		t.Errorf("claude default model = %d", got)
	}
	data, err := json.Marshal(caps)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"model_first_reply_seconds":{"slow-model":45}`) {
		t.Fatalf("capabilities = %s", data)
	}
}

func TestMovedCommand(t *testing.T) {
	t.Setenv("ONEAGENT_BIN_CODEX", "")
	t.Cleanup(func() { SetBinOverrides(nil) })
	stale := filepath.Join(t.TempDir(), "codex")
	SetBinOverrides(map[string]string{"codex": stale})
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	current := filepath.Join(dir, "codex")
	if err := os.WriteFile(current, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if got, err := Binary(codexDriver{}, ""); err != nil || got != current {
		t.Fatalf("moved CLI = %q, %v", got, err)
	}
	if _, err := Binary(codexDriver{}, stale); err == nil {
		t.Fatal("ignored explicit override")
	}
	t.Setenv("ONEAGENT_BIN_CODEX", stale)
	if _, err := Binary(codexDriver{}, ""); err == nil {
		t.Fatal("ignored environment override")
	}
}
