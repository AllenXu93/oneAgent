//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sess "github.com/AllenXu93/oneAgent/session"
)

// --env reaches the turn's process on new and on send, and the values are not printed
// back: the metadata files already keep them.
func TestEnvReachesTheCLI(t *testing.T) {
	h := newHarness(t)
	dump := filepath.Join(filepath.Dir(h.fake), "env")
	t.Setenv("FAKE_ENV_DUMP", dump)
	out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--cwd", filepath.Dir(h.fake), "--env", "FAKE_BASE=one", "--", "first")
	if code != 0 {
		t.Fatalf("new: %s", out)
	}
	var started sess.Session
	if err := json.Unmarshal([]byte(out), &started); err != nil {
		t.Fatalf("new output %q: %v", out, err)
	}
	if started.Env != nil {
		t.Fatalf("new printed the environment: %s", out)
	}
	h.waitForText(started.ID, "echo first")
	if data, _ := os.ReadFile(dump); !strings.Contains(string(data), "FAKE_BASE=one\n") {
		t.Fatalf("first turn env = %q", data)
	}

	_ = os.Remove(dump)
	if out, code = h.cli("session", "send", "--env", "FAKE_TURN=two", started.ID, "second"); code != 0 {
		t.Fatalf("send: %s", out)
	}
	h.waitForText(started.ID, "echo second")
	if data, _ := os.ReadFile(dump); !strings.Contains(string(data), "FAKE_TURN=two\n") {
		t.Fatalf("second turn env = %q", data)
	}
	if out, code = h.cli("session", "show", started.ID); code != 0 || strings.Contains(out, "FAKE_") {
		t.Fatalf("show: %s", out)
	}
}

// Environment values stay on this machine: a cross-machine command carries none.
func TestEnvStaysOnThisMachine(t *testing.T) {
	h := newHarness(t)
	for _, args := range [][]string{
		{"new", "--machine", "other", "--env", "A=1", "--", "text"},
		{"session", "send", "--machine", "other", "--env", "A=1", "id", "text"},
	} {
		if out, code := h.main(args...); code == 0 || !strings.Contains(out, "--env") || !strings.Contains(out, "cannot be combined with --machine") {
			t.Fatalf("%v: %s", args, out)
		}
	}
	for _, args := range [][]string{
		{"new", "--env", "NOEQUALS", "--", "text"},
		{"session", "send", "--env", "=1", "id", "text"},
	} {
		if out, code := h.main(args...); code == 0 || !strings.Contains(out, "NAME=VALUE") {
			t.Fatalf("%v: %s", args, out)
		}
	}
}
