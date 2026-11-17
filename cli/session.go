//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/AllenXu93/oneAgent/daemon"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// sessionCommand is the group of commands that act on one session or list them.
func sessionCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "session",
		Short: "list, inspect and control sessions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(
		listCommand(opts),
		searchCommand(opts),
		showCommand(opts),
		readCommand(opts),
		followCommand(opts),
		waitCommand(opts),
		listenCommand(opts),
		sendCommand(opts),
		setCommand(opts),
		compactCommand(opts),
		stopCommand(opts),
		archiveCommand(opts, false),
		archiveCommand(opts, true),
	)
	addGroupHelp(cmd)
	return cmd
}

func newCommand(opts *options) *cobra.Command {
	var params session.RunParams
	var approval, promptFile, from, machine string
	var envFlags, imageFlags, labelFlags []string
	cmd := &cobra.Command{
		Use:   "new (TEXT | --prompt-file PATH)",
		Short: "start a session",
		Long:  "start a session\n\nPut task text that starts with - after --.",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
			if approval != "bypass" {
				return fmt.Errorf("approval mode %q is not supported; only bypass is available", approval)
			}
			// Choosing a point implies the fork it belongs to.
			params.Fork = params.Fork || params.ForkAt != ""
			prompt, err := readPrompt(args, promptFile)
			if err != nil {
				return err
			}
			params.Turn.Prompt = prompt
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
					Kind: "run", Engine: params.Engine, CWD: params.CWD, Model: params.Settings.Model, Effort: params.Settings.Effort,
					Resume: params.Resume, Fork: params.Fork, ForkAt: params.ForkAt, Force: params.Force, Name: params.Name, Prompt: prompt,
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
	flags.StringVar(&params.Resume, "resume", "", "continue the CLI's own session by its native ID")
	flags.BoolVar(&params.Fork, "fork", false, "branch the resumed session instead of continuing it (claude, pi)")
	flags.StringVar(&params.ForkAt, "fork-at", "", "branch at this point instead of the end: a native message ID, or a turn of the resumed session (claude; implies --fork)")
	flags.StringVar(&params.Name, "name", "", "name; also shown in the CLI itself (claude, pi)")
	flags.StringVar(&params.Bin, "bin", "", "CLI binary (default: the CLI on PATH)")
	flags.StringVar(&approval, "approval", "bypass", "reserved; bypass is the only mode")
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

func listCommand(opts *options) *cobra.Command {
	var all, managed, archived, remote bool
	var machine, engineName, cwd, workspaceName string
	var labelFlags []string
	var limit int
	cmd := &cobra.Command{
		Use:   "list",
		Short: "list active sessions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
			dir, err := absDir(cwd)
			if err != nil {
				return err
			}
			if machine != "" && !remote {
				return errors.New("--machine needs --remote")
			}
			if engineName != "" {
				if _, err := engine.Lookup(engineName); err != nil {
					return err
				}
			}
			if limit <= 0 {
				return errors.New("--limit must be positive")
			}
			labels, err := parseLabels(labelFlags)
			if err != nil {
				return err
			}
			if len(labels) > 0 && remote {
				return errors.New("--label selects sessions started by oneagent on this machine; it cannot be combined with --remote")
			}
			rows := limit
			if all && !cmd.Flags().Changed("limit") {
				rows = 100
			}
			// Running sessions are what a bare list shows; --all lifts that. --archived
			// is about the archive as a whole, so it does not narrow to running sessions
			// on its own.
			filters := listFilters{
				Active: !all && !archived, Managed: managed, Archived: archived,
				Engine: engineName, CWD: dir, Workspace: workspaceName, Labels: labels,
			}
			if remote {
				return listRemote(machine, rows, filters, all, opts, stdout)
			}
			if filters.Managed {
				manager, err := newManager(opts, false)
				if err != nil {
					return err
				}
				found, total, err := manager.ListMerged(context.Background(), nil, session.ListOptions{
					Limit: rows, Active: filters.Active, Managed: true, Engine: filters.Engine, CWD: filters.CWD,
					Workspace: filters.Workspace, Archived: filters.Archived, Labels: filters.Labels,
				})
				if err != nil {
					return err
				}
				return printSessionRows(found, total, all, filters.Archived, false, "", opts, stdout)
			}
			return listAll(rows, filters, all, opts, stdout, stderr)
		},
	}
	flags := cmd.Flags()
	flags.BoolVar(&all, "all", false, "show every status, not just running sessions")
	flags.BoolVar(&managed, "managed", false, "only sessions started by oneagent")
	flags.BoolVar(&archived, "archived", false, "only sessions that were put away with session archive")
	flags.BoolVar(&remote, "remote", false, "read the database")
	flags.StringVar(&machine, "machine", "", "only this machine (with --remote)")
	flags.StringVar(&engineName, "engine", "", strings.Join(engine.IDs(), "|"))
	flags.StringVar(&cwd, "cwd", "", "only this directory and its subdirectories")
	flags.StringVar(&workspaceName, "workspace", "", "only sessions in this workspace")
	flags.StringArrayVar(&labelFlags, "label", nil, "only sessions with this label: NAME=VALUE (repeatable)")
	flags.IntVar(&limit, "limit", 20, "maximum rows")
	return cmd
}

// absDir turns the empty string into no filter and a relative path into an absolute
// one, so it compares with the absolute CWDs that sessions record.
func absDir(dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	return filepath.Abs(dir)
}

// searchCommand finds sessions by what was said in them. The query is matched without
// case in titles, message text and tool output.
func searchCommand(opts *options) *cobra.Command {
	var remote bool
	var machine, engineName, cwd string
	var limit int
	cmd := &cobra.Command{
		Use:   "search QUERY",
		Short: "find sessions by text in titles, messages and tool output",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
			query := strings.Join(args, " ")
			if strings.TrimSpace(query) == "" {
				return errors.New("search needs something to look for")
			}
			if machine != "" && !remote {
				return errors.New("--machine needs --remote")
			}
			if engineName != "" {
				if _, err := engine.Lookup(engineName); err != nil {
					return err
				}
			}
			if limit <= 0 {
				return errors.New("--limit must be positive")
			}
			dir, err := absDir(cwd)
			if err != nil {
				return err
			}
			if remote {
				return searchRemote(machine, limit, query, engineName, dir, opts, stdout)
			}
			manager, db, err := openLocal(opts, stderr)
			if err != nil {
				return err
			}
			defer db.Close()
			rows, total, err := manager.Search(context.Background(), db, session.SearchOptions{
				Query: query, Engine: engineName, CWD: dir, Limit: limit,
			})
			if err != nil {
				return err
			}
			return printSessionRows(rows, total, false, false, false, "raise --limit to see more", opts, stdout)
		},
	}
	flags := cmd.Flags()
	flags.BoolVar(&remote, "remote", false, "search the database")
	flags.StringVar(&machine, "machine", "", "only this machine (with --remote)")
	flags.StringVar(&engineName, "engine", "", strings.Join(engine.IDs(), "|"))
	flags.StringVar(&cwd, "cwd", "", "only this directory and its subdirectories")
	flags.IntVar(&limit, "limit", 20, "maximum rows")
	return cmd
}

// printSessionRows writes the list table. The first columns are the name, the status and
// the engine; remote rows are named by their full address. hint replaces the default
// note below the table when some rows were left out.
func printSessionRows(rows []store.Session, total int, all, archived, remote bool, hint string, opts *options, stdout io.Writer) error {
	if opts.json {
		return output(rows, opts, stdout)
	}
	hasWorkspace, hasLabels := false, false
	for _, s := range rows {
		hasWorkspace = hasWorkspace || s.Workspace != ""
		hasLabels = hasLabels || len(s.Labels) > 0
	}
	header := []string{"NAME", "STATUS", "ENGINE"}
	if hasWorkspace {
		header = append(header, "WORKSPACE")
	}
	if hasLabels {
		header = append(header, "LABELS")
	}
	header = append(header, "UPDATED", "ID", "CWD")
	var table [][]string
	for _, s := range rows {
		id := ""
		if remote {
			id = s.Address
		}
		if id == "" {
			id = s.Engine + ":" + s.NativeID
		}
		if s.ManagedID != "" {
			id = s.ManagedID
		}
		if !remote && s.ConversationID != "" {
			id = s.ConversationID
		}
		name := shortenWidth(firstNonEmpty(s.Title, id), 40)
		row := []string{name, s.Status, s.Engine}
		if hasWorkspace {
			row = append(row, s.Workspace)
		}
		if hasLabels {
			row = append(row, strings.Join(labelParts(s.Labels), ","))
		}
		row = append(row, s.Updated.Local().Format("01-02 15:04"), id, shortenMiddleWidth(s.CWD, 40))
		table = append(table, row)
	}
	printTable(stdout, header, table)
	if len(rows) == 0 && !all && !archived && hint == "" {
		fmt.Fprintln(stdout, "-- no active sessions; use --all to include finished ones")
	}
	if total > len(rows) {
		if hint != "" {
			fmt.Fprintf(stdout, "-- showing %d of %d sessions; %s\n", len(rows), total, hint)
		} else if all || archived {
			fmt.Fprintf(stdout, "-- showing %d of %d sessions; raise --limit to see more\n", len(rows), total)
		} else {
			fmt.Fprintf(stdout, "-- showing %d of %d sessions; use --all for every status, --managed for sessions started by oneagent\n", len(rows), total)
		}
	}
	return nil
}

func showCommand(opts *options) *cobra.Command {
	var remote bool
	cmd := &cobra.Command{
		Use:   "show S",
		Short: "show one session",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
			id := args[0]
			if remote {
				return showRemote(id, opts, stdout)
			}
			if store.IsLocalRef(id) {
				return showLocal(id, opts, stdout, stderr)
			}
			manager, err := newManager(opts, false)
			if err != nil {
				return err
			}
			found, err := manager.Get(context.Background(), id)
			if err != nil {
				return err
			}
			if err = printSession(found, opts, stdout); err != nil {
				return err
			}
			if !opts.json {
				printSessionUsage(sessionUsageEvents(context.Background(), manager, id), opts, stdout)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&remote, "remote", false, "read the database; S is machine:engine:native_id")
	return cmd
}

func readCommand(opts *options) *cobra.Command {
	var after int64
	var remote, chat, full, raw bool
	var limit int
	cmd := &cobra.Command{
		Use:   "read S",
		Short: "print a transcript",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
			modes := 0
			for _, on := range []bool{chat, full, raw} {
				if on {
					modes++
				}
			}
			if modes > 1 {
				return errors.New("pass only one of --chat, --full, --raw")
			}
			if limit < 0 {
				return errors.New("--limit cannot be negative")
			}
			// next_cursor moves past everything read, so a limit on a page after a cursor would
			// lose what it cut. Paging reads all that is new.
			if cmd.Flags().Changed("after") {
				if cmd.Flags().Changed("limit") && limit > 0 {
					return errors.New("--limit keeps the most recent entries and would skip the rest; it cannot be combined with --after")
				}
				limit = 0
			}
			view := session.ViewChat
			if full {
				view = session.ViewFull
			}
			if raw {
				opts.json = true
			}
			id := args[0]
			if remote {
				return readRemote(id, after, limit, view, raw, opts, stdout)
			}
			var got store.Transcript
			var err error
			if after > 0 && after < daemon.ConversationCursorBase {
				// Old scripts may still have a source-specific cursor.
				if store.IsLocalRef(id) {
					return readLocal(id, after, limit, view, raw, opts, stdout, stderr)
				}
				manager, openErr := newManager(opts, false)
				if openErr != nil {
					return openErr
				}
				got, err = manager.Read(cmd.Context(), session.ReadParams{ID: id, After: after, Tail: limit, View: view, Raw: raw})
			} else {
				client, openErr := localConversations(cmd.Context(), opts)
				if openErr != nil {
					return openErr
				}
				defer client.Close()
				got, err = client.Read(cmd.Context(), daemon.ConversationRead{ID: id, After: after, Tail: limit, View: view, Raw: raw})
			}
			if err != nil {
				return err
			}
			return printTranscript(got, view, opts, stdout)
		},
	}
	flags := cmd.Flags()
	flags.Int64Var(&after, "after", 0, "continue after the last next_cursor")
	flags.BoolVar(&remote, "remote", false, "read the database; S is machine:engine:native_id")
	flags.BoolVar(&chat, "chat", false, "only the conversation (default)")
	flags.BoolVar(&full, "full", false, "everything stored, including thinking and tool input and output")
	flags.BoolVar(&raw, "raw", false, "the stored events as JSON")
	flags.IntVar(&limit, "limit", 50, "show the most recent N entries (0 = all); not with --after")
	return cmd
}

func sendCommand(opts *options) *cobra.Command {
	var machine, model, effort, systemPrompt string
	var envFlags, imageFlags []string
	cmd := &cobra.Command{
		Use:   "send S TEXT",
		Short: "send a message and print its receipt",
		Long:  "send a message and print its receipt\n\nOptions go before S. Everything after S is the message, even text that starts with -.",
		Args: func(cmd *cobra.Command, args []string) error {
			return cobra.ExactArgs(2)(cmd, dropDashAfterID(args))
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			args = dropDashAfterID(args)
			stdout := cmd.OutOrStdout()
			env, err := parseEnv(envFlags)
			if err != nil {
				return err
			}
			params := session.SendParams{
				ID:   args[0],
				Turn: session.TurnSpec{Prompt: args[1], Images: imageFlags, Env: env},
			}
			if model != "" || effort != "" || systemPrompt != "" {
				params.Change = &session.SettingsChange{}
				if model != "" {
					params.Change.Model = &model
				}
				if effort != "" {
					params.Change.Effort = &effort
				}
				if systemPrompt != "" {
					params.Change.SystemPrompt = &systemPrompt
				}
			}
			if err := params.Validate(); err != nil {
				return err
			}
			if machine != "" {
				if len(env) > 0 || len(imageFlags) > 0 || systemPrompt != "" {
					return errors.New("--env, --image and --system-prompt cannot be combined with --machine")
				}
				command := store.Command{Kind: "send", ID: params.ID, Text: params.Turn.Prompt, Model: model, Effort: effort}
				if opts.json {
					return dispatch(machine, command, opts, stdout)
				}
				var sent session.SendResult
				if err := dispatchValue(machine, command, opts, &sent); err != nil {
					return err
				}
				return printReceipt(params.ID, sent.Mode, opts, stdout, sent)
			}
			manager, err := newManager(opts, false)
			if err != nil {
				return err
			}
			params.ID, err = manager.ManagedConversationID(cmd.Context(), params.ID)
			if err != nil {
				return err
			}
			sent, err := manager.Send(cmd.Context(), params)
			if err != nil {
				return err
			}
			return printReceipt(args[0], sent.Mode, opts, stdout, sent)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&machine, "machine", "", "run on that machine's daemon")
	flags.StringVar(&model, "model", "", "switch model from the next turn")
	flags.StringVar(&effort, "effort", "", "switch effort from the next turn: "+strings.Join(engine.Efforts, "|"))
	flags.StringArrayVar(&envFlags, "env", nil, "environment for this turn: NAME=VALUE (repeatable; implies queuing)")
	flags.StringVar(&systemPrompt, "system-prompt", "", "replace the session's system prompt from this message on")
	flags.StringArrayVar(&imageFlags, "image", nil, "image for this turn, by path (repeatable; implies queuing)")
	// Flags end at S, so TEXT may contain anything.
	flags.SetInterspersed(false)
	return cmd
}

// dropDashAfterID removes a -- between S and TEXT. Parsing has already stopped at S, so
// it arrives as an argument, and people write it out of habit before dash-leading text.
func dropDashAfterID(args []string) []string {
	if len(args) == 3 && args[1] == "--" {
		return []string{args[0], args[2]}
	}
	return args
}

func setCommand(opts *options) *cobra.Command {
	var name, model, effort string
	var labelFlags, unlabelFlags []string
	cmd := &cobra.Command{
		Use:   "set S",
		Short: "change the name, model, effort or labels for the next turn",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			labels, err := parseLabels(labelFlags)
			if err != nil {
				return err
			}
			if labels == nil {
				labels = map[string]string{}
			}
			for _, key := range unlabelFlags {
				if key == "" {
					return errors.New("--unlabel needs a label name")
				}
				labels[key] = ""
			}
			if len(labels) == 0 {
				labels = nil
			}
			manager, err := newManager(opts, false)
			if err != nil {
				return err
			}
			id, err := manager.ManagedConversationID(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			changed, err := manager.Set(cmd.Context(), session.SetParams{
				ID: id, Name: name, Model: model, Effort: effort, Labels: labels,
			})
			if err != nil {
				return err
			}
			return printSession(changed, opts, cmd.OutOrStdout())
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&name, "name", "", "new name for the session")
	flags.StringVar(&model, "model", "", "model for the next turn")
	flags.StringVar(&effort, "effort", "", "effort for the next turn: "+strings.Join(engine.Efforts, "|"))
	flags.StringArrayVar(&labelFlags, "label", nil, "set or replace a label: NAME=VALUE (repeatable)")
	flags.StringArrayVar(&unlabelFlags, "unlabel", nil, "remove a label (repeatable)")
	return cmd
}

func compactCommand(opts *options) *cobra.Command {
	var machine string
	cmd := &cobra.Command{
		Use:   "compact S",
		Short: "compact the context after the current turn",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout := cmd.OutOrStdout()
			id := args[0]
			if machine != "" {
				return dispatch(machine, store.Command{Kind: "compact", ID: id}, opts, stdout)
			}
			manager, err := newManager(opts, false)
			if err != nil {
				return err
			}
			id, err = manager.ManagedConversationID(cmd.Context(), id)
			if err != nil {
				return err
			}
			queued, err := manager.Compact(cmd.Context(), id)
			if err != nil {
				return err
			}
			return printReceipt(queued.ID, queued.Mode, opts, stdout, queued)
		},
	}
	cmd.Flags().StringVar(&machine, "machine", "", "run on that machine's daemon")
	return cmd
}

func stopCommand(opts *options) *cobra.Command {
	var machine string
	cmd := &cobra.Command{
		Use:   "stop S",
		Short: "stop the session",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout := cmd.OutOrStdout()
			id := args[0]
			if machine != "" {
				return dispatch(machine, store.Command{Kind: "stop", ID: id}, opts, stdout)
			}
			manager, err := newManager(opts, false)
			if err != nil {
				return err
			}
			id, err = manager.ManagedConversationID(cmd.Context(), id)
			if err != nil {
				return err
			}
			stopped, err := manager.Stop(cmd.Context(), id)
			if err != nil {
				return err
			}
			return printSession(stopped, opts, stdout)
		},
	}
	cmd.Flags().StringVar(&machine, "machine", "", "run on that machine's daemon")
	return cmd
}

// archiveCommand builds archive and unarchive. Archiving only hides a session from the
// lists; nothing is stopped or deleted. S is a managed ID or engine:native_id.
func archiveCommand(opts *options, undo bool) *cobra.Command {
	use, short := "archive S", "put a session away; it stays out of the lists"
	if undo {
		use, short = "unarchive S", "bring an archived session back to the lists"
	}
	return &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
			ctx := context.Background()
			id := args[0]
			manager, db, err := openLocal(opts, stderr)
			if err != nil {
				return err
			}
			defer db.Close()
			if store.IsLocalRef(id) {
				ref, err := store.ParseLocalRef(id)
				if err != nil {
					return err
				}
				if err = db.SetArchived(ctx, local.Key{Engine: ref.Engine, NativeID: ref.NativeID}, !undo); err != nil {
					return err
				}
				row, err := db.GetSession(ctx, ref)
				if err != nil {
					return err
				}
				return output(row, opts, stdout)
			}
			found, err := manager.Archive(ctx, id, !undo)
			if err != nil {
				return err
			}
			// A managed session may also have a collected row; keep it in step so the
			// shared database knows too. A session never collected has no row.
			if found.NativeID != "" {
				_ = db.SetArchived(ctx, local.Key{Engine: found.Engine, NativeID: found.NativeID}, !undo)
			}
			return printSession(found, opts, stdout)
		},
	}
}

// parseEnv turns repeated --env NAME=VALUE options into the map a turn runs with. A
// value may be empty; without = is a mistake, not a request to unset.
func parseEnv(values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	env := make(map[string]string, len(values))
	for _, value := range values {
		key, val, ok := strings.Cut(value, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("--env needs NAME=VALUE, not %q", value)
		}
		env[key] = val
	}
	return env, nil
}

// parseLabels turns repeated --label NAME=VALUE options into the map a session carries.
func parseLabels(values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	labels := make(map[string]string, len(values))
	for _, value := range values {
		key, val, ok := strings.Cut(value, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("--label needs NAME=VALUE, not %q", value)
		}
		labels[key] = val
	}
	return labels, nil
}

// withoutEnv drops environment values from what a command prints. They can hold a
// credential minted for one turn, and the metadata file already keeps them. The names
// a session filters by are worker configuration, not something a host prints either.
func withoutEnv(s session.Session) session.Session {
	s.Env = nil
	s.EnvNames = nil
	if s.Active != nil {
		active := *s.Active
		active.Env = nil
		s.Active = &active
	}
	if s.Queue != nil {
		queue := append([]session.Job(nil), s.Queue...)
		for i := range queue {
			queue[i].Env = nil
		}
		s.Queue = queue
	}
	return s
}

// printSession shows one session as labeled lines. --json gives the whole structure.
func printSession(s session.Session, opts *options, stdout io.Writer) error {
	if opts.json {
		return output(withoutEnv(s), opts, stdout)
	}
	table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	line := func(label, value string) {
		if value != "" {
			fmt.Fprintf(table, "%s\t%s\n", label, value)
		}
	}
	line("id", s.ID)
	line("name", s.Name)
	line("title", s.Title)
	line("engine", s.Engine)
	line("status", s.Status)
	if s.Archived {
		line("archived", "true")
	}
	line("cwd", s.CWD)
	line("workspace", s.Workspace)
	line("model", firstNonEmpty(s.ModelUsed, s.Model))
	line("effort", firstNonEmpty(s.EffortUsed, s.Effort))
	if s.Model != "" && s.ModelUsed != "" && s.Model != s.ModelUsed {
		line("model_set", s.Model)
	}
	if s.Effort != "" && s.EffortUsed != "" && s.Effort != s.EffortUsed {
		line("effort_next", s.Effort)
	}
	line("native_id", s.NativeID)
	line("resumed_from", s.ResumedFrom)
	line("forked_from", s.ForkedFrom)
	line("fork_at", s.ForkAt)
	line("imported_from", s.ImportedFrom)
	line("turns", strconv.Itoa(s.Turns))
	for _, key := range sortedKeys(s.Labels) {
		line("label:"+key, s.Labels[key])
	}
	if len(s.Queue) > 0 {
		line("queued", strconv.Itoa(len(s.Queue)))
	}
	return table.Flush()
}

// labelParts renders labels as name=value, in a stable order.
func labelParts(labels map[string]string) []string {
	parts := make([]string, 0, len(labels))
	for _, key := range sortedKeys(labels) {
		parts = append(parts, key+"="+labels[key])
	}
	return parts
}

// sortedKeys returns a map's keys in order, so printed labels do not move around.
func sortedKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// printReceipt says what happened to a message: steered, queued or started.
func printReceipt(id, mode string, opts *options, stdout io.Writer, value any) error {
	if opts.json {
		return output(value, opts, stdout)
	}
	_, err := fmt.Fprintln(stdout, id, mode)
	return err
}
