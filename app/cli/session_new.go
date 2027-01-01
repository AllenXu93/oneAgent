//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

func newCommand(opts *options) *cobra.Command {
	var params session.RunParams
	var approval, promptFile, from, machine, serviceTier string
	var fast bool
	var envFlags, imageFlags, labelFlags []string
	cmd := &cobra.Command{
		Use:   "new (TEXT | --prompt-file PATH)",
		Short: "start a session",
		Long:  "start a session\n\nPut task text that starts with - after --.",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
			if approval == "bypass" && (machine != "" || params.Settings.NoTools) {
				return errors.New("--approval bypass requires a local session with tools")
			}
			if approval != "default" {
				if machine != "" && approval != "interactive" {
					return errors.New("only default and interactive approval are available remotely")
				}
				if params.Settings.NoTools && approval != "no-tools" {
					return errors.New("--approval conflicts with --no-tools")
				}
				if err := params.Settings.SetApproval(params.Engine, approval); err != nil {
					return err
				}
			}
			// Choosing a point implies the fork it belongs to.
			params.Fork = params.Fork || params.ForkAt != ""
			prompt, err := readPrompt(args, promptFile)
			if err != nil {
				return err
			}
			params.Turn.Prompt = prompt
			tier, err := resolveCodexServiceTier(serviceTier, fast)
			if err != nil {
				return err
			}
			params.Turn.ServiceTier = tier
			env, err := parseEnv(envFlags)
			if err != nil {
				return err
			}
			params.Settings.Env = env
			params.Turn.Images = imageFlags
			labels, err := parseLabels(labelFlags)
			if err != nil {
				return err
			}
			params.Settings.Labels = labels
			if from != "" && params.Resume != "" {
				return errors.New("--from and --resume cannot be combined: importing starts a new native session")
			}
			if from != "" && machine != "" {
				return errors.New("--from reads this machine's sessions; it cannot be combined with --machine")
			}
			if machine != "" {
				if len(env) > 0 {
					return errors.New("--env cannot be combined with --machine: environment values cannot cross the database")
				}
				if len(labels) > 0 || len(imageFlags) > 0 || params.Settings.SystemPrompt != "" || params.Settings.NoTools {
					return errors.New("--label, --image, --system-prompt and --no-tools cannot be combined with --machine")
				}
				if err = params.Validate(); err != nil {
					return err
				}
				if params.Bin != "" {
					return errors.New("--machine cannot be combined with --bin: the other machine runs the CLI on its PATH")
				}
				if params.CreateWorkspace != "" && !filepath.IsAbs(params.CWD) {
					return errors.New("--create-workspace with --machine needs --cwd, an absolute path on the other machine")
				}
				if params.Workspace == "" && params.CreateWorkspace == "" && !filepath.IsAbs(params.CWD) {
					return errors.New("--machine needs --cwd, an absolute path on the other machine")
				}
				command := store.Command{
					Kind: "run", Interactive: params.Settings.Interactive, Engine: params.Engine, CWD: params.CWD, Model: params.Settings.Model, Effort: params.Settings.Effort,
					ServiceTier: params.Turn.ServiceTier,
					Resume:      params.Resume, Fork: params.Fork, ForkAt: params.ForkAt, Force: params.Force, Name: params.Name, Prompt: prompt,
					Workspace: params.Workspace, CreateWorkspace: params.CreateWorkspace, Worktree: params.Worktree,
				} // Kind is the cross-machine protocol and stays "run".
				if opts.json {
					return dispatch(machine, command, opts, stdout)
				}
				var started session.Session
				if err := dispatchValue(machine, command, opts, &started); err != nil {
					return err
				}
				fmt.Fprintln(stdout, started.ID)
				return nil
			}
			manager, err := newManager(opts, true)
			if err != nil {
				return err
			}
			if from != "" {
				events, err := importEvents(from, manager, opts, stderr)
				if err != nil {
					return err
				}
				params.Import = &session.ImportSpec{From: from, Events: events}
			}
			started, err := manager.Run(context.Background(), params)
			if err != nil {
				return err
			}
			// new only launches: the text output is the id, so it can be used as
			// id=$(oneagent new ...). Progress and results have their own commands.
			id := started.ID
			if params.Resume != "" && !params.Fork {
				c, err := manager.Conversation(cmd.Context(), started.ID)
				if err != nil {
					return err
				}
				id = c.ID
			}
			if opts.json {
				return output(struct {
					session.Session
					ConversationID string `json:"conversation_id"`
				}{withoutEnv(started), id}, opts, stdout)
			}
			fmt.Fprintln(stdout, id)
			return nil
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&params.Engine, "engine", "", strings.Join(engine.IDs(), "|"))
	flags.StringVar(&params.CWD, "cwd", "", "working directory")
	flags.StringVar(&params.Workspace, "workspace", "", "start in this named workspace")
	flags.StringVar(&params.CreateWorkspace, "create-workspace", "", "create a workspace from --cwd (or the current directory) and start in it")
	flags.StringVar(&params.Worktree, "worktree", "", "create a git worktree of the workspace and start in it")
	flags.StringVar(&params.Settings.Model, "model", "", "model for the first turn")
	flags.StringVar(&params.Settings.Effort, "effort", "", "effort for the first turn: "+strings.Join(engine.Efforts, "|"))
	flags.BoolVar(&fast, "fast", false, "use Codex Fast mode (priority service tier) for the first turn")
	flags.StringVar(&serviceTier, "service-tier", "", "Codex speed tier for the first turn: default|priority (aliases: standard|fast)")
	flags.StringVar(&params.Resume, "resume", "", "continue the CLI's own session by its native ID")
	flags.BoolVar(&params.Fork, "fork", false, "branch the resumed session instead of continuing it")
	flags.StringVar(&params.ForkAt, "fork-at", "", "branch at this point instead of the end: a native message ID, or a turn of the resumed session (claude; implies --fork)")
	flags.StringVar(&params.Name, "name", "", "name; also shown in the CLI itself (claude, pi)")
	flags.StringVar(&params.Bin, "bin", "", "CLI binary (default: the CLI on PATH)")
	flags.StringVar(&approval, "approval", "default", "default, interactive, no-tools or bypass (unsafe: skip permissions for this local session, including later turns)")
	flags.StringVar(&promptFile, "prompt-file", "", "file with the task text")
	flags.StringVar(&from, "from", "", "open with the conversation of this session (ID or engine:native_id)")
	flags.StringVar(&machine, "machine", "", "run on that machine's daemon")
	flags.StringArrayVar(&envFlags, "env", nil, "environment for every turn: NAME=VALUE (repeatable)")
	flags.StringVar(&params.Settings.SystemPrompt, "system-prompt", "", "system prompt for every turn (claude, codex, pi)")
	flags.StringArrayVar(&imageFlags, "image", nil, "image for the first turn, by path (repeatable)")
	flags.BoolVar(&params.Settings.NoTools, "no-tools", false, "answer without running tools")
	flags.StringArrayVar(&labelFlags, "label", nil, "label for the session: NAME=VALUE (repeatable)")
	flags.BoolVar(&params.Force, "force", false, "resume even if the native session was just written")
	// Flags end at TEXT, so a task that starts with - needs -- rather than being
	// taken for an option.
	flags.SetInterspersed(false)
	return cmd
}

// importEvents reads the conversation a new session opens with: the chat view of a
// managed session, or of a session collected on this machine.
func importEvents(name string, manager *session.Manager, opts *options, stderr io.Writer) ([]engine.Event, error) {
	ctx := context.Background()
	if !store.IsLocalRef(name) {
		got, err := manager.Read(ctx, session.ReadParams{ID: name, View: session.ViewChat})
		return got.Events, err
	}
	ref, err := store.ParseLocalRef(name)
	if err != nil {
		return nil, err
	}
	_, db, err := openLocal(opts, stderr)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	got, err := fleet.Read(ctx, db, fleet.ReadParams{Ref: ref, View: session.ViewChat})
	return got.Events, err
}

func readPrompt(args []string, file string) (string, error) {
	switch {
	case file != "" && len(args) != 0:
		return "", errors.New("pass either the task text or --prompt-file, not both")
	case file != "":
		f, err := os.Open(file)
		if err != nil {
			return "", err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, session.MaxText+1))
		return string(data), err
	case len(args) == 1:
		return args[0], nil
	}
	return "", errors.New("exactly one piece of task text is required")
}
