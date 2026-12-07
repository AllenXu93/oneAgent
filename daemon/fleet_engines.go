//go:build darwin || linux

package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/clis"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// EnginesFor lists a machine's agent CLIs. This machine probes its own
// binaries; another machine's catalog is the one its daemon uploaded.
func (f *Fleet) EnginesFor(ctx context.Context, machine string) ([]FleetEngine, error) {
	if machine == "" || machine == f.cfg.Machine {
		return f.localEngines(ctx)
	}
	client := f.remoteClient()
	if client == nil {
		return nil, f.remoteUnavailable("读取机器 " + machine + " 的 agent")
	}
	rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	defer cancel()
	info, err := client.Machine(rctx, machine)
	if err != nil {
		return nil, err
	}
	out := make([]FleetEngine, 0, len(info.CLIs))
	for _, cli := range info.CLIs {
		if !cli.Installed {
			continue
		}
		entry := fleetEngine(cli, info)
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("机器 %s 没有上报可用的 agent", machine)
	}
	return out, nil
}

const enginesProbeTimeout = 25 * time.Second

func (f *Fleet) localEngines(ctx context.Context) ([]FleetEngine, error) {
	if f.db != nil {
		info, found, err := f.db.MachineInfo(ctx)
		if err == nil && !found && f.refresh != nil {
			if _, err := f.refresh(ctx, false); err != nil {
				return nil, err
			}
			info, found, err = f.db.MachineInfo(ctx)
		}
		if err != nil {
			return nil, err
		}
		if found {
			if len(info.CLIs) == 0 {
				return nil, errors.New("没有找到可用的 agent CLI")
			}
			out := make([]FleetEngine, 0, len(info.CLIs))
			for _, cli := range info.CLIs {
				out = append(out, fleetEngine(cli, info))
			}
			return out, nil
		}
	}
	drivers := engine.All()
	type probed struct {
		info FleetEngine
		ok   bool
	}
	results := make([]probed, len(drivers))
	var wg sync.WaitGroup
	for i, driver := range drivers {
		bin, err := engine.Binary(driver, "")
		if err != nil {
			continue // not installed
		}
		id := driver.ID()
		results[i] = probed{ok: true, info: FleetEngine{
			ID: id, Name: driver.DisplayName(), Installed: true, Path: bin,
			Efforts: driver.Capabilities().Efforts,
		}}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, enginesProbeTimeout)
			defer cancel()
			list, err := clis.Models(cctx, clis.ModelsParams{Name: id, Bin: bin})
			if err != nil {
				return
			}
			results[i].info.DefaultModel = list.Default
			for _, model := range list.Models {
				if model.ID != "" {
					results[i].info.Models = append(results[i].info.Models, model.ID)
				}
			}
		}(i)
	}
	wg.Wait()
	out := make([]FleetEngine, 0, len(drivers))
	for _, r := range results {
		if r.ok {
			out = append(out, r.info)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("没有找到可用的 agent CLI")
	}
	return out, nil
}

// fleetEngine maps one reported CLI, installed or not, to the settings shape.
func fleetEngine(cli store.CLI, info store.MachineInfo) FleetEngine {
	entry := FleetEngine{
		ID: cli.CLI, Name: cli.Name, Installed: cli.Installed,
		Version: cli.Version, Path: cli.Path, Efforts: cli.Capabilities.Efforts, Skills: info.Skills[cli.CLI],
	}
	if catalog, ok := info.Models[cli.CLI]; ok {
		entry.DefaultModel = catalog.Default
		for _, model := range catalog.Models {
			if model.ID != "" {
				entry.Models = append(entry.Models, model.ID)
			}
		}
	}
	return entry
}

// Agents lists every agent CLI a machine knows about, including ones it does
// not have installed, for the settings view. EnginesFor keeps only the ones a
// new conversation can start.
func (f *Fleet) Agents(ctx context.Context, machine string) ([]FleetEngine, error) {
	if machine == "" || machine == f.cfg.Machine {
		info, _, err := f.db.MachineInfo(ctx)
		if err != nil {
			return nil, err
		}
		installed := make(map[string]store.CLI, len(info.CLIs))
		for _, cli := range info.CLIs {
			installed[cli.CLI] = cli
		}
		out := make([]FleetEngine, 0, len(engine.All()))
		for _, driver := range engine.All() {
			if cli, ok := installed[driver.ID()]; ok {
				out = append(out, fleetEngine(cli, info))
			} else {
				out = append(out, FleetEngine{ID: driver.ID(), Name: driver.DisplayName()})
			}
		}
		return out, nil
	}
	var catalog cachedCatalog
	if !f.loadRemoteCache(ctx, cacheCatalog, machine, &catalog) {
		return nil, nil
	}
	out := make([]FleetEngine, 0, len(catalog.Info.CLIs))
	for _, cli := range catalog.Info.CLIs {
		out = append(out, fleetEngine(cli, catalog.Info))
	}
	return out, nil
}

// Machines lists this machine and every machine the gateway reports, with how
// many sessions each one holds.
func (f *Fleet) Machines(ctx context.Context) ([]FleetMachine, error) {
	list, err := f.List(ctx)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	updated := map[string]time.Time{}
	for _, row := range list.Rows {
		name := row.Machine
		if name == "" {
			name = f.cfg.Machine
		}
		counts[name]++
		if row.Updated.After(updated[name]) {
			updated[name] = row.Updated
		}
	}
	out := []FleetMachine{{
		Name: f.cfg.Machine, Local: true, Online: true,
		Sessions: counts[f.cfg.Machine], Updated: updated[f.cfg.Machine],
	}}
	var remote []store.MachineStatus
	f.loadRemoteCache(ctx, cacheMachines, "", &remote)
	seen := map[string]bool{f.cfg.Machine: true}
	for _, m := range remote {
		if m.Machine == f.cfg.Machine {
			continue
		}
		seen[m.Machine] = true
		out = append(out, FleetMachine{
			Name: m.Machine, Online: m.Online && time.Since(m.LastSeen) < store.OfflineAfter, LastSeen: m.LastSeen,
			Sessions: counts[m.Machine], Updated: updated[m.Machine],
		})
	}
	for name := range counts {
		if seen[name] {
			continue
		}
		out = append(out, FleetMachine{Name: name, Sessions: counts[name], Updated: updated[name]})
	}
	sortMachines(out)
	return out, nil
}

func sortMachines(list []FleetMachine) {
	slices.SortStableFunc(list, func(a, b FleetMachine) int {
		if a.Local != b.Local {
			if a.Local {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Name, b.Name)
	})
}

// reportMachine sends the registry to the server in the background. The next
// upload pass picks up the marked machine report, so a workspace created in the
// window can be merged right away.
func (f *Fleet) reportMachine() {
	f.invalidateLocalRows()
	f.bus.PublishList()
	if f.refresh == nil {
		return
	}
	go func() { _, _ = f.refresh(context.Background(), false) }()
}
