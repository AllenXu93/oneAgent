//go:build darwin || linux

package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

// newRoot builds the command tree. Every call gets fresh flag values, which is what
// lets a host and the tests call Main repeatedly in one process.
func newRoot(opts *options) *cobra.Command {
	root := &cobra.Command{
		Use:           "oneagent",
		Short:         "Manage Agent CLI sessions (macOS/Linux)",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.CompletionOptions.DisableDefaultCmd = true

	flags := root.PersistentFlags()
	flags.StringVar(&opts.state, "state-dir", "", "state directory")
	flags.StringVar(&opts.config, "config", "", "config file")
	flags.BoolVar(&opts.json, "json", false, "print JSON instead of text")

	root.AddCommand(
		newCommand(opts),
		sessionCommand(opts),
		cliCommand(opts),
		daemonCommand(opts),
		syncCommand(opts),
		versionCommand(),
		workerCommand(opts),
	)
	return root
}

func versionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "print the version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), version())
			return err
		},
	}
}
