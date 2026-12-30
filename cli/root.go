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
		fleetCommand(opts),
		attachCommand(opts),
		handoffCommand(opts),
		sessionCommand(opts),
		workspaceCommand(opts),
		workCommand(opts),
		memoryCommand(opts),
		cliCommand(opts),
		daemonCommand(opts),
		syncCommand(opts),
		serveCommand(opts),
		pricingCommand(opts),
		costCommand(opts),
		versionCommand(),
	)
	usageOnErrors(root)
	return root
}

// addGroupHelp gives a group its own "help [COMMAND]" subcommand. Cobra adds one to
// the root only, so without it "session help" is an unknown command. It stays hidden:
// the group already prints its help when run without arguments.
func addGroupHelp(group *cobra.Command) {
	group.AddCommand(&cobra.Command{
		Use:    "help [COMMAND]",
		Short:  "help about any command",
		Hidden: true,
		RunE: func(_ *cobra.Command, args []string) error {
			target, rest, err := group.Find(args)
			if err != nil {
				return err
			}
			if len(rest) > 0 {
				return fmt.Errorf("unknown help topic %q for %q", rest[0], target.CommandPath())
			}
			// Running the group's own -h initializes this; reaching it through "help"
			// does not, and its help would then differ by the -h flag.
			target.InitDefaultHelpFlag()
			return target.Help()
		},
	})
}

// usageOnErrors adds a usage line to argument and flag errors. Errors are printed
// without the full usage, and for these the syntax is what the user needs.
func usageOnErrors(root *cobra.Command) {
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return fmt.Errorf("%w\nusage: %s", err, cmd.UseLine())
	})
	var wrap func(*cobra.Command)
	wrap = func(cmd *cobra.Command) {
		if check := cmd.Args; check != nil {
			cmd.Args = func(c *cobra.Command, args []string) error {
				if err := check(c, args); err != nil {
					return fmt.Errorf("%w\nusage: %s", err, c.UseLine())
				}
				return nil
			}
		}
		for _, child := range cmd.Commands() {
			wrap(child)
		}
	}
	wrap(root)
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
