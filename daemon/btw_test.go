//go:build darwin || linux

package daemon

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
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
	req := daemonapi.BTWTurnRequest{BTWRequest: daemonapi.BTWRequest{Key: "source", Question: "why?"}}
	first, err := f.asideTurn(ctx, req, nil)
	answer := first.Answer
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
	if first.BranchID == "" {
		t.Fatal("missing branch id")
	}
	req.BranchID = first.BranchID
	req.Question = "deltas"
	d := daemon{sessions: f.manager, log: io.Discard}
	ready := make(chan struct{})
	close(ready)
	stop, err := d.serveConversations(ctx, f.conversations, f, ready, cancel)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	client, err := ConnectConversations(ctx, Options{StateDir: f.manager.Root(), Config: f.cfg}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var deltas string
	next, err := client.AsideTurn(ctx, req, func(e engine.Event) {
		switch e.Type {
		case engine.TypeAssistantDelta:
			deltas += e.Text
		case engine.TypeAssistant:
			if e.Text != "hello" {
				t.Errorf("unexpected assistant text %q", e.Text)
			}
		default:
			t.Errorf("unexpected event %s", e.Type)
		}
	})
	if deltas != "hello" {
		t.Fatalf("missing live reply: %q %v", deltas, err)
	}
	if err != nil || next.BranchID != first.BranchID || next.Answer != "ok" {
		t.Fatalf("follow-up: %+v %v", next, err)
	}
	if rows, err := f.localRows(ctx); err != nil || len(rows) != 1 {
		t.Fatalf("follow-up created a second branch: %d %v", len(rows), err)
	}
	allArgs, err := os.ReadFile(log)
	if err != nil || strings.Count(string(allArgs), "--fork-session") != 1 || !strings.Contains(string(allArgs), "--resume native-1") {
		t.Fatalf("expected one fork followed by resume of the child: %s %v", allArgs, err)
	}
	f.routes["elsewhere"] = fleetRoute{kind: fleetLocal, engine: "claude", native: "other-parent", cwd: dir}
	f.rows["elsewhere"] = store.Session{}
	req.Key = "elsewhere"
	if _, err := f.asideTurn(ctx, req, nil); err == nil {
		t.Fatal("foreign branch accepted")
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
