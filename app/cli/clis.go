//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/clis"
)

// applyConfigBins lets the [bin] table reach the commands that do not create a
// Manager. Without it, `oneagent cli list/install/upgrade/models/usage` would ignore
// the configured paths and look only on PATH.
func applyConfigBins(opts *options) error {
	cfg, err := config.Load(opts.config)
	if err != nil {
		return err
	}
	// Set even when there is no [bin] table: a previous load in this process
	// may have left overrides behind, and the config is the only source.
	engine.SetBinOverrides(cfg.Bin)
	return nil
}

// cliCommand is the group of commands about the agent CLIs themselves.
func cliCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cli",
		Short: "install, upgrade and inspect the Agent CLIs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(
		cliListCommand(opts),
		installCommand(opts),
		upgradeCommand(opts),
		modelsCommand(opts),
		usageCommand(opts),
	)
	addGroupHelp(cmd)
	return cmd
}

func modelsCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "models NAME",
		Short: "list the models a CLI offers",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout := cmd.OutOrStdout()
			if err := applyConfigBins(opts); err != nil {
				return err
			}
			list, err := clis.Models(context.Background(), clis.ModelsParams{Name: args[0]})
			if err != nil {
				return err
			}
			if opts.json {
				return output(list, opts, stdout)
			}
			fmt.Fprintf(stdout, "source: %s", list.Source)
			if list.Default != "" {
				fmt.Fprintf(stdout, "  default: %s", list.Default)
			}
			fmt.Fprintln(stdout)
			table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(table, "MODEL\tNAME\tEFFORTS\tIMAGES")
			for _, m := range list.Models {
				images := "no"
				if m.Images {
					images = "yes"
				}
				fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", m.ID, m.Name, strings.Join(m.Efforts, ","), images)
			}
			return table.Flush()
		},
	}
}

func cliListCommand(opts *options) *cobra.Command {
	var all, check, remote bool
	var machine string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "list installed CLIs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout := cmd.OutOrStdout()
			if remote || machine != "" {
				if !remote || machine == "" {
					return errors.New("--remote and --machine go together")
				}
				if all || check {
					return errors.New("--remote cannot be combined with --all or --check: the other machine only reports installed CLIs")
				}
				return listRemoteCLIs(machine, opts, stdout)
			}
			if err := applyConfigBins(opts); err != nil {
				return err
			}
			infos, err := clis.List(context.Background(), clis.ListParams{All: all, Check: check})
			if err != nil {
				return err
			}
			if opts.json {
				return output(infos, opts, stdout)
			}
			table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
			header := "CLI\tVERSION\tPATH"
			if check {
				header += "\tLATEST"
			}
			if all {
				header += "\tINSTALL"
			}
			fmt.Fprintln(table, header)
			for _, info := range infos {
				version, path := info.Version, info.Path
				if !info.Installed {
					version, path = "not installed", "-"
				}
				row := info.CLI + "\t" + version + "\t" + path
				if check {
					latest := info.Latest
					if info.CheckError != "" {
						latest = "?"
					}
					row += "\t" + latest
				}
				if all {
					row += "\t" + strings.TrimPrefix(info.Install, "sh -c ")
				}
				fmt.Fprintln(table, row)
			}
			return table.Flush()
		},
	}
	flags := cmd.Flags()
	flags.BoolVar(&all, "all", false, "also list the CLIs that are not installed, with the install command")
	flags.BoolVar(&check, "check", false, "look up the latest version (network access)")
	flags.BoolVar(&remote, "remote", false, "read the CLIs and models reported by another machine's daemon")
	flags.StringVar(&machine, "machine", "", "machine name (with --remote)")
	return cmd
}

// runParams prints each command before it runs. With --json the command's own output
// goes to stderr, so stdout stays one JSON document.
func runParams(name string, dryRun bool, opts *options, stdout, stderr io.Writer) clis.RunParams {
	p := clis.RunParams{Name: name, DryRun: dryRun, Out: stdout, Err: stderr}
	if opts.json {
		p.Out = stderr
	}
	p.Planned = func(a clis.Action) {
		if opts.json {
			return
		}
		if a.URL != "" {
			fmt.Fprintf(stdout, "download: %s\nsha256: %s\n", a.URL, a.SHA256)
		}
		fmt.Fprintln(stdout, "run:", strings.Join(a.Command, " "))
	}
	return p
}

func installCommand(opts *options) *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "install NAME",
		Short: "install one",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
			if err := applyConfigBins(opts); err != nil {
				return err
			}
			action, err := clis.Install(context.Background(), runParams(args[0], dryRun, opts, stdout, stderr))
			if err != nil {
				return err
			}
			if opts.json {
				return output(action, opts, stdout)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the command without running it")
	return cmd
}

func upgradeCommand(opts *options) *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "upgrade [NAME]",
		Short: "upgrade one, or all installed ones",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
			if err := applyConfigBins(opts); err != nil {
				return err
			}
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			actions, err := clis.Upgrade(context.Background(), runParams(name, dryRun, opts, stdout, stderr))
			if opts.json && actions != nil {
				if outErr := output(actions, opts, stdout); err == nil {
					err = outErr
				}
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the command without running it")
	return cmd
}

func usageCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "usage [NAME]",
		Short: "show subscription usage",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout := cmd.OutOrStdout()
			if err := applyConfigBins(opts); err != nil {
				return err
			}
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			reports, err := clis.Usage(context.Background(), clis.UsageParams{Name: name})
			if err != nil {
				return err
			}
			if opts.json {
				return output(reports, opts, stdout)
			}
			for _, r := range reports {
				label := r.CLI
				if label == "agy" {
					label = "Antigravity"
				}
				switch {
				case !r.Supported:
					fmt.Fprintf(stdout, "%s: unsupported\n", label)
				case r.Error != "":
					fmt.Fprintf(stdout, "%s: failed: %s\n", label, r.Error)
				default:
					plan := r.Usage.Plan
					if plan == "" && len(r.Usage.Windows) == 0 {
						plan = "no subscription quota available"
					}
					fmt.Fprintln(stdout, strings.TrimSpace(label+": "+plan))
					for _, w := range r.Usage.Windows {
						if w.Disabled {
							fmt.Fprintf(stdout, "  %s: disabled\n", w.Name)
							continue
						}
						resets := w.Resets
						if !w.ResetsAt.IsZero() {
							resets = w.ResetsAt.Local().Format("01-02 15:04")
						}
						if resets != "" {
							resets = ", resets " + resets
						}
						fmt.Fprintf(stdout, "  %s: %.0f%% used%s\n", w.Name, w.UsedPercent, resets)
					}
				}
			}
			return nil
		},
	}
	return cmd
}
