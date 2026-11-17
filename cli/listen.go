//go:build darwin || linux

package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/AllenXu93/oneAgent/daemon"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/spf13/cobra"
)

func listenCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:     "listen SESSION_ID",
		Aliases: []string{"watch"},
		Short:   "notify this agent session when another session finishes",
		Long:    "Register a one-shot completion notification and return immediately. Run inside an agent started by oneAgent; ONEAGENT_SESSION_ID identifies the receiving session.",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			listener := strings.TrimSpace(os.Getenv(session.SessionIDEnv))
			if listener == "" {
				return errors.New("ONEAGENT_SESSION_ID is not set; run session listen inside an agent started by oneAgent")
			}
			localOpts := *opts
			if localOpts.state == "" {
				localOpts.state = os.Getenv(session.StateDirEnv)
			}
			client, err := localConversations(cmd.Context(), &localOpts)
			if err != nil {
				return err
			}
			defer client.Close()
			watch, err := client.ListenSession(cmd.Context(), daemon.SessionListen{Target: args[0], Listener: listener})
			if err != nil {
				return err
			}
			if opts.json {
				return output(watch, opts, cmd.OutOrStdout())
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "listening: %s (turn %s) -> %s\n", watch.Target, watch.TurnID, watch.Listener)
			return err
		},
	}
}
