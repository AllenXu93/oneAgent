package engine

import (
	"os"
	"strings"
)

// AgentEnv is the environment to give an agent CLI: this process's, without this tool's
// and Senate's service credentials. CLAUDECODE is dropped because Claude refuses to
// start inside another Claude.
func AgentEnv() []string {
	env := []string{}
	for _, value := range os.Environ() {
		if strings.HasPrefix(value, "SENATE_") || strings.HasPrefix(value, "SENTA_") ||
			strings.HasPrefix(value, "ONEAGENT_") || strings.HasPrefix(value, "CLAUDECODE=") {
			continue
		}
		env = append(env, value)
	}
	return env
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
