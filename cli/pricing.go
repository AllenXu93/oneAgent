//go:build darwin || linux

package cli

import (
	"fmt"
	"io"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/AllenXu93/oneAgent/pricing"
)

// pricingCommand shows the static price table the cost estimates come from. With
// a model argument it resolves that model the way session cost lookup does,
// aliases included, and says when no row matches.
func pricingCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "pricing [MODEL]",
		Short: "show the token price table, or one model's rates",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			stdout := cmd.OutOrStdout()
			if len(args) > 0 {
				return printModelPricing(args[0], opts, stdout)
			}
			rows := pricing.List()
			if opts.json {
				return output(rows, opts, stdout)
			}
			fmt.Fprintf(stdout, "%-22s %10s %12s %12s %12s\n", "MODEL", "INPUT/M", "OUTPUT/M", "CACHE-READ/M", "CACHE-WRITE/M")
			for _, r := range rows {
				fmt.Fprintf(stdout, "%-22s %10s %12s %12s %12s\n", r.Model, rate(r.InputPerM), rate(r.OutputPerM), rate(r.CacheReadPerM), rate(r.CacheWritePerM))
			}
			fmt.Fprintln(stdout, "-- USD per million tokens, list prices; usage events are priced at read time")
			return nil
		},
	}
}

func printModelPricing(model string, opts *options, stdout io.Writer) error {
	type answer struct {
		Model  string         `json:"model"`
		Rates  *pricing.Rates `json:"rates,omitempty"`
		Priced bool           `json:"priced"`
	}
	rates, ok := pricing.PriceForModel(model)
	got := answer{Model: model, Priced: ok}
	if ok {
		got.Rates = &rates
	}
	if opts.json {
		return output(got, opts, stdout)
	}
	if !ok {
		fmt.Fprintf(stdout, "%s: no rate row\n", model)
		return nil
	}
	fmt.Fprintf(stdout, "%s → %s (%s): input $%.4g, output $%.4g, cache read $%.4g, cache write $%.4g per M tokens\n",
		model, rates.Model, rates.Provider, rates.InputPerM, rates.OutputPerM, rates.CacheReadPerM, rates.CacheWritePerM)
	return nil
}

func rate(perM float64) string {
	return "$" + strconv.FormatFloat(perM, 'f', -1, 64)
}
