//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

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
