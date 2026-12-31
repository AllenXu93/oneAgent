//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/AllenXu93/oneAgent/pkg/workitem"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/spf13/cobra"
)

func workSearchCommand(opts *options) *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "search <keyword...>",
		Short: "search confirmed local work items",
		RunE: func(cmd *cobra.Command, args []string) error {
			query, err := workitem.NewSearchQuery(args, limit)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), workTimeout)
			defer cancel()
			items, err := session.SearchWork(ctx, workStateDir(opts), query)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if opts.json {
				return json.NewEncoder(out).Encode(items)
			}
			if len(items) == 0 {
				_, err := fmt.Fprintln(out, "No matching local work items.")
				return err
			}
			for _, item := range items {
				if err := printWorkItem(out, item, false); err != nil {
					return err
				}
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", workitem.DefaultSearchLimit, fmt.Sprintf("maximum results (1-%d)", workitem.MaxSearchLimit))
	return cmd
}
