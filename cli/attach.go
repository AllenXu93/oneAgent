//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/store"
)

// These are variables so a test can observe what attach would run instead of handing
// the test process to a CLI.
var (
	// execProgram replaces this process with the CLI.
	execProgram = func(cwd, bin string, args []string) error {
		if err := os.Chdir(cwd); err != nil {
			return err
		}
		return syscall.Exec(bin, append([]string{bin}, args...), engine.AgentEnv())
	}
	// openTerminal gives the CLI to a new terminal window.
	openTerminal = openInTerminal
	// terminalReady reports whether this process has a terminal to give away. Without
	// one, attach opens a new window rather than run a full-screen program into a pipe.
	terminalReady = func() bool { return isTTY(os.Stdin) && isTTY(os.Stdout) }
)

// attachCommand hands the terminal to the session's own CLI. The conversation stays the
// CLI's: the file it appends to is the one this tool collects.
func attachCommand(opts *options) *cobra.Command {
	var terminal bool
	var bin string
	cmd := &cobra.Command{
		Use:   "attach S",
		Short: "hand this terminal to the session's own CLI",
		Long: "hand this terminal to the session's own CLI, in the session's directory\n\n" +
			"When Claude Code lists the session as a live background job the command is\n" +
			"claude attach; otherwise it is the CLI's interactive resume: claude --resume,\n" +
			"codex resume, pi --session or agy --conversation. This process is replaced, or\n" +
			"a new terminal window opens with --terminal, which is also what happens when\n" +
			"there is no terminal. A managed session that is still running is refused.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target, err := attachTargetOf(cmd.Context(), args[0], bin, opts, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			driver, err := engine.Lookup(target.engine)
			if err != nil {
				return err
			}
			attacher, ok := driver.(engine.Attacher)
			if !ok {
				return fmt.Errorf("%s has no interactive program to attach to", target.engine)
			}
			binPath, err := engine.Binary(driver, target.binary)
			if err != nil {
				return err
			}
			argv, err := attacher.AttachArgs(cmd.Context(), binPath, target.nativeID)
			if err != nil {
				return err
			}
			if terminal || !terminalReady() {
				return openTerminal(target.cwd, binPath, argv)
			}
			return execProgram(target.cwd, binPath, argv)
		},
	}
	cmd.Flags().BoolVar(&terminal, "terminal", false, "open a new terminal window instead of this one")
	cmd.Flags().StringVar(&bin, "bin", "", "the CLI to run (default: the one the session used)")
	return cmd
}

// attachTarget is the part of a session that attach needs: which CLI owns the native
// session, where it runs, and which program to hand the terminal to.
type attachTarget struct {
	engine   string
	nativeID string
	cwd      string
	// binary is the session's own binary, or empty to use the engine's command. The
	// --bin flag wins.
	binary string
}

// attachTargetOf finds a managed session by ID, or a collected one by
// engine:native_id. Attaching happens where the session's files are, so a remote
// address is refused.
func attachTargetOf(ctx context.Context, name, bin string, opts *options, stderr io.Writer) (attachTarget, error) {
	if _, err := store.ParseRef(name); err == nil {
		return attachTarget{}, errors.New("attach runs on the machine that owns the session; run it there")
	}
	manager, err := newManager(opts, false)
	if err != nil {
		return attachTarget{}, err
	}
	if store.IsLocalRef(name) {
		ref, err := store.ParseLocalRef(name)
		if err != nil {
			return attachTarget{}, err
		}
		_, db, err := openLocal(opts, stderr)
		if err != nil {
			return attachTarget{}, err
		}
		defer db.Close()
		row, err := fleet.Get(ctx, db, ref)
		if err != nil {
			return attachTarget{}, err
		}
		// The row may be a managed session seen through its native ID, so the same
		// one-writer check applies.
		if err = manager.NativeInUse(row.Engine, row.NativeID); err != nil {
			return attachTarget{}, err
		}
		return attachTarget{engine: row.Engine, nativeID: row.NativeID, cwd: row.CWD, binary: bin}, nil
	}
	found, err := manager.Get(ctx, name)
	if err != nil {
		return attachTarget{}, err
	}
	// A session still starting has no native ID yet, but it is running all the same.
	if err = manager.NativeInUse(found.Engine, found.NativeID); err != nil {
		return attachTarget{}, err
	}
	if found.NativeID == "" {
		return attachTarget{}, fmt.Errorf("session %s has no native session to attach to yet", found.ID)
	}
	return attachTarget{
		engine: found.Engine, nativeID: found.NativeID, cwd: found.CWD,
		binary: firstNonEmpty(bin, found.Binary),
	}, nil
}

// openInTerminal runs the CLI in a new terminal window, on the session's directory.
func openInTerminal(cwd, bin string, args []string) error {
	line := shellLine(cwd, bin, args)
	if runtime.GOOS == "darwin" {
		script := "tell application \"Terminal\"\nactivate\ndo script " + appleScriptString(line) + "\nend tell"
		return exec.Command("osascript", "-e", script).Run()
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
		// The terminal starts the CLI with the environment inherited from here, so the
		// markers oneagent adds for its own run must not leak into it.
		cmd.Env = engine.AgentEnv()
		return cmd.Start()
	}
	return errors.New("no terminal program found; run attach inside a terminal")
}

// shellLine is what a fresh shell runs: go to the session's directory and become the
// CLI, so closing the CLI closes the window.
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
