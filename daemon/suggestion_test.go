//go:build darwin || linux

package daemon

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPromptSuggestionSocket(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_CODEX", bin)
	t.Setenv("FAKE_ARGS", filepath.Join(dir, "calls"))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	f, _ := newTestFleet(t, nil)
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
	s, err := client.NewSession(ctx, FleetNewSession{Engine: "codex", Dir: dir, Text: "slow", PromptSuggestions: true, RequestID: "suggestion_create_1"})
	if err != nil {
		t.Fatal(err)
	}
	id := s.ManagedID
	defer func() { _, _ = f.manager.Stop(ctx, id) }()
	for i := 0; i < 2; i++ {
		if i == 1 {
			s, err = client.Send(ctx, FleetSend{Key: s.Key, Text: "slow", PromptSuggestions: true, RequestID: "suggestion_send_2"})
			if err != nil {
				t.Fatal(err)
			}
		}
		got, err := client.PromptSuggestion(ctx, s.Key, s.TurnID)
		if err != nil || got != "检查下一步" {
			t.Fatalf("turn %+v: %q, %v", s, got, err)
		}
	}
}
