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
	// mu guards locations: a manager keeps one resolver across calls, and those
	// calls can run on several goroutines (the window polls while it sends).
	mu        sync.Mutex
	locations map[string]Location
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
	return &Resolver{registry: r, locations: map[string]Location{}, ids: ids}
}

// Location describes the workspace and checkout independently. An unregistered
// checkout can still be a linked worktree.
type Location struct {
	Name, ID   string
	IsWorktree bool
}

func (r *Resolver) Name(cwd string) string { return r.Lookup(cwd).Name }

// Lookup caches Git identification alongside the directory mapping.
func (r *Resolver) Lookup(cwd string) Location {
	if cwd == "" {
		return Location{}
	}
	physical, cleaned := r.paths(cwd)

	r.mu.Lock()
	loc, ok := r.locations[physical]
	if !ok {
		loc, ok = r.locations[cleaned]
	}
	r.mu.Unlock()
	if ok {
		return loc
	}
	// resolveUncached can start git for a repository's worktree; checking both
	// the path the session stored and its physical path keeps that to once per
	// place, not once per row on every list. The lock is not held across it so
	// Prewarm can resolve several places at once.
	entry := gitEntry(physical)
	linked := linkedRoot(entry)
	name := r.registry.resolveUncached(physical, entry, linked)
	loc = Location{Name: name, ID: r.ids[name], IsWorktree: linked != ""}
	r.mu.Lock()
	r.locations[physical], r.locations[cleaned] = loc, loc
	r.mu.Unlock()
	return loc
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
		_, havePhysical := r.locations[physical]
		_, haveCleaned := r.locations[cleaned]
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
	return r.Lookup(cwd).ID
}

// HandoffRoot groups isolated review checkouts by persistent workspace ID.
func (r *Registry) HandoffRoot(id string) string {
	return filepath.Join(filepath.Dir(r.path), "handoff-checkouts", fmt.Sprintf("%x", sha256.Sum256([]byte(id))))
}

func (r *Registry) resolveUncached(cwd, entry, linked string) string {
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
	if linked != "" {
		return repositories[linked]
	}
	return repositories[repoRoot(cwd, entry)]
}

func underDir(cwd, dir string) bool {
	cwd, dir = filepath.Clean(cwd), filepath.Clean(dir)
	return cwd == dir || strings.HasPrefix(cwd, strings.TrimSuffix(dir, "/")+"/")
}
