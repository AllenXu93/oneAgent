//go:build darwin || linux

// Package cli is the oneagent command line: it parses flags, calls the session, fleet
// and daemon packages, and prints what they return. It holds no logic of its own, so
// anything a command can do, a program can do by calling those packages.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"runtime/debug"
	"strings"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

const helpFormat = `oneagent — manage Agent CLI sessions (macOS/Linux)

  oneagent new --engine %s [--cwd DIR] [--model M] [--effort E] [--resume ID [--force]]
               [--from S] [--name NAME] [--bin PATH] [--approval bypass]
               (TEXT | --prompt-file PATH)

  oneagent session list [--all | --remote [--machine M]] [--managed] [--active]
                        [--cwd DIR] [--engine NAME] [--limit N]
  oneagent session search [--remote [--machine M]] [--cwd DIR] [--engine NAME]
                          [--limit N] QUERY
  oneagent session show [--remote] S
  oneagent session read [--remote] [--after CURSOR] [--chat | --full | --raw] [--limit N] S
  oneagent session follow [--all | --after CURSOR] [--chat | --full] [--json [--raw]] [--timeout 5m] S
  oneagent session wait [--timeout 5m] S
  oneagent session send [--machine M] [--model M] [--effort E] S TEXT
  oneagent session set [--model M] [--effort E] S
  oneagent session compact [--machine M] S
  oneagent session stop [--machine M] S

  oneagent cli list [--all] [--check] [--remote --machine M]
  oneagent cli install [--dry-run] NAME
  oneagent cli upgrade [--dry-run] [NAME]
  oneagent cli models NAME
  oneagent cli usage [NAME]

  oneagent daemon
  oneagent sync
  oneagent version

read prints the conversation; --full adds thinking and tool input and output, --raw prints the
stored events as JSON. All three keep the most recent --limit entries (50 by default,
0 for all). With --after they show everything after the cursor, and --limit is refused.
follow previews each message (12 lines or 800 characters) and starts at the last user message;
--all starts at the beginning.
--effort is one scale for every CLI: off, minimal, low, medium, high, xhigh, max. Without it the CLI
uses its default. An unsupported level maps down to the nearest one, or up when there is none below;
off fails when unsupported. Codex has no max and runs xhigh instead.
compact runs after the current turn; the result is a notice event in the transcript.
set and send with --model or --effort take effect from the next turn; send does not inject them into
a running turn and answers queued.
list merges the sessions oneagent runs with those collected on this machine, newest first,
20 rows by default; --all shows a longer history, --limit sets the number, --active keeps
sessions running or waiting for an answer and --managed only those oneagent started. --cwd keeps a directory and
everything below it, --engine one CLI. It collects once when no daemon is running. show and
read take engine:native_id for a collected session.
search looks without case through session titles, message text and tool output; it takes the
same --cwd and --engine filters, and --remote searches the shared database.
--remote reads the shared database; S is machine:engine:native_id.
Without [database] the daemon only syncs to the local store; with it, it also uploads and keeps
retrying when the database is unreachable. sync collects and uploads once.
--machine runs the command on that machine's daemon; S is a managed id; new needs --cwd and rejects --bin.
new --from S opens a new session with S's conversation as context, so another engine can carry on;
only the conversation is copied, capped at 200 messages or 32 KiB, and it cannot be combined with --resume.

Every command accepts --json, --state-dir DIR and --config PATH; options come before positional arguments.
Put task text that starts with - after --.
`

const sessionHelp = `oneagent session — manage sessions

  list     list recent sessions (--all for history; --active, --managed, --cwd, --engine, --remote)
  search   find sessions by text in titles, messages and tool output
  show     show one session
  read     print a transcript (--chat default, --full, --raw; --limit N)
  follow   stream a transcript until the session ends
  wait     wait for the end and print the last reply
  send     send a message and print its receipt
  set      change the model or effort for the next turn
  compact  compact the context after this turn
  stop     stop the session

Run "oneagent help" for the full command reference.
`

const cliHelp = `oneagent cli — manage the Agent CLIs

  list     list installed CLIs (--all includes the missing ones; --check looks up latest versions)
  install  install one
  upgrade  upgrade one, or all installed ones
  models   list the models a CLI offers
  usage    show subscription usage

Run "oneagent help" for the full command reference.
`

func help() string {
	return fmt.Sprintf(helpFormat, strings.Join(engine.IDs(), "|"))
}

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
// arguments after its own subcommand.
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, help())
		return 0
	}
	command, rest := args[0], args[1:]
	if command == "help" || command == "--help" || command == "-h" {
		fmt.Fprint(stdout, help())
		return 0
	}
	opts := &options{}
	var err error
	switch command {
	case "new":
		err = newCommand(rest, opts, stdout, stderr)
	case "session":
		err = sessionCommand(rest, opts, stdout, stderr)
	case "cli":
		err = cliCommand(rest, opts, stdout, stderr)
	case "daemon":
		err = daemonCommand(rest, opts, stderr)
	case "sync":
		err = syncCommand(rest, opts, stdout, stderr)
	case "version":
		fmt.Fprintln(stdout, version())
	case "__worker":
		err = workerCommand(rest, opts, stderr)
	default:
		err = fmt.Errorf("unknown command %q; run oneagent help", command)
	}
	if errors.Is(err, flag.ErrHelp) {
		switch command {
		case "session":
			fmt.Fprint(stdout, sessionHelp)
		case "cli":
			fmt.Fprint(stdout, cliHelp)
		default:
			fmt.Fprint(stdout, help())
		}
		return 0
	}
	if err != nil {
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
	return 0
}

func newFlags(name string, opts *options) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.StringVar(&opts.state, "state-dir", "", "state directory")
	fs.StringVar(&opts.config, "config", "", "config file")
	fs.BoolVar(&opts.json, "json", false, "compact JSON output")
	return fs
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
