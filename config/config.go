// Package config loads the machine's oneagent configuration.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/AllenXu93/oneAgent/internal/gatewaytoken"
)

// Config is ~/.config/oneagent/config.toml. A missing file means all defaults.
type Config struct {
	// Machine names this machine in the database. Defaults to the hostname.
	Machine string `toml:"machine"`
	// Bin gives the binary to run for an engine ID, such as claude = "/opt/claude/bin/claude".
	// ONEAGENT_BIN_<ENGINE> overrides an entry. Loading the file does not apply it:
	// session.NewManager hands it to engine.SetBinOverrides, and a host that only uses
	// the engine or clis packages calls that itself once at startup.
	Bin   map[string]string `toml:"bin"`
	Codex struct {
		Interactive bool `toml:"interactive"`
	} `toml:"codex"`
	Database struct {
		URL string `toml:"url"`
	} `toml:"database"`
	Collect struct {
		// Enabled is for hosts that embed collection and leave it off by default.
		// Running `oneagent daemon` is already an explicit choice to collect.
		Enabled     bool     `toml:"enabled"`
		ExcludeDirs []string `toml:"exclude_dirs"`
		// Dirs overrides where a CLI keeps its sessions, by engine ID. In the file each
		// is a key named <engine>_dir.
		Dirs map[string]string `toml:"-"`
	} `toml:"collect"`
	Work struct {
		Roots []string `toml:"roots"`
	} `toml:"work"`
	Remote struct {
		// AcceptCommands lets anyone with database access start agents here.
		AcceptCommands    bool     `toml:"accept_commands"`
		BrowseRoots       []string `toml:"browse_roots"`
		GitHubReviews     bool     `toml:"github_reviews"`
		GitHubReviewWrite bool     `toml:"github_review_write"`
		// Enabled turns the gateway connection off while keeping URL and Token,
		// so the desktop can switch remote mode back on without the token again.
		// Nil means on when URL is set, so an older config keeps working.
		Enabled *bool `toml:"enabled"`
		// URL, Token and CA configure a client of another machine's gateway,
		// such as the desktop's. They replace direct database access; when URL
		// is set the client reads and controls sessions through the gateway.
		GatewayRoute
	} `toml:"remote"`
	// Gateway configures `oneagent serve`. Its mode only changes how the
	// listener is reached; the API is the same in both modes.
	Gateway Gateway `toml:"gateway"`
	// Upload sends collected sessions to a gateway instead of a database. It
	// lets a machine sync without direct Postgres access; when both are set,
	// Upload wins for the daemon.
	Upload Upload `toml:"upload"`
	// LiveDrafts optionally connects to a gateway for in-progress replies
	// when collected sessions are uploaded directly to Postgres.
	LiveDrafts Upload `toml:"live_drafts"`
}

// Upload configures the daemon's ingest connection.
type Upload = GatewayRoute

// GatewayRoute holds credentials and transport settings for one gateway.
type GatewayRoute struct {
	URL   string `toml:"url"`
	Token string `toml:"token"`
	// CA is an extra PEM certificate to trust, for a gateway with a self-signed
	// certificate. The system roots still apply.
	CA                 string `toml:"ca"`
	RequireTLS         bool   `toml:"require_tls"`
	DisableCompression bool   `toml:"disable_compression"`
}

// DraftIngest returns the gateway connection for temporary worker output.
func (c Config) DraftIngest() Upload {
	if c.LiveDrafts.URL != "" {
		return c.LiveDrafts
	}
	return c.Upload
}

// Gateway is the mobile gateway's configuration. Mode is "tailnet" (bound to a
// Tailscale address, HTTP is already encrypted) or "public" (TLS here or behind
// a reverse proxy). Tokens are device credentials; only Control tokens may
// change sessions.
type Gateway struct {
	ExpoPush         bool                    `toml:"expo_push"`
	AssistantSocket  string                  `toml:"assistant_socket"`
	HandoffDirectory string                  `toml:"handoff_directory"`
	Listen           string                  `toml:"listen"`
	Mode             string                  `toml:"mode"`
	AllowMachines    []string                `toml:"allow_machines"`
	TLSCert          string                  `toml:"tls_cert"`
	TLSKey           string                  `toml:"tls_key"`
	TrustProxy       bool                    `toml:"trust_proxy"`
	Tokens           map[string]GatewayToken `toml:"tokens"`
}

// GatewayToken is one device's credential. Control can read and change sessions;
// Ingest can only upload and claim commands, and Machine (when set) limits both to
// that machine. A token with Control also has read access.
type GatewayToken struct {
	AssistantOwner string `toml:"assistant_owner"`
	HandoffOnly    bool   `toml:"handoff_only"`
	Secret         string `toml:"secret"`
	Control        bool   `toml:"control"`
	Ingest         bool   `toml:"ingest"`
	Machine        string `toml:"machine"`
}

// CheckGateway validates the gateway settings that only `oneagent serve` needs.
// Load does not call it, so other commands keep working with a partial file.
func (c Config) CheckGateway() error {
	switch c.Gateway.Mode {
	case "", "tailnet", "public":
	default:
		return fmt.Errorf("config: [gateway].mode must be tailnet or public, got %q", c.Gateway.Mode)
	}
	if socket := c.Gateway.AssistantSocket; socket != "" && !filepath.IsAbs(socket) {
		return errors.New("config: [gateway].assistant_socket must be an absolute path")
	}
	if len(c.Gateway.Tokens) == 0 {
		return errors.New("config: [gateway] needs at least one token under [gateway.tokens]")
	}
	for name, token := range c.Gateway.Tokens {
		if !gatewaytoken.Valid(token.Secret) {
			return fmt.Errorf("config: [gateway.tokens].%s needs a secret unique to the device (run oneagent serve token)", name)
		}
	}
	if c.Gateway.Mode == "public" && (c.Gateway.TLSCert == "" || c.Gateway.TLSKey == "") && !c.Gateway.TrustProxy {
		return errors.New("config: [gateway] mode public needs tls_cert and tls_key, or trust_proxy behind a TLS reverse proxy")
	}
	return nil
}

// RemoteEnabled reports whether this machine should talk to a gateway. A
// config that predates [remote].enabled is on when it names a URL.
func (c Config) RemoteEnabled() bool {
	return c.Remote.URL != "" && (c.Remote.Enabled == nil || *c.Remote.Enabled)
}

// DefaultPath is the configuration file Load reads when given an empty path.
func DefaultPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "oneagent", "config.toml"), nil
}

// Load reads path, or the default location when path is empty.
func Load(path string) (Config, error) {
	var cfg Config
	home, err := os.UserHomeDir()
	if err != nil {
		return cfg, err
	}
	explicit := path != ""
	if !explicit {
		if path, err = DefaultPath(); err != nil {
			return cfg, err
		}
	}
	if _, err = toml.DecodeFile(path, &cfg); err != nil && (explicit || !errors.Is(err, os.ErrNotExist)) {
		return cfg, err
	}
	if err = loadSessionDirs(path, &cfg); err != nil && (explicit || !errors.Is(err, os.ErrNotExist)) {
		return cfg, err
	}
	if err = cfg.checkBins(); err != nil {
		return cfg, err
	}
	if url := os.Getenv("ONEAGENT_DATABASE_URL"); url != "" {
		cfg.Database.URL = url
	}
	if name := os.Getenv("ONEAGENT_MACHINE"); name != "" {
		cfg.Machine = name
	}
	if cfg.Machine == "" {
		if cfg.Machine, err = os.Hostname(); err != nil {
			return cfg, err
		}
	}
	for i, dir := range cfg.Remote.BrowseRoots {
		// Resolve configured aliases once. Replacing a directory with a
		// symlink later must not silently widen remote browsing permissions.
		cfg.Remote.BrowseRoots[i] = realpath(expand(dir, home))
	}
	for i, dir := range cfg.Work.Roots {
		cfg.Work.Roots[i] = expand(dir, home)
	}
	for i, dir := range cfg.Collect.ExcludeDirs {
		cfg.Collect.ExcludeDirs[i] = expand(dir, home)
	}
	if cfg.Gateway.Listen == "" {
		cfg.Gateway.Listen = "127.0.0.1:8787"
	}
	if cfg.Gateway.Mode == "" {
		cfg.Gateway.Mode = "tailnet"
	}
	cfg.Gateway.AssistantSocket = expand(cfg.Gateway.AssistantSocket, home)
	cfg.Gateway.TLSCert = expand(cfg.Gateway.TLSCert, home)
	cfg.Gateway.TLSKey = expand(cfg.Gateway.TLSKey, home)
	cfg.Upload.CA = expand(cfg.Upload.CA, home)
	cfg.LiveDrafts.CA = expand(cfg.LiveDrafts.CA, home)
	cfg.Remote.CA = expand(cfg.Remote.CA, home)
	return cfg, nil
}

// RemoteFile is the [remote] section as a settings page writes it. An empty
// URL writes only the switch, since there is no server for a token to belong
// to.
type RemoteFile struct {
	Enabled bool
	URL     string
	Token   string
	CA      string
}

// SaveRemote writes the [remote] section of the config at path, keeping the
// rest of the file and the section's other keys. An empty path means the
// default file. The file is created when missing and written owner-only,
// because the section holds a gateway token.
func SaveRemote(path string, r RemoteFile) error {
	if path == "" {
		var err error
		if path, err = DefaultPath(); err != nil {
			return err
		}
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	lines := setRemoteSection(splitLines(string(data)), r)
	body := strings.Join(lines, "\n")
	if body != "" {
		body += "\n"
	}
	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*.toml")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err = tmp.WriteString(body); err == nil {
		err = tmp.Close()
	} else {
		_ = tmp.Close()
	}
	if err == nil {
		err = os.Rename(name, path)
	}
	if err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// splitLines splits a file into lines without keeping the final empty line, so
// joining them again does not add a blank line.
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// setRemoteSection replaces the keys SaveRemote owns in [remote] and inserts
// the section at the end when it is missing. Other lines keep their order.
func setRemoteSection(lines []string, r RemoteFile) []string {
	values := []string{"enabled = " + boolText(r.Enabled)}
	if r.URL != "" {
		values = append(values, "url = "+tomlString(r.URL))
		if r.Token != "" {
			values = append(values, "token = "+tomlString(r.Token))
		}
		if r.CA != "" {
			values = append(values, "ca = "+tomlString(r.CA))
		}
	}

	start := -1
	for i, line := range lines {
		if isTable(line, "remote") {
			start = i
			break
		}
	}
	if start < 0 {
		if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
			lines = append(lines, "")
		}
		lines = append(lines, "[remote]")
		return append(lines, values...)
	}

	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "[") {
			end = i
			break
		}
	}
	out := make([]string, 0, len(lines)+len(values))
	out = append(out, lines[:start+1]...)
	out = append(out, values...)
	for _, line := range lines[start+1 : end] {
		if isRemoteKey(line) {
			continue
		}
		out = append(out, line)
	}
	return append(out, lines[end:]...)
}

// isRemoteKey reports whether line assigns one of the keys SaveRemote owns.
// A commented-out assignment is left alone.
func isRemoteKey(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return false
	}
	key, _, ok := strings.Cut(trimmed, "=")
	if !ok {
		return false
	}
	switch strings.TrimSpace(key) {
	case "enabled", "url", "token", "ca":
		return true
	}
	return false
}

// isTable reports whether line opens the table named name, with or without a
// trailing comment.
func isTable(line, name string) bool {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "[[") {
		return false
	}
	close := strings.Index(trimmed, "]")
	if close < 0 || strings.TrimSpace(trimmed[1:close]) != name {
		return false
	}
	rest := strings.TrimSpace(trimmed[close+1:])
	return rest == "" || strings.HasPrefix(rest, "#")
}

func boolText(on bool) string {
	if on {
		return "true"
	}
	return "false"
}

// tomlString quotes a basic-string value. A URL or token is normally plain
// ASCII; the escapes cover the rest without leaving the TOML syntax.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
				continue
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// checkBins requires each [bin] entry to be a bare command name, an absolute path, or
// a ~ path. A relative path would resolve against whatever directory the process
// happens to be in, so it is refused when the file is loaded.
func (c Config) checkBins() error {
	for id, bin := range c.Bin {
		switch {
		case bin == "", bin == "~", strings.HasPrefix(bin, "~/"), strings.HasPrefix(bin, `~\`), filepath.IsAbs(bin):
		case strings.ContainsAny(bin, `/\`):
			return fmt.Errorf("config: [bin].%s must be an absolute path or a bare command name, not %q", id, bin)
		}
	}
	return nil
}

// loadSessionDirs reads the <engine>_dir keys. They are found by name so that a new CLI
// needs no change here.
func loadSessionDirs(path string, cfg *Config) error {
	var file struct {
		Collect map[string]any `toml:"collect"`
	}
	if _, err := toml.DecodeFile(path, &file); err != nil {
		return err
	}
	for key, value := range file.Collect {
		id, ok := strings.CutSuffix(key, "_dir")
		if !ok {
			continue
		}
		dir, ok := value.(string)
		if !ok {
			return fmt.Errorf("%s: collect.%s must be a string", path, key)
		}
		if cfg.Collect.Dirs == nil {
			cfg.Collect.Dirs = map[string]string{}
		}
		cfg.Collect.Dirs[id] = dir
	}
	return nil
}

// SessionRoot is where a CLI keeps its sessions: the configured directory, or fallback,
// the driver's own default.
func (c Config) SessionRoot(engineID, fallback string) string {
	root := c.Collect.Dirs[engineID]
	if root == "" {
		root = fallback
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return root
	}
	return expand(root, home)
}

func expand(path, home string) string {
	if path == "~" {
		return home
	}
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(home, path[2:])
	}
	return path
}

// Excluded reports whether cwd is one of the excluded directories or inside one.
// Symlinks are resolved on both sides when the paths still exist.
func (c Config) Excluded(cwd string) bool {
	cwd = realpath(cwd)
	for _, dir := range c.Collect.ExcludeDirs {
		dir = realpath(dir)
		if cwd == dir || strings.HasPrefix(cwd, strings.TrimSuffix(dir, "/")+"/") {
			return true
		}
	}
	return false
}

func realpath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}
