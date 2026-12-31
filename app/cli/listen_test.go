//go:build darwin || linux

package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

func TestSessionListenRequiresAgentEnvironment(t *testing.T) {
	t.Setenv("ONEAGENT_SESSION_ID", "")
	for _, command := range []string{"listen", "watch"} {
		var out, stderr bytes.Buffer
		code := Main([]string{"session", command, "1234567890abcdef12345678"}, &out, &stderr)
		if code == 0 || !strings.Contains(stderr.String(), "ONEAGENT_SESSION_ID") {
			t.Fatalf("%s: %d, %s", command, code, stderr.String())
		}
	}
}

func TestSessionListenUsesInjectedStateAndDeliversViaDaemon(t *testing.T) {
	h := newHarness(t)
	listener := h.run("listener")
	h.waitFor(listener.ID, "completed")
	target := h.run("fail")
	h.waitFor(target.ID, "failed")
	t.Setenv("ONEAGENT_SESSION_ID", listener.ID)
	t.Setenv("ONEAGENT_STATE_DIR", h.state)
	out, code := h.main("session", "listen", "--json", target.ID)
	if code != 0 || !strings.Contains(out, target.ID) || !strings.Contains(out, listener.ID) {
		t.Fatalf("registration: %d %s", code, out)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		got := h.transcript(listener.ID)
		for _, event := range got.Events {
			if event.Type == engine.TypeUser && strings.Contains(event.Text, "status: failed") && strings.Contains(event.Text, target.ID) {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("daemon did not deliver the notification")
}
