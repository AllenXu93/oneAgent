//go:build darwin || linux

package engine

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// OpenInTerminal runs bin args in a new terminal window, in cwd. The terminal
// starts the CLI with the agent environment, so the markers oneagent adds for
// its own runs do not leak into it. On macOS it prefers iTerm2 when it is
// installed, and falls back to Terminal.app.
func OpenInTerminal(cwd, bin string, args []string) error {
	line := shellLine(cwd, bin, args)
	if runtime.GOOS == "darwin" {
		if iterm2Available() {
			return exec.Command("osascript", "-e", itermScript(line)).Run()
		}
		return exec.Command("osascript", "-e", terminalScript(line)).Run()
	}
	for _, candidate := range [][]string{
		{"x-terminal-emulator", "-e", "sh", "-c", line},
		{"gnome-terminal", "--", "sh", "-c", line},
		{"konsole", "-e", "sh", "-c", line},
		{"xterm", "-e", "sh", "-c", line},
	} {
		if _, err := exec.LookPath(candidate[0]); err != nil {
			continue
		}
		cmd := exec.Command(candidate[0], candidate[1:]...)
		cmd.Env = AgentEnv()
		if err := cmd.Start(); err != nil {
			return err
		}
		// The terminal emulator may outlive this call; wait so it is reaped
		// instead of staying a zombie in the host.
		go func() { _ = cmd.Wait() }()
		return nil
	}
	return errors.New("no terminal program found; run attach inside a terminal")
}

// iterm2Available reports whether iTerm2 is installed in one of the places it
// usually lives. Someone can put it elsewhere, but these cover the common
// installs; a miss only falls back to Terminal.app.
func iterm2Available() bool {
	paths := []string{"/Applications/iTerm.app", "/System/Applications/iTerm.app"}
	if home, err := os.UserHomeDir(); err == nil {
		paths = append(paths, filepath.Join(home, "Applications", "iTerm.app"))
	}
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

// terminalScript opens line in Apple's Terminal.app.
func terminalScript(line string) string {
	return "tell application \"Terminal\"\nactivate\ndo script " + appleScriptString(line) + "\nend tell"
}

// itermScript opens line in a new iTerm2 window.
func itermScript(line string) string {
	return "tell application \"iTerm2\"\n" +
		"activate\n" +
		"tell (create window with default profile)\n" +
		"tell current session\n" +
		"write text " + appleScriptString(line) + "\n" +
		"end tell\n" +
		"end tell\n" +
		"end tell"
}

// shellLine is what a fresh shell runs: go to the session's directory and become
// the CLI, so closing the CLI closes the window.
func shellLine(cwd, bin string, args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = shellQuote(arg)
	}
	return "cd " + shellQuote(cwd) + " && exec " + shellQuote(bin) + " " + strings.Join(quoted, " ")
}

// shellQuote makes one word safe inside a POSIX shell command.
func shellQuote(word string) string {
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

// appleScriptString writes s as an AppleScript string literal.
func appleScriptString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}
