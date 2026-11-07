//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/spf13/cobra"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pricing"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// costCommand reports token usage and its cost by day, week or month. The sums
// come from SQL over the usage columns, so a machine's whole history is one
// query, not a read of every event.
func costCommand(opts *options) *cobra.Command {
	var remote bool
	var week, month bool
	var from, to, engineName string
	cmd := &cobra.Command{
		Use:   "cost",
		Short: "token usage and cost by day, week or month",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			period := store.UsageDay
			periods := 0
			for _, on := range []bool{week, month} {
				if on {
					periods++
				}
			}
			if periods > 1 {
				return errors.New("pass only one of --week, --month (default is --day)")
			}
			if week {
				period = store.UsageWeek
			}
			if month {
				period = store.UsageMonth
			}
			bounds, err := parseUsageBounds(from, to)
			if err != nil {
				return err
			}
			query := store.UsageOptions{Period: period, From: bounds[0], To: bounds[1], Engine: engineName}
			if remote {
				return withStore(opts, func(ctx context.Context, db store.Store) error {
					usage, ok := db.(store.UsageQuerier)
					if !ok {
						return errors.New("this store cannot report usage")
					}
					rows, err := usage.Usage(ctx, query)
					if err != nil {
						return err
					}
					return printUsageReport(rows, opts, cmd.OutOrStdout())
				})
			}
			_, db, err := openLocal(opts, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			defer db.Close()
			rows, err := db.Usage(context.Background(), query)
			if err != nil {
				return err
			}
			return printUsageReport(rows, opts, cmd.OutOrStdout())
		},
	}
	flags := cmd.Flags()
	flags.BoolVar(&remote, "remote", false, "report across every machine in the database")
	flags.BoolVar(&week, "week", false, "group by ISO week")
	flags.BoolVar(&month, "month", false, "group by month")
	flags.StringVar(&from, "from", "", "start date, YYYY-MM-DD (inclusive)")
	flags.StringVar(&to, "to", "", "end date, YYYY-MM-DD (inclusive)")
	flags.StringVar(&engineName, "engine", "", "only this CLI's sessions")
	return cmd
}

// parseUsageBounds reads the --from/--to dates. To is inclusive, so it becomes
// the next day as the exclusive bound the query wants.
func parseUsageBounds(from, to string) ([2]time.Time, error) {
	var bounds [2]time.Time
	parse := func(value string) (time.Time, error) {
		return time.ParseInLocation("2006-01-02", value, time.Local)
	}
	if from != "" {
		at, err := parse(from)
		if err != nil {
			return bounds, fmt.Errorf("--from: %w", err)
		}
		bounds[0] = at
	}
	if to != "" {
		at, err := parse(to)
		if err != nil {
			return bounds, fmt.Errorf("--to: %w", err)
		}
		bounds[1] = at.AddDate(0, 0, 1)
	}
	if !bounds[0].IsZero() && !bounds[1].IsZero() && !bounds[0].Before(bounds[1]) {
		return bounds, errors.New("--from must be before --to")
	}
	return bounds, nil
}

// printUsageReport writes one line per period and model, with the priced cost,
// then a total line. Unpriced models stay in the token columns and are named.
func printUsageReport(rows []store.UsageRow, opts *options, stdout io.Writer) error {
	type line struct {
		store.UsageRow
		cost float64
	}
	priced := make([]line, 0, len(rows))
	var totalCost float64
	var unpriced []string
	seen := map[string]bool{}
	for _, row := range rows {
		l := line{UsageRow: row}
		if rates, ok := pricing.PriceForModel(row.Model); ok {
			l.cost = rates.Cost(engine.TokenUsage{Input: row.Input, Output: row.Output, CacheRead: row.CacheRead, CacheWrite: row.CacheWrite})
			totalCost += l.cost
		} else if !seen[row.Model] {
			seen[row.Model] = true
			unpriced = append(unpriced, row.Model)
		}
		priced = append(priced, l)
	}
	if opts.json {
		return output(map[string]any{"rows": rows, "cost_usd": totalCost, "unpriced": unpriced}, opts, stdout)
	}
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "-- no usage recorded in this range")
		return nil
	}
	sort.SliceStable(priced, func(i, j int) bool {
		if priced[i].Period != priced[j].Period {
			return priced[i].Period < priced[j].Period
		}
		return priced[i].cost > priced[j].cost
	})
	hasMachine := false
	for _, row := range rows {
		hasMachine = hasMachine || row.Machine != ""
	}
	table := [][]string{}
	for _, l := range priced {
		cost := "-"
		if l.cost > 0 || l.Model != "" && pricedCost(l.UsageRow) {
			cost = fmt.Sprintf("$%.4g", l.cost)
		}
		row := []string{l.Period}
		if hasMachine {
			row = append(row, l.Machine)
		}
		row = append(row, l.Model, fmt.Sprintf("%d", l.Calls),
			tokenCount(l.Input), tokenCount(l.Output), tokenCount(l.CacheRead+l.CacheWrite), cost)
		table = append(table, row)
	}
	header := []string{"PERIOD"}
	if hasMachine {
		header = append(header, "MACHINE")
	}
	header = append(header, "MODEL", "CALLS", "IN", "OUT", "CACHE", "COST")
	printTable(stdout, header, table)
	footer := fmt.Sprintf("-- total ~$%.4g", totalCost)
	if len(unpriced) > 0 {
		sort.Strings(unpriced)
		footer += "; unpriced: " + joinComma(unpriced)
	}
	fmt.Fprintln(stdout, footer)
	return nil
}

// pricedCost reports whether the row's model has a rate row, to print $0 instead
// of a dash for models that are priced but free in this period.
func pricedCost(row store.UsageRow) bool {
	_, ok := pricing.PriceForModel(row.Model)
	return ok
}

func joinComma(parts []string) string {
	out := ""
	for i, part := range parts {
		if i > 0 {
			out += ", "
		}
		out += part
	}
	return out
}

// printSessionUsage appends a session's usage totals to `session show`: the same
// Sum the read footer uses, over the whole transcript.
func printSessionUsage(events []engine.Event, opts *options, stdout io.Writer) {
	totals := pricing.Sum(events)
	if len(totals.ByModel) == 0 {
		return
	}
	fmt.Fprintf(stdout, "usage:\n  %s\n", usageTotalsLine(totals))
}

// sessionUsageEvents reads a managed session's full transcript for the show
// command's usage block.
func sessionUsageEvents(ctx context.Context, manager *session.Manager, id string) []engine.Event {
	got, err := manager.Read(ctx, session.ReadParams{ID: id, Raw: true})
	if err != nil {
		return nil
	}
	return got.Events
}
