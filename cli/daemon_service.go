//go:build darwin || linux

package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/AllenXu93/oneAgent/daemon"
)

// stopDaemonOnThisStateDir stops a daemon that is already serving the state
// directory, such as one started by hand. A running daemon holds the lock the
// service needs, so this happens after the old service is unloaded and before
// the new one starts.
func stopDaemonOnThisStateDir(stateDir string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return daemon.Stop(ctx, stateDir)
}

// daemonServiceArgs is the command line the login service runs: this program,
// the daemon subcommand, and the config and state directory the install
// command was given. A flag left at its default stays out, so the service uses
// the same defaults as the command line it was installed from.
func daemonServiceArgs(opts *options) ([]string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	args := []string{exe, "daemon"}
	if opts.config != "" {
		args = append(args, "--config", opts.config)
	}
	if opts.state != "" {
		args = append(args, "--state-dir", opts.state)
	}
	return args, nil
}

// runServiceCommand runs the platform's service tool. Its output is folded into
// the error, since that is where the tool says what it did not like.
func runServiceCommand(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func daemonInstallCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "install",
		Short: "install the daemon as a login service and start it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			program, err := daemonServiceArgs(opts)
			if err != nil {
				return err
			}
			path, err := installDaemonService(program, opts.state)
			if err != nil {
				return err
			}
			return output(map[string]string{"installed": path}, opts, cmd.OutOrStdout())
		},
	}
}

func daemonUninstallCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: "stop the daemon and remove its login service",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Unload the service first: launchd restarts a daemon that exits
			// while its agent is still loaded, so stopping it first would only
			// bring it back.
			path, err := uninstallDaemonService()
			if err != nil {
				return err
			}
			if err := stopDaemonOnThisStateDir(opts.state); err != nil {
				return err
			}
			return output(map[string]string{"removed": path}, opts, cmd.OutOrStdout())
		},
	}
}
