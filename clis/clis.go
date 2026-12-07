// Package clis manages the agent CLIs installed on this machine: what they are, which
// models they offer, and later how to install and upgrade them. Nothing here prints,
// reads os.Args or exits.
package clis

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// ModelsParams names a CLI by its engine ID, such as "pi". Bin overrides the binary,
// and Env is the environment in which the CLI looks for its catalog; empty means
// engine.AgentEnv(). It is not the environment of a turn.
type ModelsParams struct {
	Name string
	Bin  string
	Env  []string
	// Retry retries once if the CLI cannot provide a model list.
	Retry bool
}

// ModelList is a CLI's models. Source says where they came from: cli, config, builtin
// or unavailable. A CLI that is not installed, or does not list models, gives unavailable.
type ModelList struct {
	CLI string `json:"cli"`
	engine.Catalog
}

// Models asks the CLI for its models.
func Models(ctx context.Context, p ModelsParams) (ModelList, error) {
	driver, err := engine.Lookup(p.Name)
	if err != nil {
		return ModelList{}, err
	}
	bin, _ := engine.Binary(driver, p.Bin)
	return ModelList{CLI: driver.ID(), Catalog: catalog(ctx, driver, bin, probeEnv(p.Env), p.Retry)}, nil
}

// catalog asks a driver for its models and never returns a nil list, so the JSON is an
// empty array rather than null.
func catalog(ctx context.Context, driver engine.Driver, bin string, env []string, retry bool) engine.Catalog {
	list := driver.Models(ctx, bin, env)
	if retry && len(list.Models) == 0 && ctx.Err() == nil {
		list = driver.Models(ctx, bin, env)
	}
	if list.Models == nil {
		list.Models = []engine.Model{}
	}
	return list
}

// probeEnv is the environment for asking a CLI about itself. Empty means this
// process's own, without this tool's and Senate's service credentials.
func probeEnv(env []string) []string {
	if len(env) == 0 {
		return engine.AgentEnv()
	}
	return env
}

// MachineParams selects how Machine asks the CLIs, and what it reports.
type MachineParams struct {
	// Bins overrides a CLI's binary by engine ID, for a test or a one-off call. A host
	// configures [bin] (or ONEAGENT_BIN_<ENGINE>) instead. An entry that does not
	// resolve leaves that CLI out, as if it were not installed.
	Bins map[string]string
	// Env is the environment for probing model catalogs, not the environment of a turn.
	// Empty means engine.AgentEnv().
	Env []string
	// Timeout bounds each CLI on its own. A CLI that runs out is reported with an Error
	// and does not affect the others. Zero leaves each driver's own bounds.
	Timeout time.Duration
	// Home is the home directory whose skill directories are scanned. Empty means
	// os.UserHomeDir().
	Home string
	// Skills asks for each CLI's skills as well as its models.
	Skills bool
	// SkipModels reads only the CLI metadata and skills.
	SkipModels bool
	// RetryModels retries once if the driver could not provide a catalog.
	RetryModels bool
}

// Machine is what a daemon reports about this machine: the installed CLIs, the models
// each one offers, and, when asked for, each one's skills. It runs the CLIs, so it is
// slow, and the daemon calls it only now and then. One CLI failing or hanging is
// recorded in its own entry; the others are still reported.
func Machine(ctx context.Context, p MachineParams) (store.MachineInfo, error) {
	env := probeEnv(p.Env)
	home := p.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	// Each CLI is probed beside the others: one that hangs for its whole timeout does
	// not delay the rest. The results are read back in engine.All() order, so the
	// report is the same as when they ran one after another.
	drivers := engine.All()
	type outcome struct {
		info      store.CLI
		models    engine.Catalog
		installed bool
		err       error
	}
	outcomes := make([]outcome, len(drivers))
	var wg sync.WaitGroup
	for i, driver := range drivers {
		wg.Add(1)
		go func(i int, driver engine.Driver) {
			defer wg.Done()
			info, models, installed, err := machineCLI(ctx, driver, p, env)
			outcomes[i] = outcome{info, models, installed, err}
		}(i, driver)
	}
	wg.Wait()
	report := store.MachineInfo{CLIs: []store.CLI{}, Models: map[string]engine.Catalog{}}
	if p.Skills {
		report.Skills = map[string][]store.Skill{}
	}
	for i, driver := range drivers {
		got := outcomes[i]
		if got.err != nil {
			return report, got.err
		}
		if !got.installed {
			continue
		}
		report.CLIs = append(report.CLIs, got.info)
		if !p.SkipModels {
			report.Models[driver.ID()] = got.models
		}
		if p.Skills {
			skills, _ := Skills(ctx, SkillsParams{Name: driver.ID(), Home: home, Env: env})
			if skills == nil {
				skills = []store.Skill{}
			}
			report.Skills[driver.ID()] = skills
		}
	}
	return report, nil
}

// machineCLI reports one CLI: its detection, its capabilities and its models, within
// this CLI's share of the timeout. A CLI that is not installed is skipped.
func machineCLI(ctx context.Context, driver engine.Driver, p MachineParams, env []string) (store.CLI, engine.Catalog, bool, error) {
	override := p.Bins[driver.ID()]
	if _, err := engine.Binary(driver, override); err != nil {
		return store.CLI{}, engine.Catalog{}, false, nil
	}
	info := store.CLI{CLI: driver.ID(), Name: driver.DisplayName(), Installed: true, Capabilities: driver.Capabilities()}
	// The goroutine may outlive a timeout, so it works on its own copy: the caller
	// writes Error into info once the timeout fires.
	base := info
	runCtx, cancel := ctx, context.CancelFunc(func() {})
	if p.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, p.Timeout)
	}
	defer cancel()
	type result struct {
		info      store.CLI
		catalog   engine.Catalog
		installed bool
	}
	done := make(chan result, 1)
	go func() {
		detected, err := engine.Detect(driver, engine.DetectParams{Override: override, Env: env})
		if err != nil {
			done <- result{}
			return
		}
		probed := base
		probed.Path, probed.Version = detected.Path, detected.Version
		var models engine.Catalog
		if !p.SkipModels {
			models = catalog(runCtx, driver, detected.Path, env, p.RetryModels)
		}
		done <- result{info: probed, catalog: models, installed: true}
	}()
	select {
	case got := <-done:
		return got.info, got.catalog, got.installed, nil
	case <-runCtx.Done():
		if ctx.Err() != nil {
			return store.CLI{}, engine.Catalog{}, false, ctx.Err()
		}
		info.Error = fmt.Sprintf("timed out after %s", p.Timeout)
		return info, engine.Catalog{Models: []engine.Model{}, Source: "unavailable"}, true, nil
	}
}
