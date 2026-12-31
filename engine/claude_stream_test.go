package engine

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func claudeForTest(t *testing.T) Driver {
	t.Helper()
	d, err := Lookup("claude")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// start runs a turn and returns once Claude has printed something.
func startAndWait(t *testing.T, h *harness, req Request) (*Turn, *outcome) {
	t.Helper()
	o := &outcome{}
	seen := make(chan struct{}, 1)
	turn, err := h.driver.Start(context.Background(), req, o.sink(func() {
		select {
		case seen <- struct{}{}:
		default:
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-seen:
	case <-time.After(10 * time.Second):
		t.Fatal("the CLI printed nothing")
	}
	return turn, o
}

// A message sent while the turn runs joins it, and the turn ends at the result that
// answers it. Attached and managed modes both do this.
func TestClaudeSteerJoinsTheRunningTurn(t *testing.T) {
	for _, managed := range []bool{false, true} {
		name := map[bool]string{false: "attached", true: "managed"}[managed]
		t.Run(name, func(t *testing.T) {
			if managed && runtime.GOOS == "windows" {
				t.Skip("managed mode is macOS and Linux only")
			}
			h := newHarness(t, claudeForTest(t), "steer")
			turn, _ := startAndWait(t, h, h.request(managed))
			if turn.Steer == nil {
				t.Fatal("no Steer")
			}
			if err := turn.Steer(context.Background(), "go left"); err != nil {
				t.Fatal(err)
			}
			result := waitResult(t, turn)
			if result.Err != nil || result.Output != "answer with go left" {
				t.Fatalf("result = %+v", result)
			}
			if result.NativeID != fakeNewID {
				t.Fatalf("NativeID = %q", result.NativeID)
			}
			args := h.logged()
			for _, want := range []string{`"--input-format" "stream-json"`, `"--replay-user-messages"`} {
				if !strings.Contains(args, want) {
					t.Fatalf("%q missing from:\n%s", want, args)
				}
			}
			if err := turn.Steer(context.Background(), "late"); err == nil {
				t.Fatal("steering a finished turn succeeded")
			}
		})
	}
}

func TestClaudeSteerImages(t *testing.T) {
	h := newHarness(t, claudeForTest(t), "steer")
	turn, _ := startAndWait(t, h, h.request(false))
	path := filepath.Join(t.TempDir(), "sample.png")
	if err := turn.SteerImages(context.Background(), "look", []string{path}); err == nil {
		t.Fatal("missing image silently dropped")
	}
	if err := os.WriteFile(path, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := turn.SteerImages(context.Background(), "look", []string{path}); err != nil {
		t.Fatal(err)
	}
	if result := waitResult(t, turn); result.Err != nil {
		t.Fatal(result.Err)
	}
	log := h.logged()
	for _, want := range []string{`"text":"look"`, `"type":"image"`, `"media_type":"image/png"`, `"data":"YWJj"`} {
		if !strings.Contains(log, want) {
			t.Fatalf("missing %s in %s", want, log)
		}
	}
}

// A result that comes before Claude took a steer does not end the turn: the steer
// starts another one, and its result does.
func TestClaudeTurnWaitsForSteersToBeTaken(t *testing.T) {
	h := newHarness(t, claudeForTest(t), "late")
	turn, _ := startAndWait(t, h, h.request(false))
	if err := turn.Steer(context.Background(), "one more thing"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	result := waitResult(t, turn)
	if result.Err != nil || result.Output != "second answer to one more thing" {
		t.Fatalf("result = %+v", result)
	}
}

// A worker that takes over a running turn can still steer it, and counts the messages
// the first worker sent.
func TestClaudeSteerAfterTakeover(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("managed mode is macOS and Linux only")
	}
	h := newHarness(t, claudeForTest(t), "late")
	req := h.request(true)
	first, o := startAndWait(t, h, req)
	// The first worker sends a steer, then is killed: its turn only reaps the process.
	if err := first.Steer(context.Background(), "from the first worker"); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	req.Adopt, req.Resume = &o.procs[0], o.natives[0]
	o.mu.Unlock()
	adopted, err := h.driver.Start(context.Background(), req, Sink{})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(h.gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	// The first result does not end the turn for the new worker either, because the
	// saved count says a steer is outstanding.
	result := waitResult(t, adopted)
	waitResult(t, first)
	if result.Err != nil || result.Output != "second answer to from the first worker" {
		t.Fatalf("result = %+v", result)
	}
	data, err := os.ReadFile(filepath.Join(req.Dir, "sent"))
	if err != nil || strings.Count(string(data), "\n") != 2 {
		t.Fatalf("sent = %q, %v", data, err)
	}
}

// Claude's own exit after the result is the stop that was asked for, not a failure.
func TestClaudeStopAfterResultIsNotAnError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("managed mode is macOS and Linux only")
	}
	h := newHarness(t, claudeForTest(t), "ok")
	o := h.run(h.request(true))
	if o.result.Err != nil || o.result.Output != fakeReply {
		t.Fatalf("result = %+v", o.result)
	}
	// The worker is told a steer cannot go in once the turn is over.
	if err := o.turn.Steer(context.Background(), "x"); err == nil {
		t.Fatal("steer accepted after the result")
	}
}

func TestClaudeFailureFinishesWhenSteerIsNeverEchoed(t *testing.T) {
	h := newHarness(t, claudeForTest(t), "failed-steer")
	turn, _ := startAndWait(t, h, h.request(false))
	if err := turn.Steer(context.Background(), "try again"); err != nil {
		t.Fatal(err)
	}
	result := waitResult(t, turn)
	if result.Err == nil || result.Err.Error() != "upstream 502" {
		t.Fatalf("result = %+v", result)
	}
}
