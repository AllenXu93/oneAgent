//go:build darwin || linux

package workspace

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
)

// Resolve names the workspace a directory belongs to: the longest path that holds it,
// or else the git repository shared with the directory. Empty when no workspace holds
// it. A Resolver caches answers for a list, since a repository can have many sessions.
func (r *Registry) Resolve(cwd string) string {
	return r.Resolver().Name(cwd)
}

// Resolver answers Resolve repeatedly, remembering the directories it has seen.
type Resolver struct {
	registry *Registry
	// mu guards names: a manager keeps one resolver across calls, and those
	// calls can run on several goroutines (the window polls while it sends).
	mu    sync.Mutex
	names map[string]string
	// ids maps a name to its cross-machine ID. It is built once and never
	// changed, so it needs no lock of its own.
	ids map[string]string
}

// Resolver returns a resolver over the registry.
func (r *Registry) Resolver() *Resolver {
	ids := make(map[string]string, len(r.entries))
	for _, w := range r.entries {
		ids[w.Name] = w.ID
	}
	return &Resolver{registry: r, names: map[string]string{}, ids: ids}
}

// Name returns the workspace of cwd, or the empty string.
func (r *Resolver) Name(cwd string) string {
	if cwd == "" {
		return ""
	}
	physical, cleaned := r.paths(cwd)

	r.mu.Lock()
	name, ok := r.names[physical]
	if !ok {
		name, ok = r.names[cleaned]
	}
	r.mu.Unlock()
	if ok {
		return name
	}
	// resolveUncached can start git for a repository's worktree; checking both
	// the path the session stored and its physical path keeps that to once per
	// place, not once per row on every list. The lock is not held across it so
	// Prewarm can resolve several places at once.
	name = r.registry.resolveUncached(physical)
	r.mu.Lock()
	r.names[physical], r.names[cleaned] = name, name
	r.mu.Unlock()
	return name
}

// Prewarm resolves cwds before a caller asks for them one by one. Resolving a
// directory can start git; a list over hundreds of sessions therefore waits on
// one repository at a time. A few workers turn that wait into the slowest
// repository rather than the sum of all of them. The registry does not change
// while a resolver lives, so a concurrent duplicate answer is still the same.
func (r *Resolver) Prewarm(ctx context.Context, cwds []string) {
	pending := make(map[string]struct{}, len(cwds))
	for _, cwd := range cwds {
		if cwd == "" {
			continue
		}
		physical, cleaned := r.paths(cwd)
		r.mu.Lock()
		_, havePhysical := r.names[physical]
		_, haveCleaned := r.names[cleaned]
		r.mu.Unlock()
		if !havePhysical && !haveCleaned {
			pending[cleaned] = struct{}{}
		}
	}
	if len(pending) == 0 {
		return
	}
	work := make(chan string)
	var wg sync.WaitGroup
	workers := min(8, len(pending))
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for cwd := range work {
				if ctx.Err() != nil {
					continue
				}
				r.Name(cwd)
			}
		}()
	}
	for cwd := range pending {
		work <- cwd
	}
	close(work)
	wg.Wait()
}

// paths returns a directory's physical (symlink-resolved) and cleaned forms.
func (r *Resolver) paths(cwd string) (physical, cleaned string) {
	cleaned = filepath.Clean(cwd)
	physical = cleaned
	if real, err := filepath.EvalSymlinks(cleaned); err == nil {
		physical = real
	}
	return physical, cleaned
}

// ID returns the cross-machine ID of the workspace holding cwd, or the empty
// string when no workspace does.
func (r *Resolver) ID(cwd string) string {
	return r.ids[r.Name(cwd)]
}

// HandoffRoot groups isolated review checkouts by persistent workspace ID.
func (r *Registry) HandoffRoot(id string) string {
	return filepath.Join(filepath.Dir(r.path), "handoff-checkouts", fmt.Sprintf("%x", sha256.Sum256([]byte(id))))
}

func (r *Registry) resolveUncached(cwd string) string {
	if underDir(cwd, filepath.Join(filepath.Dir(r.path), "handoff-checkouts")) {
		for _, w := range r.entries {
			if underDir(cwd, r.HandoffRoot(w.ID)) {
				return w.Name
			}
		}
	}

	best, bestLen := "", -1
	repositories := make(map[string]string)
	for _, w := range r.entries {
		for _, dir := range w.Directories() {
			if underDir(cwd, dir.Path) && len(dir.Path) > bestLen {
				best, bestLen = w.Name, len(dir.Path)
			}
			if dir.Repo != "" {
				repositories[dir.Repo] = w.Name
			}
		}
	}
	if best != "" {
		return best
	}
	if len(repositories) == 0 {
		return ""
	}
	return repositories[repoRoot(cwd)]
}

func underDir(cwd, dir string) bool {
	cwd, dir = filepath.Clean(cwd), filepath.Clean(dir)
	return cwd == dir || strings.HasPrefix(cwd, strings.TrimSuffix(dir, "/")+"/")
}
