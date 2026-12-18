package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func modelIDs(c Catalog) string {
	ids := make([]string, len(c.Models))
	for i, m := range c.Models {
		ids[i] = m.ID
	}
	return strings.Join(ids, ",")
}

func TestMapEffort(t *testing.T) {
	driver := func(id string) Driver {
		d, err := Lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	cases := []struct{ engine, in, want string }{
		{"claude", "high", "high"},
		{"claude", "minimal", "low"}, // nothing lower, so the nearest above
		{"codex", "max", "xhigh"},    // the nearest below
		{"codex", "minimal", "low"},
		{"pi", "off", "off"},
		{"pi", "minimal", "minimal"},
		{"claude", "", ""},
	}
	for _, c := range cases {
		got, err := MapEffort(driver(c.engine), c.in)
		if err != nil || got != c.want {
			t.Errorf("%s %q -> %q, %v; want %q", c.engine, c.in, got, err, c.want)
		}
	}
	for _, name := range []string{"claude", "codex", "agy"} {
		if _, err := MapEffort(driver(name), "off"); err == nil {
			t.Errorf("%s accepted off, which it cannot honor", name)
		}
	}
	if _, err := MapEffort(driver("claude"), "extreme"); err == nil {
		t.Error("a level off the scale was accepted")
	}
}

// The mapped level is what runs and what the result reports.
func TestMappedEffortReachesTheCLI(t *testing.T) {
	d, _ := Lookup("claude")
	h := newHarness(t, d, "ok")
	req := h.request(false)
	req.Effort = "minimal"
	o := h.run(req)
	if o.result.Err != nil || o.result.Effort != "low" || !strings.Contains(h.logged(), `"--effort" "low"`) {
		t.Fatalf("result = %+v\nlog:\n%s", o.result, h.logged())
	}
	req.Effort = "off"
	if o = h.run(req); o.result.Err == nil {
		t.Fatal("off was quietly turned into something else")
	}
}

func TestModelsFromEachCLI(t *testing.T) {
	ctx := context.Background()
	claude, _ := Lookup("claude")
	h := newHarness(t, claude, "ok")
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	catalog := func(id string) Catalog {
		d, err := Lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		return d.Models(ctx, bin, append(h.env, "FAKE_CLI="+id))
	}

	codex := catalog("codex")
	if codex.Source != "cli" || modelIDs(codex) != fakeModel || codex.Default != fakeModel {
		t.Fatalf("codex = %+v", codex)
	}
	// ultra is not on the unified scale, and a hidden model is not offered.
	if m := codex.Models[0]; m.Name != "Fake" || !m.Images || !m.Fast || !slices.Equal(m.Efforts, []string{"low", "high"}) {
		t.Fatalf("codex model = %+v", m)
	}

	pi := catalog("pi")
	if pi.Source != "cli" || modelIDs(pi) != "fake/fake-model,fake/deep-model" {
		t.Fatalf("pi = %+v", pi)
	}
	if !slices.Equal(pi.Models[0].Efforts, []string{"off"}) || pi.Models[0].Images || len(pi.Models[1].Efforts) != 7 || !pi.Models[1].Images {
		t.Fatalf("pi models = %+v", pi.Models)
	}

	if agy := catalog("agy"); agy.Source != "cli" || modelIDs(agy) != "fast,deep" || agy.Models[0].Name != "Fast model" {
		t.Fatalf("agy = %+v", agy)
	}

	// A CLI that is not installed has no catalog.
	d, _ := Lookup("codex")
	if got := d.Models(ctx, "", nil); got.Source != "unavailable" || len(got.Models) != 0 {
		t.Fatalf("no binary: %+v", got)
	}
}

func TestPiDefaultModelComesFromSettings(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"defaultProvider":"fake","defaultModel":"deep-model"}`), 0600); err != nil {
		t.Fatal(err)
	}
	claude, _ := Lookup("claude")
	h := newHarness(t, claude, "ok")
	bin, _ := os.Executable()
	d, _ := Lookup("pi")
	got := d.Models(context.Background(), bin, append(h.env, "FAKE_CLI=pi", "PI_CODING_AGENT_DIR="+dir))
	if got.Default != "fake/deep-model" {
		t.Fatalf("default = %q", got.Default)
	}
}

func TestClaudeModels(t *testing.T) {
	ctx := context.Background()
	d, _ := Lookup("claude")
	dir := t.TempDir()
	env := []string{"CLAUDE_CONFIG_DIR=" + dir}

	builtin := d.Models(ctx, "", env)
	if builtin.Source != "builtin" || !strings.Contains(modelIDs(builtin), "claude-opus-5,") || !strings.HasSuffix(modelIDs(builtin), "opus,sonnet,haiku,fable") || builtin.Default != "" {
		t.Fatalf("builtin = %+v", builtin)
	}

	// Aliases set to real names are all this key can run. A flag the CLI left in the
	// settings file is never the default.
	aliases := `{"model":"--help","env":{"ANTHROPIC_DEFAULT_OPUS_MODEL":"glm-5","ANTHROPIC_DEFAULT_SONNET_MODEL":"kimi","ANTHROPIC_DEFAULT_HAIKU_MODEL":"kimi"}}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(aliases), 0600); err != nil {
		t.Fatal(err)
	}
	if got := d.Models(ctx, "", env); got.Source != "config" || modelIDs(got) != "kimi,glm-5" || got.Default != "kimi" || !got.Models[0].Images {
		t.Fatalf("aliases = %+v", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"model":"--help"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got := d.Models(ctx, "", env); got.Default != "" {
		t.Fatalf("a flag became the default: %+v", got)
	}

	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"glm-5","display_name":"GLM"},{"id":"kimi"}]}`))
	}))
	defer gateway.Close()
	settings := `{"model":"glm-5","env":{"ANTHROPIC_BASE_URL":"` + gateway.URL + `","ANTHROPIC_AUTH_TOKEN":"secret"}}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	got := d.Models(ctx, "", env)
	if got.Source != "config" || modelIDs(got) != "glm-5,kimi" || got.Default != "glm-5" || got.Models[0].Name != "GLM" {
		t.Fatalf("gateway = %+v", got)
	}

	// A gateway that does not answer falls back to the aliases but keeps the default.
	gateway.Close()
	if got = d.Models(ctx, "", env); got.Source != "builtin" || got.Default != "glm-5" {
		t.Fatalf("dead gateway = %+v", got)
	}

	// Credentials go only to this machine.
	remote := `{"model":"x","env":{"ANTHROPIC_BASE_URL":"https://example.invalid","ANTHROPIC_AUTH_TOKEN":"secret"}}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(remote), 0600); err != nil {
		t.Fatal(err)
	}
	if got = d.Models(ctx, "", env); got.Source != "builtin" {
		t.Fatalf("remote base = %+v", got)
	}
}

// ONEAGENT_REAL_CODEX is the codex binary. Its bundled catalog needs no login.
func TestRealCodexModels(t *testing.T) {
	bin := os.Getenv("ONEAGENT_REAL_CODEX")
	if bin == "" {
		t.Skip("ONEAGENT_REAL_CODEX not set")
	}
	d, _ := Lookup("codex")
	catalog := d.Models(context.Background(), bin, nil)
	if catalog.Source != "cli" || len(catalog.Models) == 0 {
		t.Fatalf("catalog = %+v", catalog)
	}
	for _, m := range catalog.Models {
		if m.ID == "" || len(m.Efforts) == 0 || !m.Images {
			t.Fatalf("model = %+v", m)
		}
		t.Logf("%s %v images=%v", m.ID, m.Efforts, m.Images)
	}
}

func TestInstallers(t *testing.T) {
	// npm packages install and upgrade through npm, whatever the CLI's binary is.
	npm := map[string]string{
		"codex": "npm install -g @openai/codex",
		"pi":    "npm install -g @earendil-works/pi-coding-agent",
		"grok":  "npm install -g @xai-official/grok",
	}
	for _, d := range All() {
		installer, ok := d.(Installer)
		if !ok {
			t.Fatalf("%s cannot be installed", d.ID())
		}
		switch d.ID() {
		case "claude", "agy":
			// These are installed by a downloaded script, and agy upgrades by running
			// it again. claude's own updater resolves the configured binary; it may be
			// missing on this machine, which is reported rather than hidden.
			if command := installer.InstallCommand(); command != nil {
				t.Errorf("%s install command = %v, want the script", d.ID(), command)
			}
			command, err := installer.UpgradeCommand()
			if d.ID() == "agy" && (err != nil || command != nil) {
				t.Errorf("agy upgrade = %v, %v", command, err)
			}
			if d.ID() == "claude" && err == nil && (len(command) != 2 || command[1] != "update") {
				t.Errorf("claude upgrade = %v", command)
			}
		default:
			if got := strings.Join(installer.InstallCommand(), " "); got != npm[d.ID()] {
				t.Errorf("%s install = %q", d.ID(), got)
			}
			command, err := installer.UpgradeCommand()
			if d.ID() == "codex" {
				if err != nil || strings.Join(command, " ") != npm[d.ID()] {
					t.Errorf("codex upgrade = %v, %v", command, err)
				}
			} else if err == nil && (len(command) != 2 || command[1] != "update") {
				t.Errorf("pi upgrade = %v", command)
			}
		}
	}
	scripts := map[string]InstallScript{
		"claude": {URL: "https://claude.ai/install.sh", Interpreter: "bash"},
		"agy":    {URL: "https://antigravity.google/cli/install.sh", Interpreter: "bash"},
	}
	if runtime.GOOS == "windows" {
		scripts["claude"] = InstallScript{URL: "https://claude.ai/install.ps1", Interpreter: "pwsh"}
		delete(scripts, "agy")
	}
	for _, d := range All() {
		want, wantsScript := scripts[d.ID()]
		scripted, implements := d.(ScriptInstaller)
		var got InstallScript
		ok := false
		if implements {
			got, ok = scripted.InstallScript(runtime.GOOS)
		}
		if ok != wantsScript || (ok && got != want) {
			t.Errorf("%s script = %+v, %v; want %+v, %v", d.ID(), got, ok, want, wantsScript)
		}
	}
	agy, _ := Lookup("agy")
	if _, err := agy.(Installer).LatestVersion(context.Background()); !errors.Is(err, ErrNoLatest) {
		t.Fatalf("agy latest: %v", err)
	}
}

func TestNpmLatest(t *testing.T) {
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/@openai%2Fcodex/latest":
			_, _ = w.Write([]byte(`{"name":"@openai/codex","version":"0.170.1"}`))
		case "/empty/latest":
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer registry.Close()
	previous := npmRegistry
	npmRegistry = registry.URL
	defer func() { npmRegistry = previous }()
	if v, err := npmLatest(context.Background(), "@openai/codex"); err != nil || v != "0.170.1" {
		t.Fatalf("codex = %q, %v", v, err)
	}
	for _, pkg := range []string{"missing", "empty"} {
		if v, err := npmLatest(context.Background(), pkg); err == nil {
			t.Errorf("%s gave %q", pkg, v)
		}
	}
}
