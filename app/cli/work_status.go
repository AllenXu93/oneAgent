//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/AllenXu93/oneAgent/session"
	"github.com/spf13/cobra"
)

func workStatusCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "count stored work receipts by engine, state, and source",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), workTimeout)
			defer cancel()
			counts, err := session.WorkReceiptCounts(ctx, workStateDir(opts))
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if opts.json {
				return json.NewEncoder(out).Encode(counts)
			}
			if len(counts) == 0 {
				_, err = fmt.Fprintln(out, "No stored work receipts.")
				return err
			}
			for _, r := range counts {
				source := "report"
				if r.Supplement {
					source = "supplement"
				}
				if _, err := fmt.Fprintf(out, "%s  %s  %s  %d\n", r.Engine, r.State, source, r.Count); err != nil {
					return err
				}
			}
			return nil
		},
	}
}
