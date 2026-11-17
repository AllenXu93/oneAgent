// Package config loads the machine's oneagent configuration.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config is ~/.config/oneagent/config.toml. A missing file means all defaults.
type Config struct {
	// Machine names this machine in the database. Defaults to the hostname.
	Machine string `toml:"machine"`
	// Bin gives the binary to run for an engine ID, such as claude = "/opt/claude/bin/claude".
	// ONEAGENT_BIN_<ENGINE> overrides an entry. Loading the file does not apply it:
	// session.NewManager hands it to engine.SetBinOverrides, and a host that only uses
	// the engine or clis packages calls that itself once at startup.
	Bin      map[string]string `toml:"bin"`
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
	Remote struct {
		// AcceptCommands lets anyone with database access start agents here.
		AcceptCommands bool `toml:"accept_commands"`
		// URL, Token and CA configure a client of another machine's gateway,
		// such as the desktop's. They replace direct database access; when URL
		// is set the client reads and controls sessions through the gateway.
		URL   string `toml:"url"`
		Token string `toml:"token"`
		CA    string `toml:"ca"`
	} `toml:"remote"`
	// Gateway configures `oneagent serve`. Its mode only changes how the
	// listener is reached; the API is the same in both modes.
	Gateway Gateway `toml:"gateway"`
	// Upload sends collected sessions to a gateway instead of a database. It
	// lets a machine sync without direct Postgres access; when both are set,
	// Upload wins for the daemon.
	Upload Upload `toml:"upload"`
}

// Upload is the gateway a daemon uploads to.
type Upload struct {
	URL   string `toml:"url"`
	Token string `toml:"token"`
	// CA is an extra PEM certificate to trust, for a gateway with a self-signed
	// certificate. The system roots still apply.
	CA string `toml:"ca"`
}

// Gateway is the mobile gateway's configuration. Mode is "tailnet" (bound to a
// Tailscale address, HTTP is already encrypted) or "public" (TLS here or behind
// a reverse proxy). Tokens are device credentials; only Control tokens may
// change sessions.
type Gateway struct {
	Listen        string                  `toml:"listen"`
	Mode          string                  `toml:"mode"`
	AllowMachines []string                `toml:"allow_machines"`
	TLSCert       string                  `toml:"tls_cert"`
	TLSKey        string                  `toml:"tls_key"`
	TrustProxy    bool                    `toml:"trust_proxy"`
	Tokens        map[string]GatewayToken `toml:"tokens"`
}

// GatewayToken is one device's credential. Control can read and change sessions;
// Ingest can only upload and claim commands, and Machine (when set) limits both to
// that machine. A token with Control also has read access.
type GatewayToken struct {
	Secret  string `toml:"secret"`
	Control bool   `toml:"control"`
	Ingest  bool   `toml:"ingest"`
	Machine string `toml:"machine"`
}

// CheckGateway validates the gateway settings that only `oneagent serve` needs.
// Load does not call it, so other commands keep working with a partial file.
func (c Config) CheckGateway() error {
	switch c.Gateway.Mode {
	case "", "tailnet", "public":
	default:
		return fmt.Errorf("config: [gateway].mode must be tailnet or public, got %q", c.Gateway.Mode)
	}
	if len(c.Gateway.Tokens) == 0 {
		return errors.New("config: [gateway] needs at least one token under [gateway.tokens]")
	}
	for name, token := range c.Gateway.Tokens {
		if token.Secret == "" {
			return fmt.Errorf("config: [gateway.tokens].%s needs a secret", name)
		}
	}
	if c.Gateway.Mode == "public" && (c.Gateway.TLSCert == "" || c.Gateway.TLSKey == "") && !c.Gateway.TrustProxy {
		return errors.New("config: [gateway] mode public needs tls_cert and tls_key, or trust_proxy behind a TLS reverse proxy")
	}
	return nil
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
		base := os.Getenv("XDG_CONFIG_HOME")
		if base == "" {
			base = filepath.Join(home, ".config")
		}
		path = filepath.Join(base, "oneagent", "config.toml")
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
	for i, dir := range cfg.Collect.ExcludeDirs {
		cfg.Collect.ExcludeDirs[i] = expand(dir, home)
	}
	if cfg.Gateway.Listen == "" {
		cfg.Gateway.Listen = "127.0.0.1:8787"
	}
	if cfg.Gateway.Mode == "" {
		cfg.Gateway.Mode = "tailnet"
	}
	cfg.Gateway.TLSCert = expand(cfg.Gateway.TLSCert, home)
	cfg.Gateway.TLSKey = expand(cfg.Gateway.TLSKey, home)
	cfg.Upload.CA = expand(cfg.Upload.CA, home)
	cfg.Remote.CA = expand(cfg.Remote.CA, home)
	return cfg, nil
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
