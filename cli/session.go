//go:build darwin || linux

package cli

import (
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AllenXu93/oneAgent/session"
)

// sessionCommand is the group of commands that act on one session or list them.
func sessionCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "session",
		Short: "list, inspect and control sessions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(
		listCommand(opts),
		searchCommand(opts),
		showCommand(opts),
		readCommand(opts),
		followCommand(opts),
		waitCommand(opts),
		listenCommand(opts),
		sendCommand(opts),
		setCommand(opts),
		compactCommand(opts),
		stopCommand(opts),
		archiveCommand(opts, false),
		archiveCommand(opts, true),
	)
	addGroupHelp(cmd)
	return cmd
}

// absDir turns the empty string into no filter and a relative path into an absolute
// one, so it compares with the absolute CWDs that sessions record.
func absDir(dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	return filepath.Abs(dir)
}

// dropDashAfterID removes a -- between S and TEXT. Parsing has already stopped at S, so
// it arrives as an argument, and people write it out of habit before dash-leading text.
func dropDashAfterID(args []string) []string {
	if len(args) == 3 && args[1] == "--" {
		return []string{args[0], args[2]}
	}
	return args
}

// parseEnv turns repeated --env NAME=VALUE options into the map a turn runs with. A
// value may be empty; without = is a mistake, not a request to unset.
func parseEnv(values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	env := make(map[string]string, len(values))
	for _, value := range values {
		key, val, ok := strings.Cut(value, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("--env needs NAME=VALUE, not %q", value)
		}
		env[key] = val
	}
	return env, nil
}

// parseLabels turns repeated --label NAME=VALUE options into the map a session carries.
func parseLabels(values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	labels := make(map[string]string, len(values))
	for _, value := range values {
		key, val, ok := strings.Cut(value, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("--label needs NAME=VALUE, not %q", value)
		}
		labels[key] = val
	}
	return labels, nil
}

// withoutEnv drops environment values from what a command prints. They can hold a
// credential minted for one turn, and the metadata file already keeps them. The names
// a session filters by are worker configuration, not something a host prints either.
func withoutEnv(s session.Session) session.Session {
	s.Env = nil
	s.EnvNames = nil
	if s.Active != nil {
		active := *s.Active
		active.Env = nil
		s.Active = &active
	}
	if s.Queue != nil {
		queue := append([]session.Job(nil), s.Queue...)
		for i := range queue {
			queue[i].Env = nil
		}
		s.Queue = queue
	}
	return s
}

// labelParts renders labels as name=value, in a stable order.
func labelParts(labels map[string]string) []string {
	parts := make([]string, 0, len(labels))
	for _, key := range sortedKeys(labels) {
		parts = append(parts, key+"="+labels[key])
	}
	return parts
}

// sortedKeys returns a map's keys in order, so printed labels do not move around.
func sortedKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// printReceipt says what happened to a message: steered, queued or started.
func printReceipt(id, mode string, opts *options, stdout io.Writer, value any) error {
	if opts.json {
		return output(value, opts, stdout)
	}
	_, err := fmt.Fprintln(stdout, id, mode)
	return err
}
