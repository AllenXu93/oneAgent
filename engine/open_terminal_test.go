//go:build darwin || linux

package engine

import (
	"strings"
	"testing"
)

// The shell line is what a fresh terminal window runs: it must quote the session's
// directory, the binary and each argument so none of them can inject a command.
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

// The two macOS scripts hand the command to their own app and keep the line
// intact through AppleScript escaping.
func TestTerminalScripts(t *testing.T) {
	line := shellLine("/work/it's", "/bin/claude", []string{"--resume", "s 1"})
	if got := terminalScript(line); !strings.Contains(got, `tell application "Terminal"`) ||
		!strings.Contains(got, "do script "+appleScriptString(line)) {
		t.Fatalf("terminal script = %s", got)
	}
	if got := itermScript(line); !strings.Contains(got, `tell application "iTerm2"`) ||
		!strings.Contains(got, "write text "+appleScriptString(line)) {
		t.Fatalf("iterm script = %s", got)
	}
}
