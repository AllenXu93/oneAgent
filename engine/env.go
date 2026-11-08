package engine

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

// AgentEnv is the environment to give an agent CLI: this process's, without this tool's
// and Senate's service credentials. CLAUDECODE is dropped because Claude refuses to
// start inside another Claude.
func AgentEnv() []string { return AgentEnvFrom(os.Environ()) }

// AgentEnvFrom is AgentEnv for an environment the caller already has, such as one a
// worker process was started with.
func AgentEnvFrom(env []string) []string {
	out := []string{}
	for _, value := range env {
		if strings.HasPrefix(value, "SENATE_") || strings.HasPrefix(value, "SENTA_") ||
			strings.HasPrefix(value, "ONEAGENT_") || strings.HasPrefix(value, "CLAUDECODE=") {
			continue
		}
		out = append(out, value)
	}
	return out
}

// MergeEnv returns base with overrides applied in the order given: a later map replaces
// an earlier value, and a key present in base is replaced rather than duplicated. Keys
// without an override keep their base order; override keys are appended sorted, so a
// turn's environment is stable.
func MergeEnv(base []string, overrides ...map[string]string) []string {
	applied := map[string]string{}
	for _, override := range overrides {
		for key, value := range override {
			applied[key] = value
		}
	}
	if len(applied) == 0 {
		return base
	}
	out := make([]string, 0, len(base)+len(applied))
	seen := map[string]bool{}
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if ok {
			if _, replaced := applied[key]; replaced {
				continue
			}
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		out = append(out, entry)
	}
	keys := make([]string, 0, len(applied))
	for key := range applied {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		out = append(out, key+"="+applied[key])
	}
	return out
}

// CheckEnv rejects an environment that cannot be passed to a process.
func CheckEnv(env map[string]string) error {
	for key, value := range env {
		if key == "" {
			return fmt.Errorf("an environment variable needs a name")
		}
		if strings.ContainsAny(key, "=\x00") {
			return fmt.Errorf("environment variable %q cannot contain = or NUL", key)
		}
		if strings.ContainsRune(value, 0) {
			return fmt.Errorf("environment variable %q has a NUL in its value", key)
		}
	}
	return nil
}

// envValue is a variable of the environment a CLI would get. A nil env means this
// process's own.
func envValue(env []string, key string) string {
	if env == nil {
		return os.Getenv(key)
	}
	value := ""
	for _, entry := range env {
		if rest, ok := strings.CutPrefix(entry, key+"="); ok {
			value = rest
		}
	}
	return value
}
