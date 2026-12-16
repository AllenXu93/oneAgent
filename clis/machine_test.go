package clis

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// fakeCLI writes a shell script that answers like the registered CLIs' probes. It lets a test
// install the same binary under every engine ID.
func fakeCLI(t *testing.T, dir, name, script string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

const answeringScript = `case "$1" in
--version) echo "fake 9.9.9" ;;
--list-models) printf 'provider  model  context  max-out  thinking  images\nfake  m1  32K  4K  yes  no\n' ;;
models) printf 'm-one\tModel One\n  * grok-4.7 (default)\n' ;;
debug) printf '{"models":[{"slug":"c1","display_name":"Codex One","visibility":"list","supported_reasoning_levels":[],"input_modalities":["text"]}]}\n' ;;
esac
`

func allBins(path string) map[string]string {
	return map[string]string{"claude": path, "codex": path, "agy": path, "pi": path, "grok": path}
}

func TestMachineReportsCapabilitiesModelsAndOverrides(t *testing.T) {
	bin := fakeCLI(t, t.TempDir(), "fake", answeringScript)
	home := t.TempDir()
	writeSkill(t, filepath.Join(home, ".claude", "skills"), "review", "---\nname: review\ndescription: Look closely\n---\n\nbody\n")
	env := []string{"CLAUDE_CONFIG_DIR=" + t.TempDir(), "ANTHROPIC_DEFAULT_SONNET_MODEL=env-model"}
	report, err := Machine(context.Background(), MachineParams{Bins: allBins(bin), Env: env, Home: home, Skills: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.CLIs) != 5 {
		t.Fatalf("CLIs = %+v", report.CLIs)
	}
	byID := map[string]store.CLI{}
	for _, cli := range report.CLIs {
		byID[cli.CLI] = cli
		if cli.Path != bin || cli.Version != "9.9.9" || cli.Error != "" {
			t.Fatalf("%s = %+v", cli.CLI, cli)
		}
	}
	// Probing happens beside each other, but the report keeps engine.All() order.
	order := make([]string, len(report.CLIs))
	for i, cli := range report.CLIs {
		order[i] = cli.CLI
	}
	want := []string{}
	for _, id := range engine.IDs() {
		if _, reported := byID[id]; reported {
			want = append(want, id)
		}
	}
	if !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	if caps := byID["claude"].Capabilities; caps.Steer != engine.SteerNative || !caps.Fork || !caps.SystemPrompt || !caps.Images {
		t.Fatalf("claude capabilities = %+v", caps)
	}
	if caps := byID["agy"].Capabilities; !caps.Fork || caps.ForkAt || caps.SystemPrompt || !caps.NoTools {
		t.Fatalf("agy capabilities = %+v", caps)
	}
	// Env decides Claude's catalog: the alias key names the models this key can run.
	claude := report.Models["claude"]
	if claude.Source != "config" || len(claude.Models) != 1 || claude.Models[0].ID != "env-model" {
		t.Fatalf("claude catalog = %+v", claude)
	}
	pi := report.Models["pi"]
	if len(pi.Models) != 1 || pi.Models[0].ID != "fake/m1" || pi.Models[0].Reasoning != engine.ReasoningSupported {
		t.Fatalf("pi catalog = %+v", pi)
	}
	codex := report.Models["codex"]
	if len(codex.Models) != 1 || codex.Models[0].Reasoning != engine.ReasoningUnsupported {
		t.Fatalf("codex catalog = %+v", codex)
	}
	if got := report.Skills["claude"]; len(got) != 1 || got[0].Name != "review" || got[0].Description != "Look closely" {
		t.Fatalf("claude skills = %+v", got)
	}
	if got, ok := report.Skills["pi"]; !ok || got == nil {
		t.Fatalf("pi skills = %+v, present = %v", got, ok)
	}
}

// Every CLI is probed at the same time: each fake waits until all five have started,
// so the first one would give up if Machine asked them one after another.
func TestMachineProbesCLIsConcurrently(t *testing.T) {
	marks := filepath.Join(t.TempDir(), "marks")
	bin := fakeCLI(t, t.TempDir(), "fake", `case "$1" in
--version)
  echo x >> "`+marks+`"
  n=0
  while [ "$(wc -l < "`+marks+`")" -lt 5 ] && [ $n -lt 600 ]; do sleep 0.01; n=$((n+1)); done
  [ "$(wc -l < "`+marks+`")" -ge 5 ] || exit 1
  echo "fake 1.0.0"
  ;;
--list-models) printf 'provider  model  context  max-out  thinking  images\nfake  m1  32K  4K  yes  no\n' ;;
models) printf 'm-one\tModel One\n  * grok-4.7 (default)\n' ;;
debug) printf '{"models":[]}\n' ;;
esac
`)
	report, err := Machine(context.Background(), MachineParams{
		Bins: allBins(bin), Env: []string{"MARKS=" + marks}, Timeout: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.CLIs) != 5 {
		t.Fatalf("CLIs = %+v", report.CLIs)
	}
	for _, cli := range report.CLIs {
		if cli.Version != "1.0.0" || cli.Error != "" {
			t.Fatalf("%s = %+v", cli.CLI, cli)
		}
	}
}

// A binary that cannot be resolved leaves the CLI out, as when it is not installed.
func TestMachineSkipsMissingBinary(t *testing.T) {
	bin := fakeCLI(t, t.TempDir(), "fake", answeringScript)
	bins := allBins(bin)
	bins["codex"] = filepath.Join(t.TempDir(), "missing")
	report, err := Machine(context.Background(), MachineParams{Bins: bins})
	if err != nil {
		t.Fatal(err)
	}
	for _, cli := range report.CLIs {
		if cli.CLI == "codex" {
			t.Fatalf("codex reported: %+v", report.CLIs)
		}
	}
}

// A CLI that hangs is reported with an Error; the others still answer.
func TestMachineTimesOutOneCLI(t *testing.T) {
	dir := t.TempDir()
	good := fakeCLI(t, dir, "good", answeringScript)
	slow := fakeCLI(t, dir, "slow", `case "$1" in
--version) echo "fake 1.0.0" ;;
--list-models) sleep 30 ;;
esac
`)
	bins := allBins(good)
	bins["pi"] = slow
	start := time.Now()
	// The budget leaves room for a first-run exec of the fake script even when the
	// whole suite runs in parallel; the slow CLI sleeps far past it.
	report, err := Machine(context.Background(), MachineParams{Bins: bins, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("Machine waited %s for one CLI", elapsed)
	}
	var pi *store.CLI
	for i := range report.CLIs {
		if report.CLIs[i].CLI == "pi" {
			pi = &report.CLIs[i]
		}
	}
	if pi == nil || !strings.Contains(pi.Error, "timed out after 5s") {
		t.Fatalf("pi = %+v", pi)
	}
	if report.Models["pi"].Source != "unavailable" || len(report.Models["pi"].Models) != 0 {
		t.Fatalf("pi models = %+v", report.Models["pi"])
	}
	if report.Models["claude"].Source == "unavailable" || len(report.CLIs) != 5 {
		t.Fatalf("the others did not answer: %+v", report)
	}
}

// Old reports have neither capabilities nor skills, and still decode.
func TestMachineInfoOldJSON(t *testing.T) {
	old := `{"clis":[{"cli":"claude","name":"Claude Code","installed":true,"path":"/bin/claude"}],"models":{"claude":{"models":[{"id":"m"}],"source":"builtin"}}}`
	var info store.MachineInfo
	if err := json.Unmarshal([]byte(old), &info); err != nil {
		t.Fatal(err)
	}
	if len(info.CLIs) != 1 || info.CLIs[0].Capabilities.Steer != "" || info.Skills != nil {
		t.Fatalf("info = %+v", info)
	}
}

func TestSkillsRejectsInvalidAndDeduplicates(t *testing.T) {
	home := t.TempDir()
	writeSkill(t, filepath.Join(home, ".pi", "skills"), "first", "---\ndescription: from the user root\n---\nfirst body\n")
	writeSkill(t, filepath.Join(home, ".pi", "agent", "skills"), "first", "second body\n")
	writeSkill(t, filepath.Join(home, ".pi", "skills"), "ok-name", "body\n")
	for _, name := range []string{"Bad_Name", "-lead", "trail-", strings.Repeat("a", 65)} {
		writeSkill(t, filepath.Join(home, ".pi", "skills"), name, "body\n")
	}
	got, err := Skills(context.Background(), SkillsParams{Name: "pi", Home: home})
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(got))
	for i, skill := range got {
		names[i] = skill.Name
	}
	if !slices.Equal(names, []string{"first", "ok-name"}) {
		t.Fatalf("skills = %v", names)
	}
	if !strings.Contains(got[0].Body, "first body") || got[0].Description != "from the user root" ||
		got[0].Path != filepath.Join(home, ".pi", "skills", "first", "SKILL.md") {
		t.Fatalf("first = %+v", got[0])
	}
}

func TestSkillsLimits(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".pi", "skills")
	for i := 0; i < maxSkills+5; i++ {
		writeSkill(t, root, pad(i), "body\n")
	}
	got, err := Skills(context.Background(), SkillsParams{Name: "pi", Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != maxSkills {
		t.Fatalf("%d skills, want %d", len(got), maxSkills)
	}

	// The total bound holds even when every file is just under the per-file bound.
	home = t.TempDir()
	root = filepath.Join(home, ".pi", "skills")
	big := strings.Repeat("x", maxSkillBytes-1)
	for i := 0; i < maxSkillsTotal/maxSkillBytes+2; i++ {
		writeSkill(t, root, pad(i), big)
	}
	got, err = Skills(context.Background(), SkillsParams{Name: "pi", Home: home})
	if err != nil {
		t.Fatal(err)
	}
	want := maxSkillsTotal / maxSkillBytes
	if len(got) != want {
		t.Fatalf("%d skills, want %d", len(got), want)
	}
	writeSkill(t, root, "too-large", strings.Repeat("x", maxSkillBytes+1))
	if skills, _ := Skills(context.Background(), SkillsParams{Name: "pi", Home: home}); len(skills) != want {
		t.Fatalf("an oversized file was read: %d", len(skills))
	}
}

func TestSkillsUnsupportedDriver(t *testing.T) {
	got, err := Skills(context.Background(), SkillsParams{Name: "toolold"})
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("skills = %+v, %v", got, err)
	}
	if _, err = Skills(context.Background(), SkillsParams{Name: "nope"}); err == nil {
		t.Fatal("an unknown CLI was accepted")
	}
}

// pad makes a valid skill name from a number, without leading dashes.
func pad(n int) string {
	const digits = "0123456789"
	return "s" + string(digits[(n/100)%10]) + string(digits[(n/10)%10]) + string(digits[n%10])
}

func writeSkill(t *testing.T, root, name, body string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}
