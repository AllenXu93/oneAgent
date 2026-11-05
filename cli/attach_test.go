//go:build darwin || linux

package cli

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// captureAttach stands in for handing over the process, so a test can see the command
// instead of becoming it.
type captureAttach struct {
	cwd, bin string
	args     []string
	opened   bool
	calls    int
}

func (c *captureAttach) install(t *testing.T) {
	t.Helper()
	previousExec, previousOpen, previousReady := execProgram, openTerminal, terminalReady
	t.Cleanup(func() { execProgram, openTerminal, terminalReady = previousExec, previousOpen, previousReady })
	execProgram = func(cwd, bin string, args []string) error {
		c.cwd, c.bin, c.args, c.calls = cwd, bin, args, c.calls+1
		return nil
	}
	openTerminal = func(cwd, bin string, args []string) error {
		c.cwd, c.bin, c.args, c.calls, c.opened = cwd, bin, args, c.calls+1, true
		return nil
	}
	terminalReady = func() bool { return true }
}

// attach becomes the session's CLI in the session's directory, and --terminal opens a
// window instead.
func TestAttachTakesOverTheTerminal(t *testing.T) {
	withHome(t)
	h := newHarness(t)
	started := h.run("hello")
	h.waitFor(started.ID, "completed")

	var got captureAttach
	got.install(t)
	if out, code := h.main("attach", "--state-dir", h.state, started.ID); code != 0 {
		t.Fatalf("attach: %d %s", code, out)
	}
	if got.cwd != filepath.Dir(h.fake) || got.bin != h.fake || !slices.Equal(got.args, []string{"--resume", "native-1"}) || got.opened {
		t.Fatalf("attach ran %+v", got)
	}

	got.calls, got.opened = 0, false
	if out, code := h.main("attach", "--terminal", "--state-dir", h.state, started.ID); code != 0 {
		t.Fatalf("attach --terminal: %d %s", code, out)
	}
	if !got.opened || got.calls != 1 {
		t.Fatalf("attach --terminal ran %+v", got)
	}

	// Without a terminal of its own, attach opens a window rather than run a
	// full-screen program into a pipe.
	got.calls, got.opened = 0, false
	terminalReady = func() bool { return false }
	if out, code := h.main("attach", "--state-dir", h.state, started.ID); code != 0 || !got.opened {
		t.Fatalf("attach without a terminal: %d %s, %+v", code, out, got)
	}

	// A collected session is named engine:native_id and runs where its file is.
	got.calls, got.opened = 0, false
	terminalReady = func() bool { return true }
	if out, code := h.main("attach", "--bin", h.fake, "--state-dir", h.state, "claude:abc"); code != 0 {
		t.Fatalf("attach collected: %d %s", code, out)
	}
	if got.cwd != "/work/app" || got.bin != h.fake || !slices.Equal(got.args, []string{"--resume", "abc"}) {
		t.Fatalf("attach collected ran %+v", got)
	}
}

// A session a worker still owns is refused, so two writers cannot share one CLI
// session.
func TestAttachRefusesARunningSession(t *testing.T) {
	withHome(t)
	h := newHarness(t)
	var got captureAttach
	got.install(t)
	running := h.run("hang")
	t.Cleanup(func() { h.cli("session", "stop", running.ID) })
	out, code := h.main("attach", "--state-dir", h.state, running.ID)
	if code == 0 || !strings.Contains(out, "already running") || got.calls != 0 {
		t.Fatalf("attach a running session: %d %s, %+v", code, out, got)
	}
	if out, code = h.main("attach", "--state-dir", h.state, "a:claude:s1"); code == 0 || !strings.Contains(out, "owns the session") {
		t.Fatalf("attach a remote address: %d %s", code, out)
	}
	if out, code = h.main("attach", "--state-dir", h.state); code == 0 {
		t.Fatalf("attach without a session: %s", out)
	}
}

func TestShellLineQuotesTheSession(t *testing.T) {
	got := shellLine("/work/it's", "/bin/claude", []string{"--resume", "s 1"})
	want := `cd '/work/it'\''s' && exec '/bin/claude' '--resume' 's 1'`
	if got != want {
		t.Fatalf("line = %s", got)
	}
	if got := appleScriptString(`a "b" \c`); got != `"a \"b\" \\c"` {
		t.Fatalf("applescript = %s", got)
	}
}
