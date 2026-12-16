//go:build darwin || linux

package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

func TestBTWNativeFork(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	f, _ := newTestFleet(t, nil)
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, []byte(fakecli.Claude), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_CLAUDE", bin)
	log := filepath.Join(dir, "args")
	t.Setenv("FAKE_ARGS", log)
	f.routes = map[string]fleetRoute{"source": {kind: fleetLocal, engine: "claude", native: "parent", cwd: dir}}
	f.rows = map[string]store.Session{"source": {Model: "sonnet"}}
	answer, err := f.answerAside(ctx, "source", "why?")
	args, _ := os.ReadFile(log)
	if err != nil || answer != "ok" {
		t.Fatalf("%q %v %s", answer, err, args)
	}
	if strings.Contains(string(args), "--tools") || strings.Contains(string(args), "--strict-mcp-config") {
		t.Fatalf("dropped parent tools %s", args)
	}
	for _, flag := range []string{"--resume parent", "--fork-session", "--model sonnet"} {
		if !strings.Contains(string(args), flag) {
			t.Fatalf("missing %s in %s", flag, args)
		}
	}
	rows, err := f.localRows(ctx)
	if err != nil || len(rows) != 1 || rows[0].Labels[session.BTWParentLabel] != "parent" || rows[0].Title != "why?" {
		t.Fatalf("%+v %v", rows, err)
	}
}

func TestBTWAgyWorker(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	f, _ := newTestFleet(t, nil)
	dir := t.TempDir()
	bin := filepath.Join(dir, "agy")
	log := filepath.Join(dir, "args")
	if err := os.WriteFile(bin, []byte(fakecli.AgyImagesACP), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_AGY", bin)
	t.Setenv("FAKE_ARGS", log)
	f.routes = map[string]fleetRoute{"source": {kind: fleetLocal, engine: "agy", native: "parent", cwd: dir}}
	f.rows = map[string]store.Session{"source": {}}
	answer, err := f.answerAside(ctx, "source", "side question")
	args, _ := os.ReadFile(log)
	if err != nil || answer != "done" {
		t.Fatalf("answer=%q %v %s", answer, err, args)
	}
	lines := strings.Split(strings.TrimSpace(string(args)), "\n")
	if len(lines) != 3 || !strings.Contains(lines[1], `"method":"session/fork"`) || !strings.Contains(lines[1], `"sessionId":"parent"`) || !strings.Contains(lines[2], `"sessionId":"conv-branch"`) || !strings.Contains(lines[2], "side question") {
		t.Fatal(string(args))
	}
	rows, err := f.localRows(ctx)
	if err != nil || len(rows) != 1 || rows[0].NativeID != "conv-branch" || rows[0].Labels[session.BTWParentLabel] != "parent" {
		t.Fatalf("%+v %v", rows, err)
	}
}
