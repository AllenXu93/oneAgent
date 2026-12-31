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
	"github.com/AllenXu93/oneAgent/pkg/pricing"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// costCommand reports token usage and its cost by day, week or month. The sums
// come from SQL over the usage columns, so a machine's whole history is one
// query, not a read of every event.
func costCommand(opts *options) *cobra.Command {
	var remote bool
	var week, month bool
	var from, to, engineName, sessionID string
	cmd := &cobra.Command{
		Use:   "cost",
		Short: "token usage and cost by day, week or month",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if sessionID != "" {
				if week || month || from != "" || to != "" || engineName != "" {
					return errors.New("--session cannot be combined with --week, --month, --from, --to or --engine")
				}
				return costSession(sessionID, remote, opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
			}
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
			query := store.UsageOptions{From: bounds[0], To: bounds[1], Engine: engineName}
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
					return printUsageReport(rows, period, opts, cmd.OutOrStdout())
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
			return printUsageReport(rows, period, opts, cmd.OutOrStdout())
		},
	}
	flags := cmd.Flags()
	flags.BoolVar(&remote, "remote", false, "report across every machine in the database")
	flags.BoolVar(&week, "week", false, "group by ISO week")
	flags.BoolVar(&month, "month", false, "group by month")
	flags.StringVar(&from, "from", "", "start date, YYYY-MM-DD (inclusive)")
	flags.StringVar(&to, "to", "", "end date, YYYY-MM-DD (inclusive)")
	flags.StringVar(&engineName, "engine", "", "only this CLI's sessions")
	flags.StringVar(&sessionID, "session", "", "one session's whole cost: engine:native_id, or a managed ID")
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

// usageReportRow is one line of a cost report: token totals for a model in a
// period, priced hour by hour.
type usageReportRow struct {
	Period     string  `json:"period"`
	Machine    string  `json:"machine,omitempty"`
	Engine     string  `json:"engine,omitempty"`
	Model      string  `json:"model"`
	Calls      int64   `json:"calls"`
	Input      int64   `json:"input"`
	Output     int64   `json:"output"`
	CacheRead  int64   `json:"cache_read"`
	CacheWrite int64   `json:"cache_write"`
	CostUSD    float64 `json:"cost_usd"`
}

// periodLabel names the day, ISO week or month an hour belongs to, in the local
// time zone the person worked in.
func periodLabel(at time.Time, period store.UsagePeriod) string {
	local := at.In(time.Local)
	switch period {
	case store.UsageWeek:
		year, week := local.ISOWeek()
		return fmt.Sprintf("%d-W%02d", year, week)
	case store.UsageMonth:
		return local.Format("2006-01")
	}
	return local.Format("2006-01-02")
}

// printUsageReport folds hourly usage into the requested period, prices each
// hour with the rates in force then, and writes one line per period and model,
// then a total. Unpriced models stay in the token columns and are named.
func printUsageReport(rows []store.UsageRow, period store.UsagePeriod, opts *options, stdout io.Writer) error {
	type key struct{ period, machine, engine, model string }
	folded := map[key]*usageReportRow{}
	var totalCost float64
	var unpriced []string
	seen := map[string]bool{}
	for _, row := range rows {
		k := key{periodLabel(row.Time, period), row.Machine, row.Engine, row.Model}
		line := folded[k]
		if line == nil {
			line = &usageReportRow{Period: k.period, Machine: k.machine, Engine: k.engine, Model: k.model}
			folded[k] = line
		}
		line.Calls += row.Calls
		line.Input += row.Input
		line.Output += row.Output
		line.CacheRead += row.CacheRead
		line.CacheWrite += row.CacheWrite
		if cost, ok := rowCost(row); ok {
			line.CostUSD += cost
			totalCost += cost
		} else if !seen[row.Model] {
			seen[row.Model] = true
			unpriced = append(unpriced, row.Model)
		}
	}
	sort.Strings(unpriced)
	report := make([]usageReportRow, 0, len(folded))
	for _, line := range folded {
		report = append(report, *line)
	}
	sort.SliceStable(report, func(i, j int) bool {
		if report[i].Period != report[j].Period {
			return report[i].Period < report[j].Period
		}
		if report[i].CostUSD != report[j].CostUSD {
			return report[i].CostUSD > report[j].CostUSD
		}
		return report[i].Model < report[j].Model
	})
	if opts.json {
		return output(map[string]any{"rows": report, "cost_usd": totalCost, "unpriced": unpriced}, opts, stdout)
	}
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "-- no usage recorded in this range")
		return nil
	}
	hasMachine := false
	for _, row := range report {
		hasMachine = hasMachine || row.Machine != ""
	}
	table := [][]string{}
	for _, row := range report {
		cost := "-"
		if row.CostUSD > 0 || priced(row.Model) {
			cost = fmt.Sprintf("$%.4g", row.CostUSD)
		}
		values := []string{row.Period}
		if hasMachine {
			values = append(values, row.Machine)
		}
		values = append(values, row.Model, fmt.Sprintf("%d", row.Calls),
			tokenCount(row.Input), tokenCount(row.Output), tokenCount(row.CacheRead+row.CacheWrite), cost)
		table = append(table, values)
	}
	header := []string{"PERIOD"}
	if hasMachine {
		header = append(header, "MACHINE")
	}
	header = append(header, "MODEL", "CALLS", "IN", "OUT", "CACHE", "COST")
	printTable(stdout, header, table)
	footer := fmt.Sprintf("-- total ~$%.4g", totalCost)
	if len(unpriced) > 0 {
		footer += "; unpriced: " + joinComma(unpriced)
	}
	fmt.Fprintln(stdout, footer)
	return nil
}

// rowCost is what one hourly usage row costs at the rate in force then. The row
// is a sum of calls, so the per-call long-context test cannot run here; the
// store already split the calls that crossed the tier. False means no rate row
// knows the model.
func rowCost(row store.UsageRow) (float64, bool) {
	rates, ok := pricing.RatesAt(row.Model, row.Time)
	if !ok {
		return 0, false
	}
	if row.LongContext {
		if tiered, hasTier := pricing.LongContextRates(row.Model, row.Time); hasTier {
			rates = tiered
		}
	}
	return rates.Cost(engine.TokenUsage{Model: row.Model, Input: row.Input, Output: row.Output,
		CacheRead: row.CacheRead, CacheWrite: row.CacheWrite}), true
}

// sessionUsageRow is one model's line in a session's cost summary; the session
// is fixed, so no period or machine is folded in.
type sessionUsageRow struct {
	Model      string  `json:"model"`
	Calls      int64   `json:"calls"`
	Input      int64   `json:"input"`
	Output     int64   `json:"output"`
	CacheRead  int64   `json:"cache_read"`
	CacheWrite int64   `json:"cache_write"`
	CostUSD    float64 `json:"cost_usd"`
}

// sessionUsageReport is the --json output of cost --session.
type sessionUsageReport struct {
	Session  string            `json:"session"`
	Models   []sessionUsageRow `json:"models"`
	CostUSD  float64           `json:"cost_usd"`
	Unpriced []string          `json:"unpriced"`
}

// costSession reports the whole cost of one session and the pieces stored under
// it, so a subagent's or a usage sidecar's calls are included.
func costSession(id string, remote bool, opts *options, stdout, stderr io.Writer) error {
	ctx := context.Background()
	query := store.UsageOptions{Children: true}
	name := id
	if remote {
		ref, err := store.ParseRef(id)
		if err != nil {
			return err
		}
		query.Machine, query.Engine, query.Session = ref.Machine, ref.Engine, ref.NativeID
		return withStore(opts, func(ctx context.Context, db store.Store) error {
			usage, ok := db.(store.UsageQuerier)
			if !ok {
				return errors.New("this store cannot report usage")
			}
			return printSessionCost(ctx, name, query, usage, opts, stdout)
		})
	}
	ref, err := resolveLocalSession(ctx, opts, id)
	if err != nil {
		return err
	}
	query.Engine, query.Session = ref.Engine, ref.NativeID
	name = ref.Engine + ":" + ref.NativeID
	_, db, err := openLocal(opts, stderr)
	if err != nil {
		return err
	}
	defer db.Close()
	return printSessionCost(ctx, name, query, db, opts, stdout)
}

// resolveLocalSession names the collected session behind an ID: a collected one
// is already engine:native_id, and a managed one records its native ID.
func resolveLocalSession(ctx context.Context, opts *options, id string) (store.Ref, error) {
	if store.IsLocalRef(id) {
		ref, err := store.ParseLocalRef(id)
		if err != nil {
			return store.Ref{}, fmt.Errorf("%w (pass --remote for machine:engine:native_id)", err)
		}
		return ref, nil
	}
	manager, err := newManager(opts, false)
	if err != nil {
		return store.Ref{}, err
	}
	found, err := manager.Get(ctx, id)
	if err != nil {
		return store.Ref{}, err
	}
	if found.NativeID == "" {
		return store.Ref{}, fmt.Errorf("session %s has no native session yet", id)
	}
	return store.Ref{Engine: found.Engine, NativeID: found.NativeID}, nil
}

func printSessionCost(ctx context.Context, name string, query store.UsageOptions, usage store.UsageQuerier, opts *options, stdout io.Writer) error {
	rows, err := usage.Usage(ctx, query)
	if err != nil {
		return err
	}
	return printSessionCostReport(name, rows, opts, stdout)
}

// printSessionCostReport sums a session's hourly rows into one line per model,
// prices each hour with its own rate, and names any model no rate row knows.
func printSessionCostReport(session string, rows []store.UsageRow, opts *options, stdout io.Writer) error {
	byModel := map[string]*sessionUsageRow{}
	var totalCost float64
	var unpriced []string
	seen := map[string]bool{}
	for _, row := range rows {
		line := byModel[row.Model]
		if line == nil {
			line = &sessionUsageRow{Model: row.Model}
			byModel[row.Model] = line
		}
		line.Calls += row.Calls
		line.Input += row.Input
		line.Output += row.Output
		line.CacheRead += row.CacheRead
		line.CacheWrite += row.CacheWrite
		if cost, ok := rowCost(row); ok {
			line.CostUSD += cost
			totalCost += cost
		} else if !seen[row.Model] {
			seen[row.Model] = true
			unpriced = append(unpriced, row.Model)
		}
	}
	sort.Strings(unpriced)
	models := make([]sessionUsageRow, 0, len(byModel))
	for _, line := range byModel {
		models = append(models, *line)
	}
	sort.SliceStable(models, func(i, j int) bool {
		if models[i].CostUSD != models[j].CostUSD {
			return models[i].CostUSD > models[j].CostUSD
		}
		return models[i].Model < models[j].Model
	})
	if opts.json {
		return output(sessionUsageReport{Session: session, Models: models, CostUSD: totalCost, Unpriced: unpriced}, opts, stdout)
	}
	if len(rows) == 0 {
		fmt.Fprintf(stdout, "-- no usage recorded for %s\n", session)
		return nil
	}
	table := [][]string{}
	for _, row := range models {
		cost := "-"
		if row.CostUSD > 0 || priced(row.Model) {
			cost = fmt.Sprintf("$%.4g", row.CostUSD)
		}
		table = append(table, []string{row.Model, fmt.Sprintf("%d", row.Calls),
			tokenCount(row.Input), tokenCount(row.Output), tokenCount(row.CacheRead + row.CacheWrite), cost})
	}
	printTable(stdout, []string{"MODEL", "CALLS", "IN", "OUT", "CACHE", "COST"}, table)
	footer := fmt.Sprintf("-- %s total ~$%.4g", session, totalCost)
	if len(unpriced) > 0 {
		footer += "; unpriced: " + joinComma(unpriced)
	}
	fmt.Fprintln(stdout, footer)
	return nil
}

// priced reports whether a model has a rate row, to print $0 instead of a dash
// for a model that is priced but free in this period.
func priced(model string) bool {
	_, ok := pricing.PriceForModel(model)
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
