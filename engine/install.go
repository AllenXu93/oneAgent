package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Installer is optional: a driver implements it when its CLI can be installed and
// upgraded by a command. Commands are argument lists, run without a shell unless the
// list starts one.
type Installer interface {
	InstallCommand() []string
	// UpgradeCommand is the command that upgrades the CLI. A driver whose upgrade is
	// running its installer script again returns nil and no error. An error means the
	// CLI's binary cannot be resolved any more, even though the CLI was detected a
	// moment earlier; the caller reports that instead of falling back to installing.
	UpgradeCommand() ([]string, error)
	// LatestVersion looks up the newest release. It fails when it cannot say, which
	// matters only to `cli list --check`.
	LatestVersion(ctx context.Context) (string, error)
}

// InstallScript is an installer script that is downloaded, hashed and then run by a
// fixed interpreter. It is never piped from the network into a shell.
type InstallScript struct {
	URL         string
	Interpreter string // "bash" or "pwsh", looked up on PATH
}

// ScriptInstaller is optional: a driver whose CLI is installed by a downloaded script.
// The script for the current OS wins over InstallCommand. A driver that returns false
// for an OS has no installer there; its InstallCommand is used only in that case.
type ScriptInstaller interface {
	InstallScript(goos string) (InstallScript, bool)
}

// ErrNoLatest means the CLI has no way to look up its newest version.
var ErrNoLatest = errors.New("engine: no way to look up the latest version")

// npmRegistry is where LatestVersion looks up npm packages.
var npmRegistry = "https://registry.npmjs.org"

// npmLatest asks the npm registry for a package's latest version. It needs no npm.
func npmLatest(ctx context.Context, pkg string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, npmRegistry+"/"+url.PathEscape(pkg)+"/latest", nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var release struct {
		Version string `json:"version"`
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("npm %s: %s", pkg, resp.Status)
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&release); err != nil || release.Version == "" {
		return "", fmt.Errorf("npm %s: no version in the answer", pkg)
	}
	return strings.TrimSpace(release.Version), nil
}

// claude's installer is a script, so it is downloaded and hashed before it runs.
func (claudeDriver) InstallScript(goos string) (InstallScript, bool) {
	if goos == "windows" {
		return InstallScript{URL: "https://claude.ai/install.ps1", Interpreter: "pwsh"}, true
	}
	return InstallScript{URL: "https://claude.ai/install.sh", Interpreter: "bash"}, true
}
func (claudeDriver) InstallCommand() []string { return nil }

// upgradeCommand runs the CLI's own updater through the same resolved binary every
// other call uses, so a configured [bin].claude path is upgraded and not whatever
// "claude" happens to be first on PATH. A missing binary is an error rather than an
// empty command: the caller must not mistake it for "rerun the installer script".
func upgradeCommand(d Driver) ([]string, error) {
	bin, err := Binary(d, "")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", d.ID(), err)
	}
	return []string{bin, "update"}, nil
}

func (d claudeDriver) UpgradeCommand() ([]string, error) { return upgradeCommand(d) }
func (claudeDriver) LatestVersion(ctx context.Context) (string, error) {
	return npmLatest(ctx, "@anthropic-ai/claude-code")
}

func (codexDriver) InstallCommand() []string {
	return []string{"npm", "install", "-g", "@openai/codex"}
}

// codex's own `codex update` is not available for every install channel, so upgrading
// goes through the same npm package that installs it. A Homebrew install needs a newer
// npm version to take effect, which is what `cli list --check` shows.
func (codexDriver) UpgradeCommand() ([]string, error) {
	return []string{"npm", "install", "-g", "@openai/codex"}, nil
}
func (codexDriver) LatestVersion(ctx context.Context) (string, error) {
	return npmLatest(ctx, "@openai/codex")
}

func (piDriver) InstallCommand() []string {
	return []string{"npm", "install", "-g", "@earendil-works/pi-coding-agent"}
}
func (d piDriver) UpgradeCommand() ([]string, error) { return upgradeCommand(d) }
func (piDriver) LatestVersion(ctx context.Context) (string, error) {
	return npmLatest(ctx, "@earendil-works/pi-coding-agent")
}

func (grokDriver) InstallCommand() []string {
	return []string{"npm", "install", "-g", "@xai-official/grok"}
}
func (d grokDriver) UpgradeCommand() ([]string, error) { return upgradeCommand(d) }
func (grokDriver) LatestVersion(ctx context.Context) (string, error) {
	return npmLatest(ctx, "@xai-official/grok")
}

// agy's installer is a script, so it is downloaded and hashed before it runs. Only the
// POSIX script is known; Windows has no installer here.
func (agyDriver) InstallScript(goos string) (InstallScript, bool) {
	if goos == "windows" {
		return InstallScript{}, false
	}
	return InstallScript{URL: "https://antigravity.google/cli/install.sh", Interpreter: "bash"}, true
}
func (agyDriver) InstallCommand() []string { return nil }

// agy has no update command of its own, so the installer script runs again.
func (agyDriver) UpgradeCommand() ([]string, error)             { return nil, nil }
func (agyDriver) LatestVersion(context.Context) (string, error) { return "", ErrNoLatest }
