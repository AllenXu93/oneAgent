//go:build darwin || linux

package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func resolveCodexServiceTier(tier string, fast bool) (string, error) {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case "":
		if fast {
			return engine.CodexFast, nil
		}
		return "", nil
	case "default", "standard":
		if fast {
			return "", errors.New("--fast cannot be combined with --service-tier default")
		}
		return engine.CodexStandard, nil
	case "priority", "fast":
		return engine.CodexFast, nil
	default:
		return "", fmt.Errorf("unsupported --service-tier %q; choose default|standard|priority|fast", tier)
	}
}

func sendCommand(opts *options) *cobra.Command {
	var machine, model, effort, systemPrompt, serviceTier string
	var fast bool
	var envFlags, imageFlags []string
	cmd := &cobra.Command{
		Use:   "send S TEXT",
		Short: "send a message and print its receipt",
		Long:  "send a message and print its receipt\n\nOptions go before S. Everything after S is the message, even text that starts with -.",
		Args: func(cmd *cobra.Command, args []string) error {
			return cobra.ExactArgs(2)(cmd, dropDashAfterID(args))
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			args = dropDashAfterID(args)
			stdout := cmd.OutOrStdout()
			env, err := parseEnv(envFlags)
			if err != nil {
				return err
			}
			tier, err := resolveCodexServiceTier(serviceTier, fast)
			if err != nil {
				return err
			}
			params := session.SendParams{
				ID:   args[0],
				Turn: session.TurnSpec{Prompt: args[1], Images: imageFlags, Env: env, ServiceTier: tier},
			}
			if model != "" || effort != "" || systemPrompt != "" {
				params.Change = &session.SettingsChange{}
				if model != "" {
					params.Change.Model = &model
				}
				if effort != "" {
					params.Change.Effort = &effort
				}
				if systemPrompt != "" {
					params.Change.SystemPrompt = &systemPrompt
				}
			}
			if err := params.Validate(); err != nil {
				return err
			}
			if machine != "" {
				if len(env) > 0 || len(imageFlags) > 0 || systemPrompt != "" {
					return errors.New("--env, --image and --system-prompt cannot be combined with --machine")
				}
				command := store.Command{Kind: "send", ID: params.ID, Text: params.Turn.Prompt, Model: model, Effort: effort, ServiceTier: tier}
				if opts.json {
					return dispatch(machine, command, opts, stdout)
				}
				var sent session.SendResult
				if err := dispatchValue(machine, command, opts, &sent); err != nil {
					return err
				}
				return printReceipt(params.ID, sent.Mode, opts, stdout, sent)
			}
			manager, err := newManager(opts, false)
			if err != nil {
				return err
			}
			params.ID, err = manager.ManagedConversationID(cmd.Context(), params.ID)
			if err != nil {
				return err
			}
			sent, err := manager.Send(cmd.Context(), params)
			if err != nil {
				return err
			}
			return printReceipt(args[0], sent.Mode, opts, stdout, sent)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&machine, "machine", "", "run on that machine's daemon")
	flags.StringVar(&model, "model", "", "switch model from the next turn")
	flags.StringVar(&effort, "effort", "", "switch effort from the next turn: "+strings.Join(engine.Efforts, "|"))
	flags.BoolVar(&fast, "fast", false, "use Codex Fast mode (priority service tier) for this turn")
	flags.StringVar(&serviceTier, "service-tier", "", "Codex speed tier for this turn: default|priority (aliases: standard|fast)")
	flags.StringArrayVar(&envFlags, "env", nil, "environment for this turn: NAME=VALUE (repeatable; implies queuing)")
	flags.StringVar(&systemPrompt, "system-prompt", "", "replace the session's system prompt from this message on")
	flags.StringArrayVar(&imageFlags, "image", nil, "image for this turn, by path (repeatable; implies queuing)")
	// Flags end at S, so TEXT may contain anything.
	flags.SetInterspersed(false)
	return cmd
}

func setCommand(opts *options) *cobra.Command {
	var name, model, effort, approval string
	var labelFlags, unlabelFlags []string
	cmd := &cobra.Command{
		Use:   "set S",
		Short: "change the name, model, effort, approval mode or labels for the next turn",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			labels, err := parseLabels(labelFlags)
			if err != nil {
				return err
			}
			if labels == nil {
				labels = map[string]string{}
			}
			for _, key := range unlabelFlags {
				if key == "" {
					return errors.New("--unlabel needs a label name")
				}
				labels[key] = ""
			}
			if len(labels) == 0 {
				labels = nil
			}
			manager, err := newManager(opts, false)
			if err != nil {
				return err
			}
			id, err := manager.ManagedConversationID(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			changed, err := manager.Set(cmd.Context(), session.SetParams{
				ID: id, Name: name, Approval: approval, Model: model, Effort: effort, Labels: labels,
			})
			if err != nil {
				return err
			}
			return printSession(changed, opts, cmd.OutOrStdout())
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&approval, "approval", "", "idle local session: default (preserve native on resume), interactive, no-tools or bypass (unsafe)")
	flags.StringVar(&name, "name", "", "new name for the session")
	flags.StringVar(&model, "model", "", "model for the next turn")
	flags.StringVar(&effort, "effort", "", "effort for the next turn: "+strings.Join(engine.Efforts, "|"))
	flags.StringArrayVar(&labelFlags, "label", nil, "set or replace a label: NAME=VALUE (repeatable)")
	flags.StringArrayVar(&unlabelFlags, "unlabel", nil, "remove a label (repeatable)")
	return cmd
}

func compactCommand(opts *options) *cobra.Command {
	var machine string
	cmd := &cobra.Command{
		Use:   "compact S",
		Short: "compact the context after the current turn",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout := cmd.OutOrStdout()
			id := args[0]
			if machine != "" {
				return dispatch(machine, store.Command{Kind: "compact", ID: id}, opts, stdout)
			}
			manager, err := newManager(opts, false)
			if err != nil {
				return err
			}
			id, err = manager.ManagedConversationID(cmd.Context(), id)
			if err != nil {
				return err
			}
			queued, err := manager.Compact(cmd.Context(), id)
			if err != nil {
				return err
			}
			return printReceipt(queued.ID, queued.Mode, opts, stdout, queued)
		},
	}
	cmd.Flags().StringVar(&machine, "machine", "", "run on that machine's daemon")
	return cmd
}

func stopCommand(opts *options) *cobra.Command {
	var machine string
	cmd := &cobra.Command{
		Use:   "stop S",
		Short: "stop the session",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout := cmd.OutOrStdout()
			id := args[0]
			if machine != "" {
				return dispatch(machine, store.Command{Kind: "stop", ID: id}, opts, stdout)
			}
			manager, err := newManager(opts, false)
			if err != nil {
				return err
			}
			id, err = manager.ManagedConversationID(cmd.Context(), id)
			if err != nil {
				return err
			}
			stopped, err := manager.Stop(cmd.Context(), id)
			if err != nil {
				return err
			}
			return printSession(stopped, opts, stdout)
		},
	}
	cmd.Flags().StringVar(&machine, "machine", "", "run on that machine's daemon")
	return cmd
}

// archiveCommand builds archive and unarchive. Supported drivers also archive natively.
// Nothing is stopped or deleted. S is a managed ID or engine:native_id.
func archiveCommand(opts *options, undo bool) *cobra.Command {
	use, short := "archive S", "archive a session in oneAgent and supported agents"
	if undo {
		use, short = "unarchive S", "restore a session in oneAgent and supported agents"
	}
	return &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
			ctx := cmd.Context()
			id := args[0]
			manager, db, err := openLocal(opts, stderr)
			if err != nil {
				return err
			}
			defer db.Close()
			if store.IsLocalRef(id) {
				ref, err := store.ParseLocalRef(id)
				if err != nil {
					return err
				}
				if _, err = manager.ArchiveLocal(ctx, db, "", local.Key{Engine: ref.Engine, NativeID: ref.NativeID}, !undo); err != nil {
					return err
				}
				row, err := db.GetSession(ctx, ref)
				if err != nil {
					return err
				}
				return output(row, opts, stdout)
			}
			found, err := manager.ArchiveLocal(ctx, db, id, local.Key{}, !undo)
			if err != nil {
				return err
			}
			return printSession(found, opts, stdout)
		},
	}
}
