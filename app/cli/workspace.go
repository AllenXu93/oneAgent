//go:build darwin || linux

package cli

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/session"
)

// workspaceCommand is the group of commands about the named places to work.
func workspaceCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "workspace",
		Short: "manage named workspaces",
		Long: "manage named workspaces\n\nA workspace is a directory or a git repository, registered on this machine.\n" +
			"A session in any worktree of a git workspace belongs to it.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(
		workspaceListCommand(opts),
		workspaceCreateCommand(opts),
		workspaceDirsCommand(opts),
		workspaceShowCommand(opts),
		workspaceRemoveCommand(opts),
	)
	addGroupHelp(cmd)
	return cmd
}

func workspaceListCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "list the workspaces on this machine",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			stdout := cmd.OutOrStdout()
			registry, err := session.WorkspaceRegistry(opts.state)
			if err != nil {
				return err
			}
			entries := registry.List()
			if opts.json {
				return output(entries, opts, stdout)
			}
			if len(entries) == 0 {
				fmt.Fprintln(stdout, "no workspaces; create one with oneagent workspace create --cwd DIR NAME")
				return nil
			}
			table := [][]string{}
			for _, w := range entries {
				table = append(table, []string{w.Name, w.ID, w.Kind, w.Path})
			}
			printTable(stdout, []string{"NAME", "ID", "KIND", "PATH"}, table)
			return nil
		},
	}
}

func workspaceCreateCommand(opts *options) *cobra.Command {
	var cwd, id string
	var addDirs []string
	cmd := &cobra.Command{
		Use:   "create NAME",
		Short: "register a directory or a git repository",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			registry, err := session.WorkspaceRegistry(opts.state)
			if err != nil {
				return err
			}
			var created workspace.Workspace
			if len(addDirs) > 0 {
				primary := cwd
				if primary == "" {
					primary = "."
				}
				paths := append([]string{primary}, addDirs...)
				created, err = registry.CreateDirectoriesWithID(args[0], id, paths)
			} else {
				created, err = registry.CreateWithID(args[0], cwd, id)
			}
			if err != nil {
				return err
			}
			return printWorkspace(created, opts, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&cwd, "cwd", "", "directory or git repository (default: the current directory)")
	cmd.Flags().StringArrayVar(&addDirs, "add-dir", nil, "additional directory to include in the workspace (repeatable)")
	cmd.Flags().StringVar(&id, "id", "", "cross-machine ID (default: the git remote, or name:NAME)")
	return cmd
}

func workspaceDirsCommand(opts *options) *cobra.Command {
	var addDirs, rmDirs []string
	cmd := &cobra.Command{
		Use:   "dirs NAME",
		Short: "list or update directories in a workspace",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			registry, err := session.WorkspaceRegistry(opts.state)
			if err != nil {
				return err
			}
			found, err := registry.Get(args[0])
			if err != nil {
				return err
			}
			if len(addDirs) == 0 && len(rmDirs) == 0 {
				return printWorkspace(found, opts, cmd.OutOrStdout())
			}
			canon := func(p string) string {
				if abs, err := filepath.Abs(p); err == nil {
					p = abs
				}
				if real, err := filepath.EvalSymlinks(p); err == nil {
					return real
				}
				return filepath.Clean(p)
			}
			removeSet := map[string]bool{}
			for _, d := range rmDirs {
				if d = strings.TrimSpace(d); d != "" {
					removeSet[canon(d)] = true
					removeSet[filepath.Clean(d)] = true
				}
			}
			var next []string
			seen := map[string]bool{}
			for _, d := range found.Directories() {
				c := canon(d.Path)
				if removeSet[c] || removeSet[filepath.Clean(d.Path)] {
					continue
				}
				if !seen[c] {
					seen[c] = true
					next = append(next, d.Path)
				}
			}
			for _, d := range addDirs {
				d = strings.TrimSpace(d)
				if d == "" {
					continue
				}
				c := canon(d)
				if !seen[c] {
					seen[c] = true
					next = append(next, d)
				}
			}
			if err := registry.SetDirectories(args[0], next); err != nil {
				return err
			}
			updated, err := registry.Get(args[0])
			if err != nil {
				return err
			}
			return printWorkspace(updated, opts, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringArrayVar(&addDirs, "add", nil, "directory to add to the workspace (repeatable)")
	cmd.Flags().StringArrayVar(&rmDirs, "rm", nil, "directory to remove from the workspace (repeatable)")
	return cmd
}

func workspaceShowCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "show NAME",
		Short: "show one workspace",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			registry, err := session.WorkspaceRegistry(opts.state)
			if err != nil {
				return err
			}
			found, err := registry.Get(args[0])
			if err != nil {
				return err
			}
			return printWorkspace(found, opts, cmd.OutOrStdout())
		},
	}
}

func workspaceRemoveCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:     "remove NAME",
		Aliases: []string{"rm"},
		Short:   "forget a workspace (sessions and files stay)",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout := cmd.OutOrStdout()
			registry, err := session.WorkspaceRegistry(opts.state)
			if err != nil {
				return err
			}
			if err = registry.Remove(args[0]); err != nil {
				return err
			}
			if opts.json {
				return output(map[string]string{"removed": args[0]}, opts, stdout)
			}
			fmt.Fprintln(stdout, "removed", args[0])
			return nil
		},
	}
}

// printWorkspace shows one workspace as labeled lines. --json gives the whole entry.
func printWorkspace(w workspace.Workspace, opts *options, stdout io.Writer) error {
	if opts.json {
		return output(w, opts, stdout)
	}
	table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintf(table, "name\t%s\n", w.Name)
	fmt.Fprintf(table, "id\t%s\n", w.ID)
	fmt.Fprintf(table, "kind\t%s\n", w.Kind)
	fmt.Fprintf(table, "path\t%s\n", w.Path)
	for _, directory := range w.AdditionalDirectories {
		fmt.Fprintf(table, "directory\t%s\n", directory.Path)
	}
	if w.Repo != "" && w.Repo != w.Path {
		fmt.Fprintf(table, "repo\t%s\n", w.Repo)
	}
	if !w.Created.IsZero() {
		fmt.Fprintf(table, "created\t%s\n", w.Created.Local().Format("2006-01-02 15:04"))
	}
	return table.Flush()
}
