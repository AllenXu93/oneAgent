//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/AllenXu93/oneAgent/daemon"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/testwait"
	"github.com/AllenXu93/oneAgent/session"
)

// followPoll is how often follow and wait look for new events.
const followPoll = 200 * time.Millisecond

// exitStatus ends a command with a specific code without the usual "error:" prefix.
type exitStatus struct {
	code int
	msg  string
}

func (e exitStatus) Error() string { return e.msg }

func exitFor(status string) error {
	switch status {
	case session.StatusCompleted:
		return nil
	case session.StatusCancelled:
		return exitStatus{code: 130}
	default:
		return exitStatus{code: 1}
	}
}

// readView picks the view shared by read, follow and wait.
func readView(chat, full bool) (session.View, error) {
	if chat && full {
		return "", errors.New("pass either --chat or --full")
	}
	switch {
	case chat:
		return session.ViewChat, nil
	case full:
		return session.ViewFull, nil
	}
	return session.ViewDefault, nil
}

// followCommand streams a session's transcript until it reaches a terminal status.
func followCommand(opts *options) *cobra.Command {
	var after int64
	var all, chat, full, raw, keepOpen, deltas bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "follow S",
		Short: "stream a transcript until the session ends",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout := cmd.OutOrStdout()
			view, err := readView(chat, full)
			if err != nil {
				return err
			}
			if raw && !opts.json {
				return errors.New("--raw needs --json")
			}
			if deltas && !raw {
				return errors.New("--deltas needs --raw --json")
			}
			if after <= 0 || after >= daemon.ConversationCursorBase {
				ctx := cmd.Context()
				var cancel context.CancelFunc
				if timeout > 0 {
					ctx, cancel = context.WithTimeout(ctx, timeout)
					defer cancel()
				}
				client, err := localConversations(ctx, opts)
				if err != nil {
					if errors.Is(ctx.Err(), context.DeadlineExceeded) {
						return exitStatus{code: 124, msg: fmt.Sprintf("the session did not finish within %s", timeout)}
					}
					return err
				}
				defer client.Close()
				lastCursor := max(0, after)
				err = client.Follow(ctx, daemon.ConversationFollow{
					ConversationRead: daemon.ConversationRead{ID: args[0], After: max(0, after), View: view, Raw: raw},
					LatestTurn:       after < 0 && !all,
					UntilIdle:        !keepOpen,
				}, func(update daemon.ConversationUpdate) error {
					if err := printUnifiedFollow(update, view, opts, stdout); err != nil {
						return err
					}
					lastCursor = update.Next
					if !update.Done {
						return nil
					}
					if opts.json {
						if err := output(map[string]any{"session": update.Session, "status": update.Status, "next_cursor": update.Next}, opts, stdout); err != nil {
							return err
						}
					} else {
						fmt.Fprintf(stdout, "-- status=%s next_cursor=%d\n", update.Status, update.Next)
					}
					return exitFor(update.Status)
				})
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					return exitStatus{code: 124, msg: fmt.Sprintf("the session did not finish within %s (next_cursor=%d)", timeout, lastCursor)}
				}
				return err
			}
			if deltas {
				return errors.New("--deltas needs a unified cursor; omit --after to restart")
			}
			manager, err := newManager(opts, false)
			if err != nil {
				return err
			}
			id := args[0]

			cursor := int64(0)
			var pending []engine.Event
			switch {
			case after >= 0:
				cursor = after
			case !all:
				// Start where the current or most recent task starts. Reading raw events is
				// required to find the last user message; the view is applied after the cut.
				got, err := manager.Read(context.Background(), session.ReadParams{ID: id, Raw: true})
				if err != nil {
					return err
				}
				events := got.Events[lastTurnStart(got.Events):]
				if !raw {
					events, pending = session.ProjectWith(events, view, nil)
				}
				if err = printFollowEvents(events, view, opts, stdout); err != nil {
					return err
				}
				cursor = got.Next
			}

			deadline := time.Time{}
			if timeout > 0 {
				deadline = time.Now().Add(timeout)
			}
			for {
				got, err := manager.Read(context.Background(), session.ReadParams{ID: id, After: cursor, View: view, Raw: raw, Pending: pending})
				if err != nil {
					return err
				}
				pending = got.Pending
				if err = printFollowEvents(got.Events, view, opts, stdout); err != nil {
					return err
				}
				cursor = got.Next
				if session.Terminal(got.Status) {
					if opts.json {
						if err = output(map[string]any{"session": id, "status": got.Status, "next_cursor": got.Next}, opts, stdout); err != nil {
							return err
						}
					} else {
						fmt.Fprintf(stdout, "-- status=%s next_cursor=%d\n", got.Status, got.Next)
					}
					return exitFor(got.Status)
				}
				if !deadline.IsZero() && time.Now().After(deadline) {
					return exitStatus{code: 124, msg: fmt.Sprintf("the session did not finish within %s", timeout)}
				}
				time.Sleep(testwait.Period(followPoll))
			}
		},
	}
	flags := cmd.Flags()
	flags.Int64Var(&after, "after", -1, "start after this cursor")
	flags.BoolVar(&all, "all", false, "start at the first event")
	flags.BoolVar(&keepOpen, "keep-open", false, "keep following a managed conversation between turns")
	flags.BoolVar(&deltas, "deltas", false, "include transient worker text deltas (requires --raw --json)")
	flags.BoolVar(&chat, "chat", false, "only the conversation")
	flags.BoolVar(&full, "full", false, "everything, not clipped")
	flags.BoolVar(&raw, "raw", false, "print raw events as JSON")
	flags.DurationVar(&timeout, "timeout", 0, "how long to follow at most")
	return cmd
}

// lastTurnStart is the index of the last user event, or 0 when there is none.
func lastTurnStart(events []engine.Event) int {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == engine.TypeUser {
			return i
		}
	}
	return 0
}

// printUnifiedFollow adds a checkpoint to the last event in a delivered page.
func printUnifiedFollow(update daemon.ConversationUpdate, view session.View, opts *options, stdout io.Writer) error {
	if !opts.json || len(update.Events) == 0 {
		return printFollowEvents(update.Events, view, opts, stdout)
	}
	last := len(update.Events) - 1
	if err := printFollowEvents(update.Events[:last], view, opts, stdout); err != nil {
		return err
	}
	return output(struct {
		engine.Event
		Next int64 `json:"next_cursor"`
	}{update.Events[last], update.Next}, opts, stdout)
}

// printFollowEvents prints one page of events in the selected output format.
func printFollowEvents(events []engine.Event, view session.View, opts *options, stdout io.Writer) error {
	if opts.json {
		enc := json.NewEncoder(stdout)
		for _, event := range events {
			if err := enc.Encode(event); err != nil {
				return err
			}
		}
		return nil
	}
	if view == session.ViewFull {
		for _, event := range events {
			fmt.Fprintf(stdout, "[%s] %s\n", event.Type, eventText(event))
		}
		return nil
	}
	for _, event := range events {
		printListed(event, stdout, true)
	}
	return nil
}

// waitCommand waits for a session to reach a terminal status without printing the
// transcript. It writes the last assistant reply to stdout.
func waitCommand(opts *options) *cobra.Command {
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "wait S",
		Short: "wait for the end and print the last reply",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout := cmd.OutOrStdout()
			manager, err := newManager(opts, false)
			if err != nil {
				return err
			}
			id, err := manager.ManagedConversationID(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			deadline := time.Time{}
			if timeout > 0 {
				deadline = time.Now().Add(timeout)
			}
			// The reply of the latest turn only: a turn that ends without one has no
			// result, and an earlier turn's reply or an imported one must not pass for it.
			var last string
			turn := 0
			cursor := int64(0)
			for {
				got, err := manager.Read(context.Background(), session.ReadParams{ID: id, After: cursor})
				if err != nil {
					return err
				}
				for _, event := range got.Events {
					if event.Imported {
						continue
					}
					// Notices written with no worker running have no turn, hence the comparison.
					if event.Turn > turn || event.Type == engine.TypeUser {
						turn, last = max(turn, event.Turn), ""
					}
					if event.Type == engine.TypeAssistant {
						last = event.Text
					}
				}
				cursor = got.Next
				if session.Terminal(got.Status) {
					if opts.json {
						if err = output(map[string]any{"session": id, "status": got.Status, "text": last, "next_cursor": got.Next}, opts, stdout); err != nil {
							return err
						}
					} else if last != "" {
						fmt.Fprintln(stdout, last)
					}
					return exitFor(got.Status)
				}
				if !deadline.IsZero() && time.Now().After(deadline) {
					return exitStatus{code: 124, msg: fmt.Sprintf("the session did not finish within %s", timeout)}
				}
				time.Sleep(testwait.Period(followPoll))
			}
		},
	}
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "how long to wait at most")
	return cmd
}
