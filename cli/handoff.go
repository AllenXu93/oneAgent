//go:build darwin || linux

package cli

import (
	"errors"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/gatewayclient"
	"github.com/AllenXu93/oneAgent/handoff"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/spf13/cobra"
)

func handoffCommand(opts *options) *cobra.Command {
	var req handoff.Request
	var group string
	var watch, all bool
	root := &cobra.Command{Use: "handoff", Short: "share workspace review snapshots through the gateway"}
	connect := func() (*gatewayclient.Client, error) {
		cfg, e := config.Load(opts.config)
		if e != nil {
			return nil, e
		}
		if !cfg.RemoteEnabled() {
			return nil, errors.New("configure and enable [remote].url and token")
		}
		return gatewayclient.Open(gatewayclient.Options{URL: cfg.Remote.URL, Token: cfg.Remote.Token, CA: cfg.Remote.CA})
	}
	scan := &cobra.Command{Use: "scan MACHINE:ENGINE:NATIVE_ID", Short: "show the original request, base, changed paths and target checkouts", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		c, e := connect()
		if e != nil {
			return e
		}
		ref, e := store.ParseRef(args[0])
		if e != nil {
			return e
		}
		s, e := c.ReviewScope(cmd.Context(), ref)
		if e != nil {
			return e
		}
		return output(s, opts, cmd.OutOrStdout())
	}}
	pub := &cobra.Command{Use: "publish MACHINE:ENGINE:NATIVE_ID [MESSAGE]", Short: "publish selected changes and your review request", Args: cobra.RangeArgs(1, 2), RunE: func(cmd *cobra.Command, args []string) error {
		c, e := connect()
		if e != nil {
			return e
		}
		ref, e := store.ParseRef(args[0])
		if e != nil {
			return e
		}
		if len(args) == 2 {
			req.Instruction = args[1]
		}
		if (req.Instruction == "") == (req.MessageRef == "") {
			return errors.New("provide your message or --message-ref")
		}
		if req.Machine == "" {
			req.Machine = ref.Machine
		}
		if all || len(req.Paths) != 0 {
			if all && len(req.Paths) > 0 {
				return errors.New("choose --all or --path")
			}
			s, e := c.ReviewScope(cmd.Context(), ref)
			if e != nil {
				return e
			}
			req.Base, req.SourceRevision = s.Base, s.SourceRevision
			if all {
				req.Paths = s.Paths
			}
		} else {
			req.UseWorkspace = true
		}
		rec, e := c.PublishReview(cmd.Context(), ref, req)
		if e != nil {
			return e
		}
		return output(rec, opts, cmd.OutOrStdout())
	}}
	pub.Flags().StringVar(&req.MessageRef, "message-ref", "", "copy a source user message by its scan ID")
	pub.Flags().BoolVar(&req.OmitRequirement, "omit-requirement", false, "send only your new message and selected code")
	pub.Flags().StringVar(&req.Engine, "engine", "agy", "review CLI")
	pub.Flags().StringVar(&req.Machine, "machine", "", "destination machine")
	pub.Flags().StringArrayVar(&req.Paths, "path", nil, "selected repository-relative path (repeatable)")
	pub.Flags().BoolVar(&all, "all", false, "include every reported change")
	start := &cobra.Command{Use: "start ID", Args: cobra.ExactArgs(1), Short: "restore the published snapshot and start or find its reviewer", RunE: func(cmd *cobra.Command, args []string) error {
		c, e := connect()
		if e != nil {
			return e
		}
		v, e := c.StartReview(cmd.Context(), args[0])
		if e != nil {
			return e
		}
		return output(v, opts, cmd.OutOrStdout())
	}}
	list := &cobra.Command{Use: "list", Args: cobra.NoArgs, Short: "list workspace review tasks", RunE: func(cmd *cobra.Command, _ []string) error {
		c, e := connect()
		if e != nil {
			return e
		}
		rev := ""
		for {
			v, e := c.ReviewFeed(cmd.Context(), group, rev)
			if e != nil {
				return e
			}
			if v.Tasks != nil {
				if e = output(v, opts, cmd.OutOrStdout()); e != nil {
					return e
				}
			}
			rev = v.Revision
			if !watch {
				return nil
			}
		}
	}}
	list.Flags().StringVar(&group, "workspace", "", "server workspace ID")
	list.Flags().BoolVar(&watch, "watch", false, "subscribe to changes")
	root.AddCommand(scan, pub, start, list)
	return root
}
