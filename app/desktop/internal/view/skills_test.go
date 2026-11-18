package view

import (
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/store"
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
	if len(g.paths()) != 3 {
		t.Fatalf("paths = %v", g.paths())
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
	if got := skillText("  plain  "); got != "plain" {
		t.Fatalf("plain text = %q", got)
	}
}
