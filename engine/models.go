package engine

import (
	"bytes"
	"context"
	"os/exec"
	"slices"
	"time"
)

// catalogWait bounds a CLI that is asked for its models.
const catalogWait = 20 * time.Second

// unavailable is the catalog of a CLI that could not say.
var unavailable = Catalog{Source: "unavailable"}

// runCatalog runs the CLI to list models. The table of some CLIs goes to stderr, so the
// output is both streams together.
func runCatalog(ctx context.Context, bin string, env []string, args ...string) ([]byte, error) {
	if bin == "" {
		return nil, exec.ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, catalogWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.Bytes(), err
}

// onScale keeps the levels that are on the unified scale, in its order.
func onScale(levels []string) []string {
	var kept []string
	for _, level := range Efforts {
		if slices.Contains(levels, level) {
			kept = append(kept, level)
		}
	}
	return kept
}
