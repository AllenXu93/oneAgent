//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/AllenXu93/oneAgent/daemon"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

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
	line("approval", s.ApprovalMode())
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
