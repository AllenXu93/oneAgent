//go:build linux

package cli

import (
	"strings"
	"testing"
)

// systemd splits ExecStart on spaces and reads % as a specifier, so an install
// path with either must survive the unit file intact.
func TestSystemdUnitQuotesTheProgram(t *testing.T) {
	unit := systemdUnit([]string{"/opt/my agent/oneagent", "daemon", "--state-dir", "/tmp/100%"})
	for _, want := range []string{
		`ExecStart="/opt/my agent/oneagent" daemon --state-dir /tmp/100%%`,
		"Restart=always",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit is missing %q:\n%s", want, unit)
		}
	}
}
