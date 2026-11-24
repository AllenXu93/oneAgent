package view

import (
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

func TestNewChatUsesMachineAgentDefaultsAndPreservesManualChoices(t *testing.T) {
	fs := newFakeSource(t)
	_ = fs.SetAgentDefaults("", "claude", source.AgentDefaults{Model: "c2", Effort: "high"})
	_ = fs.SetAgentDefaults("", "codex", source.AgentDefaults{Model: "x2", Effort: "low"})
	_ = fs.SetAgentDefaults("cloud", "claude", source.AgentDefaults{Model: "c1", Effort: "low"})
	app := New(fs)
	catalog := []source.EngineInfo{
		{ID: "claude", Models: []string{"c1", "c2"}, Efforts: []string{"low", "high"}},
		{ID: "codex", Models: []string{"x1", "x2"}, Efforts: []string{"low", "high"}},
	}
	app.engines, app.enginesLoaded = catalog, true
	app.openNewChat("/repo")
	nc := app.newChat
	if nc.Model != "c2" || nc.Effort != "high" {
		t.Fatalf("initial defaults: %+v", nc)
	}
	nc.Model, nc.Effort = "", ""
	app.syncNewChat(nc)
	if nc.Model != "" || nc.Effort != "" {
		t.Fatal("manual CLI-default choice was overwritten")
	}
	nc.Engine = "codex"
	app.syncNewChat(nc)
	if nc.Model != "x2" || nc.Effort != "low" {
		t.Fatalf("switched defaults: %+v", nc)
	}
	remote := &newChatState{Machine: "cloud", engines: catalog}
	app.syncNewChat(remote)
	if remote.Model != "c1" || remote.Effort != "low" {
		t.Fatalf("remote defaults: %+v", remote)
	}
	fork := &newChatState{Engine: "claude", Model: "c1", Effort: "low", forkFrom: "original"}
	app.syncNewChat(fork)
	if fork.Model != "c1" || fork.Effort != "low" {
		t.Fatal("fork settings were overwritten")
	}
	_ = fs.SetAgentDefaults("", "claude", source.AgentDefaults{Model: "gone", Effort: "gone"})
	stale := &newChatState{}
	app.syncNewChat(stale)
	if stale.Model != "" || stale.Effort != "" {
		t.Fatal("unavailable defaults were selected")
	}
}

func TestGroupSkillsKeepsMachineAgentCopies(t *testing.T) {
	groups := groupSkills(map[string][]source.EngineInfo{
		"z": {{ID: "codex", Skills: []store.Skill{{Name: "review", Body: "v2", Path: "/z/review/SKILL.md"}}}},
		"a": {
			{ID: "codex", Skills: []store.Skill{{Name: "review", Body: "v1", Description: "review code"}, {Name: "build"}}},
			{ID: "claude", Skills: []store.Skill{{Name: "review", Body: "v1"}}},
		},
	})
	if len(groups) != 2 || groups[0].Name != "build" || groups[1].Name != "review" {
		t.Fatalf("groups: %+v", groups)
	}
	review := groups[1]
	if len(review.Applications) != 3 || review.Description != "review code" {
		t.Fatalf("review: %+v", review)
	}
	if review.Applications[0].Machine != "a" || review.Applications[0].Agent != "claude" || review.Applications[2].Skill.Body != "v2" {
		t.Fatalf("applications: %+v", review.Applications)
	}
}

func TestAgentModelsLineShowsAFewAndTheCount(t *testing.T) {
	line, tip := agentModelsLine([]string{"a", "b"}, []string{"low", "high"})
	if line != "模型: a, b · 思考: low, high" || tip != "a\nb\n\n思考: low, high" {
		t.Fatalf("short catalog: %q / %q", line, tip)
	}
	models := []string{"m1", "m2", "m3", "m4", "m5"}
	line, tip = agentModelsLine(models, nil)
	if line != "模型: m1, m2, m3 … 共 5 个模型" {
		t.Fatalf("long catalog was not cut: %q", line)
	}
	if tip != "m1\nm2\nm3\nm4\nm5" {
		t.Fatalf("tooltip is not one model per line: %q", tip)
	}
	if line, tip := agentModelsLine(nil, nil); line != "" || tip != "" {
		t.Fatalf("empty catalog: %q / %q", line, tip)
	}
}

func TestSettingsAgentDefaultsAndSkillsRender(t *testing.T) {
	fs := newFakeSource(t)
	_ = fs.SetAgentDefaults("mac", "codex", source.AgentDefaults{Model: "gpt-6.1-sol", Effort: "high"})
	app := New(fs)
	app.settings = &settingsState{
		machines: []model.Machine{{Name: "mac", Local: true}, {Name: "cloud"}},
		agents: map[string][]source.EngineInfo{
			"mac":   {{ID: "codex", Name: "Codex", Installed: true, Models: []string{"gpt-6.1-sol"}, Efforts: []string{"low", "high"}, Skills: []store.Skill{{Name: "review", Description: "审查代码并验证行为", Path: "/Users/example/.agents/skills/review/SKILL.md", Body: "---\nname: review\n---\n检查改动，验证测试，并说明发现的问题。"}}}},
			"cloud": {{ID: "claude", Name: "Claude Code", Installed: true, Skills: []store.Skill{{Name: "review", Description: "审查代码", Path: "/home/example/.claude/skills/review/SKILL.md", Body: "检查服务端代码和测试。"}}}},
		},
		skillOpen: map[string]bool{"review": true},
	}
	for _, tab := range []int{0, 3, 4} {
		app.settings.tab = tab
		for _, width := range []int{760, 1120} {
			img := ui.Render(app.View, width, 760, 1)
			if img == nil {
				t.Fatalf("tab %d width %d: empty render", tab, width)
			}
			if out := os.Getenv("ONEAGENT_RENDER_DIR"); out != "" {
				f, err := os.Create(filepath.Join(out, "settings-"+strconv.Itoa(tab)+"-"+strconv.Itoa(width)+".png"))
				if err != nil {
					t.Fatal(err)
				}
				err = png.Encode(f, img)
				_ = f.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}
