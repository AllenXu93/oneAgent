//go:build darwin || linux

package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/pkg/workinstruction"
	"github.com/BurntSushi/toml"
	"github.com/spf13/cobra"
)

func workInstructionsCommand() *cobra.Command {
	group := &cobra.Command{Use: "instructions", Short: "manage the optional personal agent instruction"}
	group.AddCommand(&cobra.Command{
		Use: "generate ENGINE", Short: "print the work-report rule for a supported agent CLI",
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		ValidArgs: workinstruction.Engines(),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, rule, err := installedWorkInstruction(cmd, args[0])
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.OutOrStdout(), rule)
			return err
		},
	}, changeWorkInstructionCommand("install"), changeWorkInstructionCommand("remove"))
	addGroupHelp(group)
	return group
}

func changeWorkInstructionCommand(action string) *cobra.Command {
	var apply bool
	cmd := &cobra.Command{
		Use: action + " ENGINE", Short: action + " the managed rule for a supported agent CLI",
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		ValidArgs: workinstruction.Engines(),
		RunE: func(cmd *cobra.Command, args []string) error {
			engine := args[0]
			root, err := instructionHome(engine)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			var executable, rule string
			if action == "install" {
				executable, rule, err = installedWorkInstruction(cmd, engine)
				if err != nil {
					return err
				}
				if _, err := fmt.Fprintf(out, "%s (%s)\n", version(), executable); err != nil {
					return err
				}
			}
			changes, err := workinstruction.Plan(engine, root, rule)
			if err != nil {
				return err
			}
			for _, change := range changes {
				if _, err := fmt.Fprintln(out, change.Path); err != nil {
					return err
				}
				if !change.Changed() {
					if _, err := fmt.Fprintln(out, "No changes."); err != nil {
						return err
					}
					continue
				}
				if apply {
					if err := change.Apply(); err != nil {
						return err
					}
					if _, err := fmt.Fprintln(out, "Updated managed instructions."); err != nil {
						return err
					}
				} else {
					if err := printInstructionDiff(out, change); err != nil {
						return err
					}
				}
			}
			if !apply {
				_, err = fmt.Fprintln(out, "Preview only. Use --apply to write the changes.")
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "write the managed instruction changes")
	return cmd
}

func installedWorkInstruction(cmd *cobra.Command, engine string) (string, string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", "", err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return "", "", err
	}
	configPath, err := cmd.Flags().GetString("config")
	if err != nil {
		return "", "", err
	}
	roots, err := instructionWorkRoots(configPath)
	if err != nil {
		return "", "", err
	}
	rule, err := workinstruction.Template(executable, engine, roots...)
	return executable, rule, err
}

func instructionHome(engine string) (string, error) {
	var env, dir, subdir string
	switch engine {
	case "codex":
		env, dir = "CODEX_HOME", ".codex"
	case "claude":
		env, dir = "CLAUDE_CONFIG_DIR", ".claude"
	case "gemini":
		env, dir, subdir = "GEMINI_CLI_HOME", ".gemini", ".gemini"
	case "agy":
		dir = ".gemini"
	case "pi":
		env, dir = "PI_CODING_AGENT_DIR", ".pi/agent"
	case "grok":
		env, dir = "GROK_HOME", ".grok"
	case "opencode":
		env, dir, subdir = "XDG_CONFIG_HOME", ".config/opencode", "opencode"
	default:
		return "", fmt.Errorf("unsupported work instruction engine %q", engine)
	}
	if configured := os.Getenv(env); configured != "" {
		return filepath.Join(configured, subdir), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, dir), nil
}

func instructionWorkRoots(path string) ([]string, error) {
	explicit := path != ""
	if !explicit {
		var err error
		path, err = config.DefaultPath()
		if err != nil {
			return nil, err
		}
	}
	var settings struct {
		Work struct {
			Roots []string `toml:"roots"`
		} `toml:"work"`
	}
	if _, err := toml.DecodeFile(path, &settings); err != nil {
		if !explicit && errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("could not read [work].roots from %s", path)
	}
	if len(settings.Work.Roots) == 0 {
		return nil, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var roots []string
	for _, root := range settings.Work.Roots {
		if root == "~" {
			root = home
		} else if strings.HasPrefix(root, "~/") {
			root = filepath.Join(home, root[2:])
		}
		if !filepath.IsAbs(root) || strings.ContainsRune(root, '`') || strings.ContainsFunc(root, unicode.IsControl) {
			continue
		}
		root = filepath.Clean(root)
		if rel, err := filepath.Rel(home, root); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			root = filepath.Join("~", rel)
		}
		roots = append(roots, root)
	}
	return roots, nil
}

func printInstructionDiff(out io.Writer, change workinstruction.Change) error {
	for _, part := range []struct{ prefix, text string }{{"-", change.Removed}, {"+", change.Added}} {
		if part.text == "" {
			continue
		}
		for _, line := range strings.Split(strings.TrimSuffix(part.text, "\n"), "\n") {
			if _, err := fmt.Fprintln(out, part.prefix+line); err != nil {
				return err
			}
		}
	}
	return nil
}
