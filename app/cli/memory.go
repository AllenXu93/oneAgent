//go:build darwin || linux

package cli

import (
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/AllenXu93/oneAgent/pkg/memory"
	"github.com/AllenXu93/oneAgent/session"
)

func memoryCommand(opts *options) *cobra.Command {
	var cwd, mlxDir, kind, until string
	var ttl time.Duration
	var pin bool
	group := &cobra.Command{Use: "memory", Short: "manage local project notes shared across sessions and worktrees",
		Long: `Project memory is off until enabled. New sessions receive core notes. Agents can
search and update details with the memory Skill. Send "记住：key=value" as a single message to save.
Notes go to the selected model as context. Do not save secrets.`}
	group.PersistentFlags().StringVar(&cwd, "cwd", ".", "project directory")
	addGroupHelp(group)
	run := func(cmd *cobra.Command, args []string) error {
		root, err := session.PrepareStateDir(session.Options{StateDir: opts.state})
		if err != nil {
			return err
		}
		s, err := memory.Open(root, cwd)
		if err != nil {
			return err
		}
		managed := os.Getenv(session.SessionIDEnv) != "" && (cmd.Name() == "learn" || cmd.Name() == "search")
		if managed {
			current, e := memory.Open(root, os.Getenv("ONEAGENT_PROJECT_DIR"))
			if e != nil || current.Key() != s.Key() {
				return fmt.Errorf("记忆 Skill 只能访问当前工作空间")
			}
		}
		var b memory.Book
		note := memory.Note{Kind: kind, Pinned: pin}
		if cmd.Name() == "learn" || cmd.Name() == "set" {
			note.Key, note.Text = args[0], args[1]
			now := time.Now()
			if cmd.Flags().Changed("ttl") {
				if ttl <= 0 || cmd.Flags().Changed("until") {
					return fmt.Errorf("请单独指定正数 --ttl 或 --until")
				}
				note.ExpiresAt = now.Add(ttl).UTC()
			} else if cmd.Flags().Changed("until") {
				if until == "" {
					return fmt.Errorf("截止时间不能为空")
				}
				note.ExpiresAt, err = memory.Deadline(until, now)
				if err != nil {
					return err
				}
			}
		}
		switch cmd.Name() {
		case "auto":
			if args[0] != "on" && args[0] != "off" {
				return fmt.Errorf("expected on or off")
			}
			b, err = s.Automatic(cmd.Context(), args[0] == "on")
		case "drain":
			_, err = s.DrainLocal(cmd.Context(), mlxDir)
			if err == nil {
				b, err = s.Read()
			}
		case "tidy":
			b, err = s.Tidy(cmd.Context())
		case "enable", "disable":
			b, err = s.Enable(cmd.Context(), cmd.Name() == "enable")
		case "learn":
			b, err = s.LearnNote(cmd.Context(), note, os.Getenv(session.SessionIDEnv), os.Getenv("ONEAGENT_TURN_ID"))
		case "set":
			b, err = s.SetNote(cmd.Context(), note)
		case "forget":
			b, err = s.Forget(cmd.Context(), args[0])
		default:
			b, err = s.Read()
		}
		if err != nil {
			return err
		}
		switch cmd.Name() {
		case "search":
			if managed {
				b.Notes, err = s.SkillSearch(b, args[0])
				if err != nil {
					return err
				}
			} else {
				b.Notes = b.Search(args[0])
			}
		case "recall":
			b.Notes = b.Recall(args[0])
		case "list":
			b.Notes = b.AllNotes()
		default:
			b.Notes = nil
		}
		b.Temporary = nil
		if opts.json {
			return output(b, opts, cmd.OutOrStdout())
		}
		fmt.Fprintf(cmd.OutOrStdout(), "project: %s  enabled: %t  auto: %t\n", b.Project, b.Enabled, !b.AutoSince.IsZero())
		if cmd.Name() == "status" || cmd.Name() == "auto" {
			stamp := func(t time.Time) string {
				if t.IsZero() {
					return "never"
				}
				return t.Local().Format(time.RFC3339)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "queue: %s\nlast processed: %s\nlast tidy: %s\n", s.QueueDir(), stamp(b.LastProcessed), stamp(b.LastTidy))
		}
		for _, n := range b.Notes {
			mark := " "
			if n.SourceTurn != "" {
				mark = "+"
			}
			if n.Dormant {
				mark = "-"
			}
			if n.Pinned {
				mark = "*"
			}
			label := n.Type()
			if n.Temporary() {
				label += " until " + n.ExpiresAt.Local().Format(time.RFC3339)
				if n.Expired(time.Now()) {
					label += " expired"
				}
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s %s\t%s\t[%s]\n", mark, n.Key, n.Text, label)
		}
		return nil
	}
	for _, spec := range []struct {
		use, help string
		n         int
	}{
		{"auto (on|off)", "queue completed turns for local extraction (requires a drain job)", 1},
		{"drain", "process queued turns with local rules or offline MLX", 0},
		{"tidy", "consolidate automatic notes and retire stale entries", 0},
		{"enable", "enable startup memory and explicit chat saves", 0},
		{"disable", "pause recall and chat saves without deleting notes", 0},
		{"status", "show project and enabled state", 0},
		{"learn KEY TEXT", "save a project note from the managed memory Skill", 2},
		{"set KEY TEXT", "create or replace a note (enable separately)", 2},
		{"list", "list all notes, newest first (* pinned, + auto, - dormant)", 0},
		{"search QUERY", "find notes by keyword even while disabled", 1},
		{"recall QUERY", "preview keyword matches and pins", 1},
		{"forget KEY", "delete all versions of a key, including any temporary override", 1},
	} {
		cmd := &cobra.Command{Use: spec.use, Short: spec.help, Args: cobra.ExactArgs(spec.n), RunE: run}
		if cmd.Name() == "drain" {
			cmd.Flags().StringVar(&mlxDir, "mlx-dir", "", "absolute directory with venv/ and model/")
		}
		if cmd.Name() == "set" || cmd.Name() == "learn" {
			cmd.Flags().StringVar(&kind, "type", "", "fact or preference (infer if omitted)")
			cmd.Flags().StringVar(&until, "until", "", "today, week, local YYYY-MM-DD HH:MM or RFC3339")
			cmd.Flags().DurationVar(&ttl, "ttl", 0, "temporary duration, e.g. 2h or 30m")
		}
		if cmd.Name() == "set" {
			cmd.Flags().BoolVar(&pin, "pin", false, "include at session start (at most 3)")
		}
		group.AddCommand(cmd)
	}
	return group
}
