//go:build darwin || linux

// Package cli is the oneagent command line: it parses flags, calls the session, fleet
// and daemon packages, and prints what they return. It holds no logic of its own, so
// anything a command can do, a program can do by calling those packages.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime/debug"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// options are the flags every command accepts. newRoot binds them once per call.
type options struct {
	state  string
	config string
	json   bool
}

// SelfArgs is what comes before a command when this program runs itself. A host that
// embeds oneagent as a subcommand sets it once at startup, for example to
// []string{"agent"} when it passes "myhost agent ..." to Main.
var SelfArgs []string

// OpenStore connects to the shared database for the daemon, --remote and --machine.
// The oneagent command sets it to Postgres. Keeping this a variable means a host that
// embeds this package does not link a database driver.
var OpenStore func(ctx context.Context, url string) (store.Store, error)

func selfArgs(args ...string) []string {
	return append(append([]string{}, SelfArgs...), args...)
}

// newManager opens the state directory. Only run needs the config file.
func newManager(opts *options, withConfig bool) (*session.Manager, error) {
	managerOptions := session.Options{StateDir: opts.state, WorkerArgs: selfArgs("__worker")}
	if withConfig {
		cfg, err := config.Load(opts.config)
		if err != nil {
			return nil, err
		}
		managerOptions.Config = cfg
	}
	return session.NewManager(managerOptions)
}

// Main runs the CLI and returns the process exit code. A host calls it with the
// arguments after its own subcommand. The command tree is rebuilt on every call, so
// a host can run Main more than once in a process.
func Main(args []string, stdout, stderr io.Writer) int {
	opts := &options{}
	root := newRoot(opts)
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)
	err := root.Execute()
	if err == nil {
		return 0
	}
	var status exitStatus
	if errors.As(err, &status) {
		if status.msg != "" {
			fmt.Fprintln(stderr, "error:", status.msg)
		}
		return status.code
	}
	if opts.json {
		_ = json.NewEncoder(stderr).Encode(map[string]string{"error": err.Error()})
	} else {
		fmt.Fprintln(stderr, "error:", err)
	}
	return 1
}

func output(value any, opts *options, stdout io.Writer) error {
	enc := json.NewEncoder(stdout)
	if !opts.json {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(value)
}

func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "oneagent unknown"
	}
	text := "oneagent " + info.Main.Version
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			text += " " + setting.Value
		}
	}
	return text
}
