//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/daemon"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

func daemonCommand(args []string, opts *options, stderr io.Writer) error {
	fs := newFlags("daemon", opts)
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	db, cfg, err := openStore(ctx, opts)
	if err != nil {
		return err
	}
	defer db.Close()
	return daemon.Run(ctx, daemon.Options{Config: cfg, StateDir: opts.state, WorkerArgs: selfArgs("__worker"), Sink: db, Log: stderr})
}

// workerCommand is the hidden command that session.Manager starts for each session.
func workerCommand(args []string, opts *options, stderr io.Writer) error {
	fs := newFlags("__worker", opts)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("__worker 需要一个 Session ID")
	}
	return session.ServeWorker(context.Background(), session.WorkerParams{StateDir: opts.state, ID: fs.Arg(0), Log: stderr})
}

func openStore(ctx context.Context, opts *options) (store.Store, config.Config, error) {
	cfg, err := config.Load(opts.config)
	if err != nil {
		return nil, cfg, err
	}
	if OpenStore == nil {
		return nil, cfg, errors.New("这个程序没有接入共享数据库")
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

func listRemote(machine string, limit int, opts *options, stdout io.Writer) error {
	return withStore(opts, func(ctx context.Context, db store.Store) error {
		sessions, err := fleet.List(ctx, db, fleet.ListParams{Machine: machine, Limit: limit})
		if err != nil {
			return err
		}
		if opts.json {
			return output(sessions, opts, stdout)
		}
		table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(table, "ADDRESS\tSTATUS\tUPDATED\tMANAGED\tCWD\tTITLE")
		for _, s := range sessions {
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", s.Address, s.Status, s.Updated.Local().Format("01-02 15:04"), s.ManagedID, s.CWD, s.Title)
		}
		return table.Flush()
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

func readRemote(address string, after int64, tail int, view session.View, opts *options, stdout io.Writer) error {
	ref, err := store.ParseRef(address)
	if err != nil {
		return err
	}
	return withStore(opts, func(ctx context.Context, db store.Store) error {
		got, err := fleet.Read(ctx, db, fleet.ReadParams{Ref: ref, After: after, Tail: tail, View: view})
		if err != nil {
			return err
		}
		return printTranscript(got, view, opts, stdout)
	})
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
			printListed(event, stdout)
		}
	}
	fmt.Fprintf(stdout, "-- status=%s next_cursor=%d\n", got.Status, got.Next)
	return nil
}

var roleNames = map[string]string{"user": "用户", "text": "助手", "tool": "工具", "status": "状态", "error": "错误"}

// listIndent lines continuation lines up under the text: the time, a space, and the
// role with two spaces after it.
const listIndent = "                  "

// printListed writes one event of the default or chat view:
//
//	11-05 01:50 工具  Bash  go test ./...            失败  3.1 KB
//	                  --- FAIL: TestContract/codex ...
func printListed(event engine.Event, stdout io.Writer) {
	at := "           "
	if !event.Time.IsZero() {
		at = event.Time.Local().Format("01-02 15:04")
	}
	role := roleNames[event.Type]
	if role == "" {
		role = event.Type
	}
	body := event.Text
	var detail string
	if event.Type == "tool" {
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
		return "失败  " + byteSize(event.OutputBytes)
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
	case "tool_use":
		return event.Tool + " " + string(event.Input)
	case "tool_result":
		return event.Output
	}
	return event.Text
}
