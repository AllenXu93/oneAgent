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
	UpgradeCommand() []string
	// LatestVersion looks up the newest release. It fails when it cannot say, which
	// matters only to `cli list --check`.
	LatestVersion(ctx context.Context) (string, error)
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

func (claudeDriver) InstallCommand() []string {
	return []string{"sh", "-c", "curl -fsSL https://claude.ai/install.sh | bash"}
}
func (claudeDriver) UpgradeCommand() []string { return []string{"claude", "update"} }
func (claudeDriver) LatestVersion(ctx context.Context) (string, error) {
	return npmLatest(ctx, "@anthropic-ai/claude-code")
}

func (codexDriver) InstallCommand() []string {
	return []string{"npm", "install", "-g", "@openai/codex"}
}
func (codexDriver) UpgradeCommand() []string { return []string{"codex", "update"} }
func (codexDriver) LatestVersion(ctx context.Context) (string, error) {
	return npmLatest(ctx, "@openai/codex")
}

func (piDriver) InstallCommand() []string {
	return []string{"npm", "install", "-g", "@earendil-works/pi-coding-agent"}
}
func (piDriver) UpgradeCommand() []string { return []string{"pi", "update"} }
func (piDriver) LatestVersion(ctx context.Context) (string, error) {
	return npmLatest(ctx, "@earendil-works/pi-coding-agent")
}

func (agyDriver) InstallCommand() []string {
	return []string{"sh", "-c", "curl -fsSL https://antigravity.google/cli/install.sh | bash"}
}

// agy has no update command of its own, so the installer runs again.
func (d agyDriver) UpgradeCommand() []string                    { return d.InstallCommand() }
func (agyDriver) LatestVersion(context.Context) (string, error) { return "", ErrNoLatest }
