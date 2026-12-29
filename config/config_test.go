package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBinTableIsRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[bin]\nclaude = \"/opt/claude/bin/claude\"\npi = \"~/bin/pi\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bin["claude"] != "/opt/claude/bin/claude" || cfg.Bin["pi"] != "~/bin/pi" {
		t.Fatalf("cfg.Bin = %+v", cfg.Bin)
	}
}

// A relative [bin] value would depend on the process's working directory.
func TestBinTableRefusesRelativePaths(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[bin]\nclaude = \"./bin/claude\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "[bin].claude") {
		t.Fatalf("relative path: %v", err)
	}
	// A bare command name is fine: PATH resolves it.
	if err := os.WriteFile(path, []byte("[bin]\nclaude = \"claude\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
}

func TestSessionDirsAreFoundByName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "config.toml")
	content := "[collect]\nclaude_dir = \"~/c\"\nnewcli_dir = \"/n\"\nexclude_dirs = [\"~/private\"]\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.SessionRoot("claude", "/default"); got != filepath.Join(home, "c") {
		t.Fatalf("claude root = %q", got)
	}
	if got := cfg.SessionRoot("newcli", "/default"); got != "/n" {
		t.Fatalf("newcli root = %q", got)
	}
	if got := cfg.SessionRoot("codex", "~/d"); got != filepath.Join(home, "d") {
		t.Fatalf("fallback root = %q", got)
	}
	if !cfg.Excluded(filepath.Join(home, "private", "x")) {
		t.Fatal("exclude_dirs must still apply")
	}
}

func TestSessionDirMustBeAString(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[collect]\nclaude_dir = 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "claude_dir") {
		t.Fatalf("err = %v", err)
	}
}

func TestMissingDefaultFileMeansDefaults(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Machine == "" || len(cfg.Collect.Dirs) != 0 {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestSaveRemoteKeepsTheRestOfTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	content := "machine = \"x\"\n\n[bin]\nclaude = \"claude\"\n\n[remote]\naccept_commands = true\nrequire_tls = true\ndisable_compression = true\nurl = \"https://old.example\"\n\n[collect]\nexclude_dirs = [\"~/private\"]\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	err := SaveRemote(path, RemoteFile{
		Enabled: true, URL: "https://new.example", Token: "s3cret", CA: "/tmp/ca.pem",
	})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[bin]\nclaude = \"claude\"",
		"[remote]\nenabled = true\nurl = \"https://new.example\"\ntoken = \"s3cret\"\nca = \"/tmp/ca.pem\"\naccept_commands = true",
		"[collect]\nexclude_dirs",
	} {
		if !strings.Contains(string(saved), want) {
			t.Fatalf("saved config lost %q:\n%s", want, saved)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0600 {
		t.Fatalf("mode = %o, want 600", mode)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Remote.RequireTLS || !cfg.Remote.DisableCompression || !cfg.RemoteEnabled() || cfg.Remote.URL != "https://new.example" || cfg.Remote.Token != "s3cret" {
		t.Fatalf("cfg.Remote = %+v", cfg.Remote)
	}
}

func TestSaveRemoteAppendsTheSection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := SaveRemote(path, RemoteFile{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(saved), "[remote]\nenabled = false\n"; got != want {
		t.Fatalf("saved = %q, want %q", got, want)
	}
}

// Turning remote mode off keeps the server so it can be turned on again
// without the token.
func TestSaveRemoteOffKeepsTheServer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := SaveRemote(path, RemoteFile{Enabled: true, URL: "https://gw.example", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	if err := SaveRemote(path, RemoteFile{Enabled: false, URL: "https://gw.example", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RemoteEnabled() {
		t.Fatal("remote must be off")
	}
	if cfg.Remote.URL != "https://gw.example" || cfg.Remote.Token != "tok" {
		t.Fatalf("server was lost: %+v", cfg.Remote)
	}
}

// A config written before [remote].enabled existed stays on.
func TestRemoteWithoutEnabledIsOn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[remote]\nurl = \"https://gw\"\ntoken = \"t\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.RemoteEnabled() {
		t.Fatal("a config with a URL and no enabled key must be on")
	}
}

func TestLiveDraftsRouteIsIndependentOfDatabaseAndUploads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfgText := `[database]
url = "postgres://db/oneagent"

[upload]
url = "https://archive.example"
token = "archive"

[live_drafts]
url = "https://live.example"
token = "draft"
ca = "~/gateway.pem"
`
	t.Setenv("ONEAGENT_DATABASE_URL", "")
	if err := os.WriteFile(path, []byte(cfgText), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	route := Upload{URL: "https://live.example", Token: "draft", CA: filepath.Join(home, "gateway.pem")}
	upload := Upload{URL: "https://archive.example", Token: "archive"}
	if cfg.Database.URL != "postgres://db/oneagent" || cfg.Upload != upload || cfg.DraftIngest() != route {
		t.Fatal("database, history upload and live draft routes were not kept independent")
	}
	cfg.LiveDrafts = Upload{}
	if cfg.DraftIngest() != upload {
		t.Fatal("existing history ingest should carry drafts by default")
	}
	cfg.Upload = Upload{}
	if cfg.DraftIngest() != (Upload{}) {
		t.Fatal("a database alone should not initiate a gateway stream")
	}
}

func TestBrowseRootsConfiguration(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ONEAGENT_DATABASE_URL", "")
	path := filepath.Join(home, "server.toml")
	for _, list := range []string{"[]", `["~/code"]`} {
		if err := os.WriteFile(path, []byte("[remote]\nbrowse_roots = "+list+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		roots := cfg.Remote.BrowseRoots
		if roots == nil || list == "[]" && len(roots) != 0 || list != "[]" && (len(roots) != 1 || roots[0] != filepath.Join(home, "code")) {
			t.Fatalf("roots = %#v", roots)
		}
	}
}
