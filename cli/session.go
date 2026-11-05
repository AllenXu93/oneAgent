//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// sessionCommand runs the commands that act on one session or list them.
func sessionCommand(args []string, opts *options, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stdout, sessionHelp)
		return nil
	}
	name, rest := args[0], args[1:]
	switch name {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, sessionHelp)
		return nil
	case "list":
		return listCommand(rest, opts, stdout, stderr)
	case "search":
		return searchCommand(rest, opts, stdout, stderr)
	case "show":
		return showCommand(rest, opts, stdout, stderr)
	case "read":
		return readCommand(rest, opts, stdout, stderr)
	case "follow":
		return followCommand(rest, opts, stdout)
	case "wait":
		return waitCommand(rest, opts, stdout)
	case "send":
		return sendCommand(rest, opts, stdout)
	case "set":
		return setCommand(rest, opts, stdout)
	case "compact":
		return compactCommand(rest, opts, stdout)
	case "stop":
		return stopCommand(rest, opts, stdout)
	}
	return fmt.Errorf("unknown command session %q; run oneagent help", name)
}

func newCommand(args []string, opts *options, stdout, stderr io.Writer) error {
	fs := newFlags("new", opts)
	engineName := fs.String("engine", "", strings.Join(engine.IDs(), "|"))
	cwd := fs.String("cwd", "", "working directory")
	model := fs.String("model", "", "model")
	effort := fs.String("effort", "", "effort")
	resume := fs.String("resume", "", "native session ID")
	name := fs.String("name", "", "name")
	bin := fs.String("bin", "", "CLI binary")
	approval := fs.String("approval", "bypass", "only bypass is supported for now")
	promptFile := fs.String("prompt-file", "", "file with the task text")
	from := fs.String("from", "", "open with the conversation of this session (ID or engine:native_id)")
	machine := fs.String("machine", "", "run on this machine")
	force := fs.Bool("force", false, "continue even if the native session was just written")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *approval != "bypass" {
		return fmt.Errorf("approval mode %q is not supported; only bypass is available", *approval)
	}
	prompt, err := readPrompt(fs.Args(), *promptFile)
	if err != nil {
		return err
	}
	if *from != "" && *resume != "" {
		return errors.New("--from and --resume cannot be combined: importing starts a new native session")
	}
	if *from != "" && *machine != "" {
		return errors.New("--from reads this machine's sessions; it cannot be combined with --machine")
	}
	params := session.RunParams{
		Engine: *engineName, CWD: *cwd, Model: *model, Effort: *effort, Resume: *resume,
		Name: *name, Bin: *bin, Prompt: prompt, Force: *force,
	}
	if *machine != "" {
		if err = params.Validate(); err != nil {
			return err
		}
		if *bin != "" {
			return errors.New("--machine cannot be combined with --bin: the other machine runs the CLI on its PATH")
		}
		if !filepath.IsAbs(*cwd) {
			return errors.New("--machine needs --cwd, an absolute path on the other machine")
		}
		command := store.Command{Version: store.CommandVersion, Kind: "run", Engine: *engineName, CWD: *cwd, Model: *model, Effort: *effort, Resume: *resume, Force: *force, Name: *name, Prompt: prompt} // Kind is the cross-machine protocol and stays "run".
		if opts.json {
			return dispatch(*machine, command, opts, stdout)
		}
		var started session.Session
		if err := dispatchValue(*machine, command, opts, &started); err != nil {
			return err
		}
		fmt.Fprintln(stdout, started.ID)
		return nil
	}
	manager, err := newManager(opts, true)
	if err != nil {
		return err
	}
	if *from != "" {
		events, err := importEvents(*from, manager, opts, stderr)
		if err != nil {
			return err
		}
		params.Import = &session.ImportSpec{From: *from, Events: events}
	}
	started, err := manager.Run(context.Background(), params)
	if err != nil {
		return err
	}
	// new only launches: the text output is the id, so it can be used as
	// id=$(oneagent new ...). Progress and results have their own commands.
	if opts.json {
		return output(started, opts, stdout)
	}
	fmt.Fprintln(stdout, started.ID)
	return nil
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

func listCommand(args []string, opts *options, stdout, stderr io.Writer) error {
	fs := newFlags("session list", opts)
	all := fs.Bool("all", false, "show history: up to 100 rows (or --limit)")
	managed := fs.Bool("managed", false, "only sessions started by oneagent")
	active := fs.Bool("active", false, "only sessions running or waiting for an answer")
	remote := fs.Bool("remote", false, "read the database")
	machine := fs.String("machine", "", "only this machine (with --remote)")
	engineName := fs.String("engine", "", strings.Join(engine.IDs(), "|"))
	cwd := fs.String("cwd", "", "only this directory and its subdirectories")
	limit := fs.Int("limit", 20, "maximum rows")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("list takes no positional arguments")
	}
	dir, err := absDir(*cwd)
	if err != nil {
		return err
	}
	if *machine != "" && !*remote {
		return errors.New("--machine needs --remote")
	}
	if *engineName != "" {
		if _, err := engine.Lookup(*engineName); err != nil {
			return err
		}
	}
	if *all && *remote {
		return errors.New("pass either --all or --remote")
	}
	if *limit <= 0 {
		return errors.New("--limit must be positive")
	}
	rows := *limit
	if *all && !flagSet(fs, "limit") {
		rows = 100
	}
	filters := listFilters{Active: *active, Managed: *managed, Engine: *engineName, CWD: dir}
	if *remote {
		return listRemote(*machine, rows, filters, opts, stdout)
	}
	if filters.Managed {
		manager, err := newManager(opts, false)
		if err != nil {
			return err
		}
		found, total, err := manager.ListMerged(context.Background(), nil, session.ListOptions{
			Limit: rows, Active: filters.Active, Managed: true, Engine: filters.Engine, CWD: filters.CWD,
		})
		if err != nil {
			return err
		}
		return printSessionRows(found, total, *all, false, "", opts, stdout)
	}
	return listAll(rows, filters, *all, opts, stdout, stderr)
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
func searchCommand(args []string, opts *options, stdout, stderr io.Writer) error {
	fs := newFlags("session search", opts)
	remote := fs.Bool("remote", false, "search the database")
	machine := fs.String("machine", "", "only this machine (with --remote)")
	engineName := fs.String("engine", "", strings.Join(engine.IDs(), "|"))
	cwd := fs.String("cwd", "", "only this directory and its subdirectories")
	limit := fs.Int("limit", 20, "maximum rows")
	if err := fs.Parse(args); err != nil {
		return err
	}
	query := strings.Join(fs.Args(), " ")
	if strings.TrimSpace(query) == "" {
		return errors.New("search needs something to look for")
	}
	if *machine != "" && !*remote {
		return errors.New("--machine needs --remote")
	}
	if *engineName != "" {
		if _, err := engine.Lookup(*engineName); err != nil {
			return err
		}
	}
	if *limit <= 0 {
		return errors.New("--limit must be positive")
	}
	dir, err := absDir(*cwd)
	if err != nil {
		return err
	}
	if *remote {
		return searchRemote(*machine, *limit, query, *engineName, dir, opts, stdout)
	}
	manager, db, err := openLocal(opts, stderr)
	if err != nil {
		return err
	}
	defer db.Close()
	rows, total, err := manager.Search(context.Background(), db, session.SearchOptions{
		Query: query, Engine: *engineName, CWD: dir, Limit: *limit,
	})
	if err != nil {
		return err
	}
	return printSessionRows(rows, total, false, false, "raise --limit to see more", opts, stdout)
}

// flagSet reports whether the flag was given on the command line.
func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

// printSessionRows writes the list table. The first columns are the name, the status and
// the engine; remote rows are named by their full address. hint replaces the default
// note below the table when some rows were left out.
func printSessionRows(rows []store.Session, total int, all, remote bool, hint string, opts *options, stdout io.Writer) error {
	if opts.json {
		return output(rows, opts, stdout)
	}
	header := []string{"NAME", "STATUS", "ENGINE", "UPDATED", "ID", "CWD"}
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
		name := shortenWidth(firstNonEmpty(s.Title, id), 40)
		table = append(table, []string{
			name, s.Status, s.Engine,
			s.Updated.Local().Format("01-02 15:04"), id, shortenMiddleWidth(s.CWD, 40),
		})
	}
	printTable(stdout, header, table)
	if total > len(rows) {
		if hint != "" {
			fmt.Fprintf(stdout, "-- showing %d of %d sessions; %s\n", len(rows), total, hint)
		} else if all {
			fmt.Fprintf(stdout, "-- showing %d of %d sessions; raise --limit to see more\n", len(rows), total)
		} else {
			fmt.Fprintf(stdout, "-- showing %d of %d sessions; use --all for history, --active for running, --managed for sessions started by oneagent\n", len(rows), total)
		}
	}
	return nil
}

func showCommand(args []string, opts *options, stdout, stderr io.Writer) error {
	fs := newFlags("session show", opts)
	remote := fs.Bool("remote", false, "read the database; S is machine:engine:native_id")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("show takes exactly one session ID")
	}
	if *remote {
		return showRemote(fs.Arg(0), opts, stdout)
	}
	if store.IsLocalRef(fs.Arg(0)) {
		return showLocal(fs.Arg(0), opts, stdout, stderr)
	}
	manager, err := newManager(opts, false)
	if err != nil {
		return err
	}
	found, err := manager.Get(context.Background(), fs.Arg(0))
	if err != nil {
		return err
	}
	return printSession(found, opts, stdout)
}

func readCommand(args []string, opts *options, stdout, stderr io.Writer) error {
	fs := newFlags("session read", opts)
	after := fs.Int64("after", 0, "continue after the last next_cursor")
	remote := fs.Bool("remote", false, "read the database; S is machine:engine:native_id")
	chat := fs.Bool("chat", false, "only the conversation (default)")
	full := fs.Bool("full", false, "everything stored, including thinking and tool input and output")
	raw := fs.Bool("raw", false, "the stored events as JSON")
	limit := fs.Int("limit", 50, "show the most recent N entries (0 = all); not with --after")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("read takes exactly one session ID")
	}
	modes := 0
	for _, on := range []bool{*chat, *full, *raw} {
		if on {
			modes++
		}
	}
	if modes > 1 {
		return errors.New("pass only one of --chat, --full, --raw")
	}
	if *limit < 0 {
		return errors.New("--limit cannot be negative")
	}
	// next_cursor moves past everything read, so a limit on a page after a cursor would
	// lose what it cut. Paging reads all that is new.
	if flagSet(fs, "after") {
		if flagSet(fs, "limit") && *limit > 0 {
			return errors.New("--limit keeps the most recent entries and would skip the rest; it cannot be combined with --after")
		}
		*limit = 0
	}
	view := session.ViewChat
	if *full {
		view = session.ViewFull
	}
	if *raw {
		opts.json = true
	}
	if *remote {
		return readRemote(fs.Arg(0), *after, *limit, view, *raw, opts, stdout)
	}
	if store.IsLocalRef(fs.Arg(0)) {
		return readLocal(fs.Arg(0), *after, *limit, view, *raw, opts, stdout, stderr)
	}
	manager, err := newManager(opts, false)
	if err != nil {
		return err
	}
	got, err := manager.Read(context.Background(), session.ReadParams{ID: fs.Arg(0), After: *after, Tail: *limit, View: view, Raw: *raw})
	if err != nil {
		return err
	}
	return printTranscript(got, view, opts, stdout)
}

func sendCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("session send", opts)
	machine := fs.String("machine", "", "run on this machine")
	model := fs.String("model", "", "switch model from this message")
	effort := fs.String("effort", "", "switch effort from this message")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return errors.New("usage: send [--model M] [--effort X] S TEXT")
	}
	params := session.SendParams{ID: fs.Arg(0), Text: fs.Arg(1), Model: *model, Effort: *effort}
	if err := params.Validate(); err != nil {
		return err
	}
	if *machine != "" {
		command := store.Command{Version: store.CommandVersion, Kind: "send", ID: params.ID, Text: params.Text, Model: *model, Effort: *effort}
		if opts.json {
			return dispatch(*machine, command, opts, stdout)
		}
		var sent session.SendResult
		if err := dispatchValue(*machine, command, opts, &sent); err != nil {
			return err
		}
		return printReceipt(params.ID, sent.Mode, opts, stdout, sent)
	}
	manager, err := newManager(opts, false)
	if err != nil {
		return err
	}
	sent, err := manager.Send(context.Background(), params)
	if err != nil {
		return err
	}
	return printReceipt(sent.ID, sent.Mode, opts, stdout, sent)
}

func setCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("session set", opts)
	model := fs.String("model", "", "model for the next turn")
	effort := fs.String("effort", "", "effort for the next turn")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: set [--model M] [--effort X] S")
	}
	manager, err := newManager(opts, false)
	if err != nil {
		return err
	}
	changed, err := manager.Set(context.Background(), session.SetParams{ID: fs.Arg(0), Model: *model, Effort: *effort})
	if err != nil {
		return err
	}
	return printSession(changed, opts, stdout)
}

func compactCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("session compact", opts)
	machine := fs.String("machine", "", "run on this machine")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("compact takes exactly one session ID")
	}
	id := fs.Arg(0)
	if *machine != "" {
		return dispatch(*machine, store.Command{Version: store.CommandVersion, Kind: "compact", ID: id}, opts, stdout)
	}
	manager, err := newManager(opts, false)
	if err != nil {
		return err
	}
	queued, err := manager.Compact(context.Background(), id)
	if err != nil {
		return err
	}
	return printReceipt(queued.ID, queued.Mode, opts, stdout, queued)
}

func stopCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("session stop", opts)
	machine := fs.String("machine", "", "run on this machine")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("stop takes exactly one session ID")
	}
	id := fs.Arg(0)
	if *machine != "" {
		return dispatch(*machine, store.Command{Version: store.CommandVersion, Kind: "stop", ID: id}, opts, stdout)
	}
	manager, err := newManager(opts, false)
	if err != nil {
		return err
	}
	stopped, err := manager.Stop(context.Background(), id)
	if err != nil {
		return err
	}
	return printSession(stopped, opts, stdout)
}

// printSession shows one session as labeled lines. --json gives the whole structure.
func printSession(s session.Session, opts *options, stdout io.Writer) error {
	if opts.json {
		return output(s, opts, stdout)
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
	line("cwd", s.CWD)
	line("model", firstNonEmpty(s.ModelUsed, s.Model))
	line("effort", firstNonEmpty(s.EffortUsed, s.Effort))
	if s.Model != "" && s.ModelUsed != "" && s.Model != s.ModelUsed {
		line("model_set", s.Model)
	}
	if s.Effort != "" && s.EffortUsed != "" && s.Effort != s.EffortUsed {
		line("effort_next", s.Effort)
	}
	line("native_id", s.NativeID)
	line("imported_from", s.ImportedFrom)
	line("turns", strconv.Itoa(s.Turns))
	if len(s.Queue) > 0 {
		line("queued", strconv.Itoa(len(s.Queue)))
	}
	return table.Flush()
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
