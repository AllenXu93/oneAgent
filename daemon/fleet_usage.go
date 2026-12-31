//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/pkg/clis"
	"github.com/AllenXu93/oneAgent/store"
)

// Usage merges this machine's token totals with the gateway-wide report. The
// gateway's rows already include this machine when its daemon uploads there,
// so rows are keyed by machine, engine, model and hour to avoid double count.
func (f *Fleet) Usage(ctx context.Context, opts store.UsageOptions) ([]store.UsageRow, error) {
	// The local database and the gateway are independent, and each can take
	// a second on a large history: read them at the same time.
	type localResult struct {
		rows []store.UsageRow
		err  error
	}
	localc := make(chan localResult, 1)
	go func() {
		rows, err := f.db.Usage(ctx, opts)
		localc <- localResult{rows, err}
	}()
	client := f.remoteClient()
	var remote []store.UsageRow
	if client != nil {
		rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
		remote, _ = client.Usage(rctx, opts)
		cancel()
	}
	local := <-localc
	if local.err != nil {
		return nil, local.err
	}
	if client == nil {
		return local.rows, nil
	}
	localRows := local.rows
	type key struct {
		at      int64
		machine string
		engine  string
		model   string
		project string
		long    bool
	}
	merged := map[key]store.UsageRow{}
	order := make([]key, 0, len(remote)+len(localRows))
	add := func(row store.UsageRow) {
		// Both reports group by project, so it must be part of the identity;
		// otherwise an hour's rows for different projects overwrite each other.
		k := key{row.Time.Unix(), row.Machine, row.Engine, row.Model, row.Project, row.LongContext}
		if _, ok := merged[k]; !ok {
			order = append(order, k)
		}
		merged[k] = row
	}
	// The gateway report is the complete one; local rows add a machine whose
	// daemon has not uploaded yet.
	for _, row := range remote {
		add(row)
	}
	for _, row := range localRows {
		if row.Machine == "" {
			row.Machine = f.cfg.Machine
		}
		add(row)
	}
	out := make([]store.UsageRow, 0, len(order))
	for _, k := range order {
		out = append(out, merged[k])
	}
	slices.SortFunc(out, func(a, b store.UsageRow) int { return a.Time.Compare(b.Time) })
	return out, nil
}

// Quota asks an agent's CLI for the subscription usage without spending any of
// it. The CLI lives where the agent runs, so a remote machine answers through
// its command queue, and an older remote daemon that does not know the command
// reports that instead.
func (f *Fleet) Quota(ctx context.Context, engineID, machine string) (FleetQuota, error) {
	engineID = strings.TrimSpace(engineID)
	if engineID == "" {
		return FleetQuota{}, errors.New("读取额度需要先知道 agent")
	}
	if machine != "" && machine != f.cfg.Machine {
		client := f.remoteClient()
		if client == nil {
			return FleetQuota{}, f.remoteUnavailable("读取远端额度")
		}
		out, err := client.Dispatch(ctx, machine, store.Command{Kind: "usage", Engine: engineID})
		if err != nil {
			return FleetQuota{}, err
		}
		var quota FleetQuota
		if err = json.Unmarshal([]byte(out), &quota); err != nil {
			return FleetQuota{}, fmt.Errorf("读取远端额度: %w", err)
		}
		return quota, nil
	}
	reports, err := clis.Usage(ctx, clis.UsageParams{Name: engineID})
	if err != nil {
		return FleetQuota{}, err
	}
	if len(reports) == 0 {
		return FleetQuota{}, fmt.Errorf("未知 agent %s", engineID)
	}
	return quotaFromReport(reports[0]), nil
}

func quotaFromReport(report clis.UsageReport) FleetQuota {
	quota := FleetQuota{Engine: report.CLI, Supported: report.Supported, Error: report.Error}
	if report.Usage != nil {
		quota.Plan = report.Usage.Plan
		quota.Windows = report.Usage.Windows
	}
	return quota
}
