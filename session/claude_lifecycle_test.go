//go:build darwin || linux

package session

import (
	"context"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

func TestStopWhileClaudeIsNotReadingInput(t *testing.T) {
	for _, mode := range []string{"turn", "session"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			h.fake = sharedCLI("claude-wait-without-reading", "#!/bin/sh\nwhile :; do sleep 1; done\n")
			s := h.run(strings.Repeat("large prompt ", 60000))
			active := waitForClaudeProcess(t, h, s.ID)
			t.Cleanup(active.Proc.Kill)
			if mode == "turn" {
				result, err := h.manager.Cancel(context.Background(), s.ID, active.ID)
				if err != nil || result.Status != StatusCancelled {
					t.Fatalf("cancel = %+v, %v", result, err)
				}
				h.waitFor(s.ID, StatusCompleted)
			} else {
				stopped, err := h.manager.Stop(context.Background(), s.ID)
				if err != nil || stopped.Status != StatusCancelled || stopped.Active != nil {
					t.Fatalf("stop = %+v, %v", stopped, err)
				}
			}
			if active.Proc.Alive() {
				t.Fatal("Claude still running after stop")
			}
		})
	}
}

func TestSessionContinuesAfterClaudeDies(t *testing.T) {
	for _, takeover := range []bool{false, true} {
		name := map[bool]string{false: "original worker", true: "after worker crash"}[takeover]
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			s := h.run("hang")
			active := waitForClaudeProcess(t, h, s.ID)
			t.Cleanup(active.Proc.Kill)
			if takeover {
				h.killWorker(s.ID)
			}
			if err := syscall.Kill(active.Proc.PID, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			finished := h.waitFor(s.ID, StatusIncomplete)
			if finished.Active != nil || finished.IncompleteReason != store.ReasonInterrupted {
				t.Fatalf("ended session = %+v", finished)
			}
			result := (&worker{root: h.state, id: s.ID}).savedTurn(active.ID)
			if result == nil || result.ErrorKind != ErrorKindInterrupted {
				t.Fatalf("saved result = %+v", result)
			}
			if sent, err := h.send(s.ID, "after kill"); err != nil || sent.TurnID == active.ID || sent.Mode == "steered" {
				t.Fatalf("send after crash = %+v, %v", sent, err)
			}
			h.waitFor(s.ID, StatusCompleted)
		})
	}
}

func waitForClaudeProcess(t *testing.T, h *harness, id string) ActiveTurn {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		current, err := readSession(h.state, id)
		if err != nil {
			t.Fatal(err)
		}
		if current.Active != nil && current.Active.Proc != (engine.Proc{}) {
			return *current.Active
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Claude process not recorded")
	return ActiveTurn{}
}
