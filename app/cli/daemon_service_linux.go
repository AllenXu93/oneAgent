//go:build linux

package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const systemdUnitName = "oneagent-daemon.service"

// systemdQuote renders one ExecStart argument the way systemd reads it: a
// space or a quote needs the argument double quoted, and % is a specifier
// there, so it doubles.
func systemdQuote(arg string) string {
	arg = strings.ReplaceAll(arg, "%", "%%")
	if !strings.ContainsAny(arg, " \t\"'\\") {
		return arg
	}
	arg = strings.ReplaceAll(arg, `\`, `\\`)
	arg = strings.ReplaceAll(arg, `"`, `\"`)
	return `"` + arg + `"`
}

// systemdUnit runs the daemon as a user service. Restart=always brings it back
// after a crash, which is what launchd's KeepAlive does on macOS.
func systemdUnit(program []string) string {
	quoted := make([]string, len(program))
	for i, arg := range program {
		quoted[i] = systemdQuote(arg)
	}
	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=oneAgent daemon\n")
	b.WriteString("After=network-online.target\n\n")
	b.WriteString("[Service]\n")
	b.WriteString("Type=simple\n")
	b.WriteString("ExecStart=" + strings.Join(quoted, " ") + "\n")
	b.WriteString("Restart=always\n")
	b.WriteString("RestartSec=2\n\n")
	b.WriteString("[Install]\n")
	b.WriteString("WantedBy=default.target\n")
	return b.String()
}

func systemdUnitPath() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "systemd", "user", systemdUnitName), nil
}

func installDaemonService(program []string, stateDir string) (string, error) {
	path, err := systemdUnitPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(systemdUnit(program)), 0o644); err != nil {
		return "", err
	}
	// Stop a previous install, then any daemon still serving the state
	// directory, so the new one can take its lock. Neither is an error when
	// nothing is running.
	_ = runServiceCommand("systemctl", "--user", "disable", "--now", systemdUnitName)
	if err := stopDaemonOnThisStateDir(stateDir); err != nil {
		return "", err
	}
	// --now starts it as well as enabling it at login, and reloads first so the
	// enabled unit is the one just written.
	if err := runServiceCommand("systemctl", "--user", "daemon-reload"); err != nil {
		return "", err
	}
	if err := runServiceCommand("systemctl", "--user", "enable", "--now", systemdUnitName); err != nil {
		return "", err
	}
	return path, nil
}

func uninstallDaemonService() (string, error) {
	path, err := systemdUnitPath()
	if err != nil {
		return "", err
	}
	_ = runServiceCommand("systemctl", "--user", "disable", "--now", systemdUnitName)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := runServiceCommand("systemctl", "--user", "daemon-reload"); err != nil {
		return "", fmt.Errorf("removed %s: %w", path, err)
	}
	return path, nil
}
