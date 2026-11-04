// Package clis manages the agent CLIs installed on this machine: what they are, which
// models they offer, and later how to install and upgrade them. Nothing here prints,
// reads os.Args or exits.
package clis

import (
	"context"

	"github.com/AllenXu93/oneAgent/engine"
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
