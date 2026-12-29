package view

import (
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

func TestGroupSkillsNamesPlacesAndVersions(t *testing.T) {
	agents := map[string][]source.EngineInfo{
		"mac": {{ID: "claude", Name: "Claude Code", Skills: []store.Skill{{
			Name: "review", Description: "审查代码", Path: "/mac/review/SKILL.md", Body: "same",
		}}}},
		"cloud": {{ID: "claude", Name: "Claude Code", Skills: []store.Skill{
			{Name: "review", Path: "/cloud/review/SKILL.md", Body: "same"},
			// The same agent can report the same name from a second directory.
			{Name: "review", Path: "/cloud/other/SKILL.md", Body: "other"},
		}}},
	}
	groups := groupSkills(agents)
	if len(groups) != 1 || groups[0].Name != "review" {
		t.Fatalf("groups = %+v", groups)
	}
	g := groups[0]
	if g.Description != "审查代码" {
		t.Fatalf("description = %q", g.Description)
	}
	places := g.places()
	if len(places) != 2 || places[0].Machine != "cloud" || places[1].Machine != "mac" {
		t.Fatalf("places = %+v", places)
	}
	if len(skillPaths(g.Applications)) != 3 {
		t.Fatalf("paths = %v", skillPaths(g.Applications))
	}
	versions := g.versions()
	if len(versions) != 2 || versions[0].Body != "other" || len(versions[1].Apps) != 2 {
		t.Fatalf("versions = %+v", versions)
	}
	if got := skillPlaces(versions[1].Apps); got != "cloud · Claude Code、mac · Claude Code" {
		t.Fatalf("version places = %q", got)
	}
}

func TestSkillTextDropsFrontMatter(t *testing.T) {
	body := "---\nname: review\ndescription: 审查\n---\n正文\n"
	if got := skillText(body); got != "正文" {
		t.Fatalf("text = %q", got)
	}
	if got := skillText("---\nname: only\n---\n"); got != "---\nname: only\n---" {
		t.Fatalf("text without a body = %q", got)
	}
	if got := skillText("---\r\nname: review\r\n---\r\n# 标题"); got != "# 标题" {
		t.Fatalf("CRLF front matter: %q", got)
	}
	if got := skillText("----\n保留分隔线\n---\n正文"); got != "----\n保留分隔线\n---\n正文" {
		t.Fatalf("mistook a thematic break for front matter: %q", got)
	}
	if got := skillText("  plain  "); got != "plain" {
		t.Fatalf("plain text = %q", got)
	}
}

func TestSkillMarkdownPreservesBody(t *testing.T) {
	const rules = "---\n## 重要提示\n\n先备份文件。\n---\n正文"
	if got := skillText(rules); got != rules {
		t.Errorf("content between thematic breaks lost: %q", got)
	}
	const code = "    echo hello\n    echo world"
	if got := skillText("---\nname: demo\n---\n\n" + code); got != code {
		t.Errorf("indented code changed: %q", got)
	}
}

func TestSkillDialog(t *testing.T) {
	app := New(newFakeSource(t))
	const body = "---\nname: code-review\n---\n## 审查流程\n\n1. 阅读 `git diff`，确认改动的范围和目的。\n2. 检查**边界条件**和错误处理，优先验证用户能触发的问题。\n3. 运行相关测试，记录未覆盖的场景。\n\n### 验证命令\n\n```sh\ngit diff --check\ngo test ./...\n```\n\n### 输出格式\n\n- 按影响程度排序，标注文件和行号。\n- 给出复现步骤和建议的修复方法。"
	app.settings = &settingsState{tab: 4, skillQuery: "review", agents: map[string][]source.EngineInfo{
		"macbook": {{ID: "codex", Name: "Codex", Skills: []store.Skill{
			{Name: "code-review", Description: "审查当前分支的改动，找出回归风险并给出可验证的修复建议。", Path: "/Projects/oneAgent/.agents/skills/code-review/SKILL.md", Body: body},
			{Name: "release-review", Description: "检查版本号和发布说明"},
			{Name: "deploy"},
		}}},
		"workstation": {{ID: "claude", Name: "Claude Code", Skills: []store.Skill{
			{Name: "code-review", Path: "/remote/review/SKILL.md", Body: "## 服务端检查\n\n验证并发请求。"},
		}}},
	}}
	tt := ui.NewTester(app.View, 1060, 788)
	tt.Frame()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("%v %q", err, tt.Texts())
		}
		tt.Frame()
	}
	shot := func(name string) {
		if out := os.Getenv("ONEAGENT_RENDER_DIR"); out != "" {
			f, err := os.Create(filepath.Join(out, "skill-"+name+".png"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err = png.Encode(f, tt.Image()); err != nil {
				t.Fatal(err)
			}
		}
	}
	shot("list")
	click("code-review")
	shot("dialog")
	if !tt.HasText("审查流程") || tt.HasText("## 审查流程") || tt.HasText("name: code-review") || tt.HasText("服务端检查") || !tt.HasText("复制 Markdown 源文") {
		t.Fatalf("expected rendered first version: %q", tt.Texts())
	}
	click("下一版本")
	if !tt.HasText("服务端检查") || !tt.HasText("/remote/review/SKILL.md") || tt.HasText("审查流程") || tt.HasText("/Projects/oneAgent/") {
		t.Fatalf("wrong source or body: %q", tt.Texts())
	}
	click("上一版本")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if app.settings.skillDetail != nil || app.settings.skillQuery != "review" || tt.HasText("审查流程") || tt.HasText("deploy") {
		t.Fatal("Escape should restore the filtered list")
	}
	click("release-review")
	if !tt.HasText("此版本没有提供正文。") || tt.HasText("下一版本") {
		t.Fatal("missing body or unexpected version switcher")
	}
	click("关闭 Skill 详情")
	if app.settings.skillDetail != nil {
		t.Fatal("close button did not dismiss dialog")
	}

	// Searching by machine must open that copy, not the first by name.
	app.settings.skillQuery = "WORKSTATION"
	tt.Frame()
	click("code-review")
	if !tt.HasText("服务端检查") || !tt.HasText("/remote/review/SKILL.md") {
		t.Fatal("search opened a different machine's version")
	}
	click("关闭 Skill 详情")

	app.theme = "enconvo-dark"
	app.settings.skillQuery = ""
	tt = ui.NewTester(app.View, 774, 598)
	tt.Frame()
	shot("list-dark")
	click("code-review")
	shot("dialog-dark")
	tt.ClickAt(6, 6)
	tt.Frame()
	if app.settings.skillDetail != nil || !tt.HasText("deploy") {
		t.Fatal("clicking the backdrop should restore the list")
	}

	app.settings.agents["macbook"][0].Skills[0].Body = body + strings.Repeat("\n\n补充说明。", 60)
	tt.Frame()
	before, _ := tt.Find("release-review")
	click("code-review")
	title, ok := tt.Find("审查流程")
	if !ok {
		t.Fatal("missing heading")
	}
	tt.Scroll(320, 285, 0, 85)
	tt.Frame()
	if moved, ok := tt.Find("审查流程"); !ok || moved.Y >= title.Y {
		t.Fatalf("body did not scroll: %v -> %v", title, moved)
	}
	click("关闭 Skill 详情")
	if after, ok := tt.Find("release-review"); !ok || after.Y != before.Y {
		t.Fatal("scrolling the dialog moved the list")
	}
}
