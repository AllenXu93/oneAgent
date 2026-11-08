//go:build darwin || linux

package session

import (
	"os"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
)

// sessionEnv is the environment a session created now inherits. The default filter
// always runs first, so even a host filter that keeps everything cannot pass this
// tool's or Senate's credentials to a worker or CLI.
func (m *Manager) sessionEnv() []string {
	env := engine.AgentEnv()
	if m.opts.EnvFilter != nil {
		env = keepEnvNames(env, m.opts.EnvFilter(env))
	}
	return env
}

// keepEnvNames returns the entries of filtered whose name is also in base. A filter can
// remove variables, not add them: base has already been sanitized, so one the filter
// invents would otherwise reach the CLI without that check.
func keepEnvNames(base, filtered []string) []string {
	allowed := make(map[string]bool, len(base))
	for _, entry := range base {
		if key, _, ok := strings.Cut(entry, "="); ok {
			allowed[key] = true
		}
	}
	kept := make([]string, 0, len(filtered))
	for _, entry := range filtered {
		if key, _, ok := strings.Cut(entry, "="); ok && allowed[key] {
			kept = append(kept, entry)
		}
	}
	return kept
}

// envNames lists the variable names in env, sorted and without duplicates. A session
// keeps the names rather than the values, so any process can apply the same rule later.
func envNames(env []string) []string {
	names := make([]string, 0, len(env))
	seen := map[string]bool{}
	for _, entry := range env {
		if key, _, ok := strings.Cut(entry, "="); ok && key != "" && !seen[key] {
			seen[key] = true
			names = append(names, key)
		}
	}
	slices.Sort(names)
	return names
}

// envFromNames keeps the entries of env whose name is in names. Values come from the
// process applying the rule, never from the session file.
func envFromNames(env []string, names []string) []string {
	keep := make(map[string]bool, len(names))
	for _, name := range names {
		keep[name] = true
	}
	out := make([]string, 0, len(names))
	for _, entry := range env {
		if key, _, ok := strings.Cut(entry, "="); ok && keep[key] {
			out = append(out, entry)
		}
	}
	return out
}

// workerEnv is the environment to start a session's worker with. A worker started by
// any process, including a takeover from a command that has no filter of its own,
// inherits only what the session recorded at creation.
func (m *Manager) workerEnv(s Session) []string {
	if s.EnvNames == nil {
		return engine.AgentEnv()
	}
	return envFromNames(os.Environ(), s.EnvNames)
}
