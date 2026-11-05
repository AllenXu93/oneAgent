//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/daemon"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// daemonOptions are the options of daemon.Run and daemon.SyncOnce. With a [database]
// the daemon also uploads there; without one it keeps to the local store.
func daemonOptions(cfg config.Config, opts *options, log io.Writer) (daemon.Options, error) {
	o := daemon.Options{Config: cfg, StateDir: opts.state, WorkerArgs: selfArgs("__worker"), Log: log}
	if cfg.Database.URL == "" {
		return o, nil
	}
	if OpenStore == nil {
		return o, errors.New("this program is not connected to the shared database")
	}
	o.Open = func(ctx context.Context) (store.Sink, error) {
		db, err := OpenStore(ctx, cfg.Database.URL)
		if err != nil {
			return nil, err
		}
		return db, nil
	}
	return o, nil
}

func daemonCommand(args []string, opts *options, stderr io.Writer) error {
	fs := newFlags("daemon", opts)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(opts.config)
	if err != nil {
		return err
	}
	daemonOpts, err := daemonOptions(cfg, opts, stderr)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return daemon.Run(ctx, daemonOpts)
}

func syncCommand(args []string, opts *options, stdout, stderr io.Writer) error {
	fs := newFlags("sync", opts)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("sync takes no positional arguments")
	}
	cfg, err := config.Load(opts.config)
	if err != nil {
		return err
	}
	daemonOpts, err := daemonOptions(cfg, opts, stderr)
	if err != nil {
		return err
	}
	if err = daemon.SyncOnce(context.Background(), daemonOpts); err != nil {
		return err
	}
	if opts.json {
		return output(map[string]bool{"uploaded": daemonOpts.Open != nil}, opts, stdout)
	}
	if daemonOpts.Open == nil {
		fmt.Fprintln(stdout, "collected into the local database")
	} else {
		fmt.Fprintln(stdout, "collected and uploaded")
	}
	return nil
}

// workerCommand is the hidden command that session.Manager starts for each session.
func workerCommand(args []string, opts *options, stderr io.Writer) error {
	fs := newFlags("__worker", opts)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("__worker needs a session ID")
	}
	return session.ServeWorker(context.Background(), session.WorkerParams{StateDir: opts.state, ID: fs.Arg(0), Log: stderr})
}

func openStore(ctx context.Context, opts *options) (store.Store, config.Config, error) {
	cfg, err := config.Load(opts.config)
	if err != nil {
		return nil, cfg, err
	}
	if OpenStore == nil {
		return nil, cfg, errors.New("this program is not connected to the shared database")
	}
	db, err := OpenStore(ctx, cfg.Database.URL)
	return db, cfg, err
}

// withStore runs a query against the shared database within fleet.Timeout.
func withStore(opts *options, run func(ctx context.Context, db store.Store) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), fleet.Timeout)
	defer cancel()
	db, _, err := openStore(ctx, opts)
	if err != nil {
		return err
	}
	defer db.Close()
	return run(ctx, db)
}

// dispatch sends a command to another machine's daemon and prints its result.
func dispatch(machine string, command store.Command, opts *options, stdout io.Writer) error {
	return withStore(opts, func(ctx context.Context, db store.Store) error {
		out, err := fleet.Dispatch(ctx, db, machine, command)
		if err != nil {
			return err
		}
		_, err = io.WriteString(stdout, out)
		return err
	})
}

// dispatchValue runs a command on another machine and decodes its JSON result, so the
// local command can print the same text it would print locally.
func dispatchValue(machine string, command store.Command, opts *options, target any) error {
	return withStore(opts, func(ctx context.Context, db store.Store) error {
		out, err := fleet.Dispatch(ctx, db, machine, command)
		if err != nil {
			return err
		}
		return json.Unmarshal([]byte(out), target)
	})
}

// listFilters narrows a session list to what the flags ask for.
type listFilters struct {
	Active  bool
	Managed bool
	Engine  string
	CWD     string
}

// keep reports whether a row passes the filters.
func (f listFilters) keep(s store.Session) bool {
	return (!f.Active || session.IsActive(s.Status)) &&
		(!f.Managed || s.ManagedID != "") &&
		(f.Engine == "" || s.Engine == f.Engine) &&
		(f.CWD == "" || store.UnderDir(s.CWD, f.CWD))
}

// searchRemote searches the shared database, where every machine's sessions are.
func searchRemote(machine string, limit int, query, engineName, dir string, opts *options, stdout io.Writer) error {
	return withStore(opts, func(ctx context.Context, db store.Store) error {
		searcher, ok := db.(store.Searcher)
		if !ok {
			return errors.New("this database cannot search sessions")
		}
		// Fetch everything so the total is exact; sessions are small rows.
		rows, err := searcher.SearchSessions(ctx, store.SearchOptions{
			Query: query, Machine: machine, Engine: engineName, CWD: dir,
		})
		if err != nil {
			return err
		}
		total := len(rows)
		if len(rows) > limit {
			rows = rows[:limit]
		}
		return printSessionRows(rows, total, false, true, "raise --limit to see more", opts, stdout)
	})
}

func listRemote(machine string, limit int, filters listFilters, opts *options, stdout io.Writer) error {
	return withStore(opts, func(ctx context.Context, db store.Store) error {
		// Fetch everything so the filters and the total are exact; sessions are small rows.
		rows, err := fleet.List(ctx, db, fleet.ListParams{Machine: machine})
		if err != nil {
			return err
		}
		rows = slices.DeleteFunc(rows, func(s store.Session) bool { return !filters.keep(s) })
		total := len(rows)
		if limit > 0 && len(rows) > limit {
			rows = rows[:limit]
		}
		return printSessionRows(rows, total, true, true, "", opts, stdout)
	})
}

// listRemoteCLIs shows what a machine's daemon reported: its CLIs and how many models
// each offers. With --json it is the whole report.
func listRemoteCLIs(machine string, opts *options, stdout io.Writer) error {
	return withStore(opts, func(ctx context.Context, db store.Store) error {
		info, err := fleet.Machine(ctx, db, machine)
		if err != nil {
			return err
		}
		if opts.json {
			return output(info, opts, stdout)
		}
		table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(table, "CLI\tVERSION\tPATH\tMODELS")
		for _, c := range info.CLIs {
			models := info.Models[c.CLI]
			fmt.Fprintf(table, "%s\t%s\t%s\t%d (%s)\n", c.CLI, c.Version, c.Path, len(models.Models), models.Source)
		}
		if err = table.Flush(); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "-- reported at %s\n", info.Updated.Local().Format("01-02 15:04"))
		return nil
	})
}

func showRemote(address string, opts *options, stdout io.Writer) error {
	ref, err := store.ParseRef(address)
	if err != nil {
		return err
	}
	return withStore(opts, func(ctx context.Context, db store.Store) error {
		found, err := fleet.Get(ctx, db, ref)
		if err != nil {
			return err
		}
		return output(found, opts, stdout)
	})
}

func readRemote(address string, after int64, limit int, view session.View, raw bool, opts *options, stdout io.Writer) error {
	ref, err := store.ParseRef(address)
	if err != nil {
		return err
	}
	return withStore(opts, func(ctx context.Context, db store.Store) error {
		got, err := fleet.Read(ctx, db, fleet.ReadParams{Ref: ref, After: after, Tail: limit, View: view, Raw: raw})
		if err != nil {
			return err
		}
		return printTranscript(got, view, opts, stdout)
	})
}

// openLocal opens the sessions collected on this machine, collecting once first if no
// daemon runs. The caller closes the store.
func openLocal(opts *options, stderr io.Writer) (*session.Manager, *local.Store, error) {
	cfg, err := config.Load(opts.config)
	if err != nil {
		return nil, nil, err
	}
	daemonOpts, err := daemonOptions(cfg, opts, stderr)
	if err != nil {
		return nil, nil, err
	}
	manager, err := session.NewManager(session.Options{StateDir: opts.state, WorkerArgs: daemonOpts.WorkerArgs, Config: cfg})
	if err != nil {
		return nil, nil, err
	}
	db, err := daemon.Local(context.Background(), daemonOpts)
	return manager, db, err
}

func listAll(limit int, filters listFilters, all bool, opts *options, stdout, stderr io.Writer) error {
	manager, db, err := openLocal(opts, stderr)
	if err != nil {
		return err
	}
	defer db.Close()
	rows, total, err := manager.ListMerged(context.Background(), db, session.ListOptions{
		Limit: limit, Active: filters.Active, Engine: filters.Engine, CWD: filters.CWD,
	})
	if err != nil {
		return err
	}
	return printSessionRows(rows, total, all, false, "", opts, stdout)
}

func showLocal(name string, opts *options, stdout, stderr io.Writer) error {
	ref, err := store.ParseLocalRef(name)
	if err != nil {
		return err
	}
	_, db, err := openLocal(opts, stderr)
	if err != nil {
		return err
	}
	defer db.Close()
	found, err := fleet.Get(context.Background(), db, ref)
	if err != nil {
		return err
	}
	return output(found, opts, stdout)
}

func readLocal(name string, after int64, limit int, view session.View, raw bool, opts *options, stdout, stderr io.Writer) error {
	ref, err := store.ParseLocalRef(name)
	if err != nil {
		return err
	}
	_, db, err := openLocal(opts, stderr)
	if err != nil {
		return err
	}
	defer db.Close()
	got, err := fleet.Read(context.Background(), db, fleet.ReadParams{Ref: ref, After: after, Tail: limit, View: view, Raw: raw})
	if err != nil {
		return err
	}
	return printTranscript(got, view, opts, stdout)
}

// printTranscript writes a transcript as JSON, or as text: the full view as one line
// per stored event, the others as a listing of the conversation.
func printTranscript(got store.Transcript, view session.View, opts *options, stdout io.Writer) error {
	if opts.json {
		return output(got, opts, stdout)
	}
	for _, event := range got.Events {
		if view == session.ViewFull {
			fmt.Fprintf(stdout, "[%s] %s\n", event.Type, eventText(event))
		} else {
			printListed(event, stdout, true)
		}
	}
	fmt.Fprintf(stdout, "-- status=%s next_cursor=%d\n", got.Status, got.Next)
	return nil
}

var roleNames = map[string]string{
	engine.TypeUser: "user", engine.TypeAssistant: "assistant",
	session.ToolEvent: "tool", engine.TypeNotice: "notice", engine.TypeError: "error",
}

// A message is previewed on its own: 12 lines or 800 characters, whichever comes first.
const (
	previewLines  = 12
	previewChars  = 800
	previewSuffix = "… (%d chars omitted, use --full)"
)

func previewText(text string) string {
	lines := strings.Split(text, "\n")
	end := len([]rune(text))
	if len(lines) > previewLines {
		n := 0
		for _, line := range lines[:previewLines] {
			n += len([]rune(line)) + 1
		}
		if n < end {
			end = n
		}
	}
	if end > previewChars {
		end = previewChars
	}
	runes := []rune(text)
	if end >= len(runes) {
		return text
	}
	body := strings.TrimRight(string(runes[:end]), "\n")
	return body + "\n" + fmt.Sprintf(previewSuffix, len(runes)-end)
}

// listIndent lines continuation lines up under the text: the time, a space, and the
// role with two spaces after it.
const listIndent = "                  "

// printListed writes one event of the default or chat view:
//
//	11-05 01:50 tool  Bash  go test ./...            failed  3.1 KB
//	                  --- FAIL: TestContract/codex ...
//
// preview shortens each long message on its own; it is not a budget for the whole page.
func printListed(event engine.Event, stdout io.Writer, preview bool) {
	at := "           "
	if !event.Time.IsZero() {
		at = event.Time.Local().Format("01-02 15:04")
	}
	role := roleNames[event.Type]
	if role == "" {
		role = event.Type
	}
	body := event.Text
	if preview {
		switch event.Type {
		case engine.TypeUser, engine.TypeAssistant, engine.TypeError:
			body = previewText(body)
		}
	}
	var detail string
	if event.Type == session.ToolEvent {
		body = fmt.Sprintf("%-6s %-44s %s", event.Tool, event.Summary, toolOutcome(event))
		body = strings.TrimRight(body, " ")
		detail = lastLines(event.Output, 15)
	}
	first, rest, _ := strings.Cut(body, "\n")
	fmt.Fprintf(stdout, "%s %s  %s\n", at, role, first)
	for _, line := range strings.Split(rest, "\n") {
		if rest != "" {
			fmt.Fprintf(stdout, "%s%s\n", listIndent, line)
		}
	}
	for _, line := range strings.Split(detail, "\n") {
		if detail != "" {
			fmt.Fprintf(stdout, "%s%s\n", listIndent, line)
		}
	}
}

// toolOutcome is how a tool call went, with the size of its output.
func toolOutcome(event engine.Event) string {
	switch event.Text {
	case session.ToolPending:
		return "…"
	case session.ToolFailed:
		return "failed  " + byteSize(event.OutputBytes)
	}
	return "ok  " + byteSize(event.OutputBytes)
}

func byteSize(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

// lastLines keeps the end of a failure's output, where the error is.
func lastLines(text string, n int) string {
	text = strings.TrimRight(text, "\n")
	lines := strings.Split(text, "\n")
	if len(lines) <= n {
		return text
	}
	return "…\n" + strings.Join(lines[len(lines)-n:], "\n")
}

func eventText(event engine.Event) string {
	switch event.Type {
	case engine.TypeToolUse:
		return event.Tool + " " + string(event.Input)
	case engine.TypeToolResult:
		return event.Output
	}
	return event.Text
}
