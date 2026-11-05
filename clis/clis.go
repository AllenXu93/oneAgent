// Package clis manages the agent CLIs installed on this machine: what they are, which
// models they offer, and later how to install and upgrade them. Nothing here prints,
// reads os.Args or exits.
package clis

import (
	"context"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// ModelsParams names a CLI by its engine ID, such as "pi".
type ModelsParams struct {
	Name string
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
	// A CLI that is not installed has no binary, and some catalogs need none.
	bin, _ := engine.Binary(driver, "")
	catalog := driver.Models(ctx, bin, engine.AgentEnv())
	if catalog.Models == nil {
		catalog.Models = []engine.Model{}
	}
	return ModelList{CLI: driver.ID(), Catalog: catalog}, nil
}

// Machine is what a daemon reports about this machine: the installed CLIs and the
// models each one offers. It runs the CLIs, so it is slow, and the daemon calls it
// only now and then.
func Machine(ctx context.Context) (store.MachineInfo, error) {
	infos, err := List(ctx, ListParams{})
	if err != nil {
		return store.MachineInfo{}, err
	}
	report := store.MachineInfo{CLIs: []store.CLI{}, Models: map[string]engine.Catalog{}}
	for _, info := range infos {
		report.CLIs = append(report.CLIs, store.CLI{CLI: info.CLI, Name: info.Name, Installed: info.Installed, Path: info.Path, Version: info.Version})
		models, err := Models(ctx, ModelsParams{Name: info.CLI})
		if err != nil {
			return report, err
		}
		report.Models[info.CLI] = models.Catalog
	}
	return report, nil
}
