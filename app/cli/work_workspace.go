//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/AllenXu93/oneAgent/pkg/daemonclient"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/spf13/cobra"
)

func workResolveCommand(opts *options, show bool) *cobra.Command {
	cmd := &cobra.Command{
		Use: "resolve <id|absolute-output|delivery-url>", Short: "resolve a work item using verified identity", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), workTimeout)
			defer cancel()
			item, err := session.ResolveWork(ctx, workStateDir(opts), args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if opts.json {
				return json.NewEncoder(out).Encode(item)
			}
			if show {
				return printWorkItem(out, item, true)
			}
			_, err = fmt.Fprintln(out, item.ID)
			return err
		},
	}
	if show {
		cmd.Use = "show <id|absolute-output|delivery-url>"
		cmd.Short = "show the primary report, progress, outputs and references"
	}
	return cmd
}

func printWorkItem(out io.Writer, item store.WorkItem, showSources bool) error {
	var display strings.Builder
	fmt.Fprintf(&display, "%s  %s\n", item.ID, item.Goal)
	if item.Progress != "" {
		fmt.Fprintf(&display, "  %s\n", item.Progress)
	}
	if item.Next != "" {
		fmt.Fprintf(&display, "  Next: %s\n", item.Next)
	}
	if showSources && item.Primary != "" {
		fmt.Fprintf(&display, "  Primary: %s\n", item.Primary)
	}
	for _, output := range item.Outputs {
		label := "Output"
		if !filepath.IsAbs(output) && !strings.HasPrefix(output, "https://") {
			label = "Output (relative path)"
		}
		fmt.Fprintf(&display, "  %s: %s\n", label, output)
	}
	for _, ref := range item.References {
		fmt.Fprintf(&display, "  Reference only: %s\n", ref)
	}
	if showSources && len(item.Sources) != 0 {
		w := tabwriter.NewWriter(&display, 0, 0, 2, ' ', 0)
		for _, source := range item.Sources {
			fmt.Fprintf(w, "  %s\t%s\t%s\t%s", source.Origin, source.ID, source.UpdatedAt.Format("2006-01-02 15:04:05Z07:00"), source.Progress)
			if source.Goal != item.Goal {
				fmt.Fprintf(w, "\tGoal: %s", source.Goal)
			}
			fmt.Fprintln(w)
		}
		_ = w.Flush()
	}
	_, err := fmt.Fprint(out, display.String())
	return err
}

func workPrepareCommand(opts *options) *cobra.Command {
	var root string
	var create bool
	cmd := &cobra.Command{
		Use: "prepare <id|absolute-output|task-directory-name>", Short: "reuse a work directory or explicitly prepare a new one", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if create != (root != "") || root != "" && !filepath.IsAbs(root) {
				return fmt.Errorf("new work requires --new and an absolute --root")
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), workTimeout)
			defer cancel()
			client, err := daemonclient.ConnectWork(daemonclient.Options{StateDir: workStateDir(opts)})
			if err != nil {
				return workConnectError(err)
			}
			defer client.Close()
			result, err := client.PrepareWork(ctx, store.WorkPrepareRequest{Selector: args[0], Root: root})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if opts.json {
				return json.NewEncoder(out).Encode(result)
			}
			_, err = fmt.Fprintln(out, result.Directory)
			return err
		},
	}
	cmd.Flags().BoolVar(&create, "new", false, "prepare a named directory and its primary report")
	cmd.Flags().StringVar(&root, "root", "", "authorized parent directory for a new item")
	return cmd
}

func workAttachCommand(opts *options) *cobra.Command {
	var kind string
	cmd := &cobra.Command{
		Use: "attach <id|absolute-output> <file>", Short: "link a local file to an item", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if kind != "output" && kind != "reference" {
				return fmt.Errorf("--kind must be output or reference")
			}
			path, err := filepath.Abs(args[1])
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), workTimeout)
			defer cancel()
			client, err := daemonclient.ConnectWork(daemonclient.Options{StateDir: workStateDir(opts)})
			if err != nil {
				return workConnectError(err)
			}
			defer client.Close()
			item, err := client.AttachWork(ctx, store.WorkAttachRequest{Selector: args[0], Path: path, Kind: kind})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if opts.json {
				return json.NewEncoder(out).Encode(item)
			}
			return printWorkItem(out, item, true)
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", "required file role: output or reference")
	return cmd
}
