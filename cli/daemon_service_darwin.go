//go:build darwin

package cli

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const launchdLabel = "com.allenxu.oneagent.daemon"

// launchdPlist is the agent that runs the daemon at login and restarts it if it
// exits. KeepAlive keeps a crashed daemon from staying down until the next
// login; ProcessType Background tells launchd not to grant it a priority boost.
func launchdPlist(program []string, logPath, home string) (string, error) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString("<plist version=\"1.0\">\n<dict>\n")
	b.WriteString("\t<key>Label</key>\n\t<string>" + launchdLabel + "</string>\n")
	b.WriteString("\t<key>ProgramArguments</key>\n\t<array>\n")
	for _, arg := range program {
		var escaped bytes.Buffer
		if err := xml.EscapeText(&escaped, []byte(arg)); err != nil {
			return "", err
		}
		b.WriteString("\t\t<string>" + escaped.String() + "</string>\n")
	}
	b.WriteString("\t</array>\n")
	// npm-installed Codex uses /usr/bin/env node. launchd's default PATH
	// omits Homebrew and user-installed tools even with an absolute CLI path.
	path := "/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin:/usr/local/bin:" + filepath.Join(home, ".local", "bin")
	var escapedPath bytes.Buffer
	if err := xml.EscapeText(&escapedPath, []byte(path)); err != nil {
		return "", err
	}
	b.WriteString("\t<key>EnvironmentVariables</key>\n\t<dict>\n")
	b.WriteString("\t\t<key>PATH</key>\n\t\t<string>" + escapedPath.String() + "</string>\n\t</dict>\n")
	b.WriteString("\t<key>RunAtLoad</key>\n\t<true/>\n")
	b.WriteString("\t<key>KeepAlive</key>\n\t<true/>\n")
	b.WriteString("\t<key>ProcessType</key>\n\t<string>Background</string>\n")
	for _, key := range []string{"StandardOutPath", "StandardErrorPath"} {
		var escaped bytes.Buffer
		if err := xml.EscapeText(&escaped, []byte(logPath)); err != nil {
			return "", err
		}
		b.WriteString("\t<key>" + key + "</key>\n\t<string>" + escaped.String() + "</string>\n")
	}
	b.WriteString("</dict>\n</plist>\n")
	return b.String(), nil
}

func launchdPaths() (plist, log, home string, err error) {
	home, err = os.UserHomeDir()
	if err != nil {
		return "", "", "", err
	}
	plist = filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist")
	log = filepath.Join(home, "Library", "Logs", "oneagent", "daemon.log")
	return plist, log, home, nil
}

func installDaemonService(program []string, stateDir string) (string, error) {
	plist, log, home, err := launchdPaths()
	if err != nil {
		return "", err
	}
	content, err := launchdPlist(program, log, home)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(log), 0o755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(plist, []byte(content), 0o644); err != nil {
		return "", err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	// Unload a previous install so bootstrap reads the new program arguments;
	// nothing loaded under this label is not an error. Then stop the daemon
	// that was serving the state directory: launchd would restart it while the
	// agent is loaded, and a daemon started by hand is not launchd's to stop.
	_ = runServiceCommand("launchctl", "bootout", domain+"/"+launchdLabel)
	if err := stopDaemonOnThisStateDir(stateDir); err != nil {
		return "", err
	}
	if err := runServiceCommand("launchctl", "bootstrap", domain, plist); err != nil {
		return "", err
	}
	return plist, nil
}

func uninstallDaemonService() (string, error) {
	plist, _, _, err := launchdPaths()
	if err != nil {
		return "", err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	_ = runServiceCommand("launchctl", "bootout", domain+"/"+launchdLabel)
	if err := os.Remove(plist); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return plist, nil
}
