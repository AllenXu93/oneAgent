package view

import (
	"fmt"
	"sort"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

func (a *App) settingsAgentDefaults(c *ui.Context, machine string, e source.EngineInfo) {
	d := a.src.AgentDefaults(machine, e.ID)
	save := func(next source.AgentDefaults) {
		a.settings.defaultsErr = ""
		if err := a.src.SetAgentDefaults(machine, e.ID, next); err != nil {
			a.settings.defaultsErr = "保存默认配置失败: " + err.Error()
		}
	}
	// Defaults belong to the same call, so they share a wrapping row.
	ui.Row(c).Gap(16).Wrap().AlignItems(ui.Center).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "默认模型").FontSize(11)
			label := d.Model
			if label == "" {
				label = "CLI 默认"
			}
			opts := []pickOption{{label: "CLI 默认", value: "", note: e.DefaultModel, checked: d.Model == ""}}
			for _, m := range e.Models {
				opts = append(opts, pickOption{label: m, value: m, checked: d.Model == m})
			}
			a.pickChip(c, "default-model/"+machine+"/"+e.ID, label, "默认模型", pickSpec{
				search: true, placeholder: "搜索模型", min: 180, max: 320, sections: []pickSection{{options: opts}},
			}, func(v string) { next := a.src.AgentDefaults(machine, e.ID); next.Model = v; save(next) })
		})
		if len(e.Efforts) > 0 {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "默认思考强度").FontSize(11)
				label := effortLabel(d.Effort)
				if d.Effort == "" {
					label = "CLI 默认"
				}
				opts := []pickOption{{label: "CLI 默认", value: "", checked: d.Effort == ""}}
				for _, effort := range e.Efforts {
					opts = append(opts, pickOption{label: effortLabel(effort), value: effort, checked: d.Effort == effort})
				}
				a.pickChip(c, "default-effort/"+machine+"/"+e.ID, label, "默认思考强度", pickSpec{
					min: 100, max: 200, sections: []pickSection{{options: opts}},
				}, func(v string) { next := a.src.AgentDefaults(machine, e.ID); next.Effort = v; save(next) })
			})
		}
		if hasFastSpeed(e, d.Model) {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "默认速度").FontSize(11)
				active := codexSpeed(e, d.Model, d.ServiceTier)
				opts := []pickOption{
					{label: "跟随 CLI", value: "", note: "使用本机配置", checked: active == ""},
					{label: "标准", value: engine.CodexStandard, note: "default", checked: active == engine.CodexStandard},
					{label: "Fast", value: engine.CodexFast, note: "priority", checked: active == engine.CodexFast},
				}
				a.pickChip(c, "default-speed/"+machine+"/"+e.ID, speedLabel(active), "Codex 默认速度", pickSpec{
					min: 140, max: 220, sections: []pickSection{{options: opts}},
				}, func(v string) { next := a.src.AgentDefaults(machine, e.ID); next.ServiceTier = v; save(next) })
			})
		}
	})
}

type skillApplication struct {
	Machine, Agent, AgentName string
	Skill                     store.Skill
}

type skillGroup struct {
	Name         string
	Description  string
	Applications []skillApplication
}

// places folds the copies one skill has into one entry per machine and agent.
// The same agent can report the same name from two directories; the window
// names where the skill lives, not every file it found.
func (g skillGroup) places() []skillApplication {
	seen := map[string]bool{}
	out := make([]skillApplication, 0, len(g.Applications))
	for _, app := range g.Applications {
		key := app.Machine + "\x00" + app.Agent
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, app)
	}
	return out
}

// paths are the distinct files the skill was read from, in place order.
func (g skillGroup) paths() []string {
	seen := map[string]bool{}
	var out []string
	for _, app := range g.Applications {
		if app.Skill.Path == "" || seen[app.Skill.Path] {
			continue
		}
		seen[app.Skill.Path] = true
		out = append(out, app.Skill.Path)
	}
	return out
}

// skillVersion is one copy of a skill's text. Copies that differ are shown
// apart, since the same name can mean a different prompt on another machine.
type skillVersion struct {
	Body string
	Apps []skillApplication
}

func (g skillGroup) versions() []skillVersion {
	var out []skillVersion
	index := map[string]int{}
	for _, app := range g.Applications {
		if i, ok := index[app.Skill.Body]; ok {
			out[i].Apps = append(out[i].Apps, app)
			continue
		}
		index[app.Skill.Body] = len(out)
		out = append(out, skillVersion{Body: app.Skill.Body, Apps: []skillApplication{app}})
	}
	return out
}

func (g skillGroup) matches(query string) bool {
	if query == "" {
		return true
	}
	text := g.Name + " " + g.Description
	for _, app := range g.Applications {
		text += " " + app.Machine + " " + app.Agent + " " + app.AgentName + " " + app.Skill.Description + " " + app.Skill.Path
	}
	return strings.Contains(strings.ToLower(text), query)
}

// groupSkills uses the skill's name as identity, retaining every reported copy.
func groupSkills(agents map[string][]source.EngineInfo) []skillGroup {
	groups := map[string]*skillGroup{}
	for machine, list := range agents {
		for _, agent := range list {
			for _, skill := range agent.Skills {
				g := groups[skill.Name]
				if g == nil {
					g = &skillGroup{Name: skill.Name}
					groups[skill.Name] = g
				}
				g.Applications = append(g.Applications, skillApplication{
					Machine: machine, Agent: agent.ID, AgentName: agent.Name, Skill: skill,
				})
			}
		}
	}
	out := make([]skillGroup, 0, len(groups))
	for _, g := range groups {
		sort.Slice(g.Applications, func(i, j int) bool {
			a, b := g.Applications[i], g.Applications[j]
			if a.Machine != b.Machine {
				return a.Machine < b.Machine
			}
			if a.Agent != b.Agent {
				return a.Agent < b.Agent
			}
			return a.Skill.Path < b.Skill.Path
		})
		for _, app := range g.Applications {
			if d := strings.TrimSpace(app.Skill.Description); d != "" {
				g.Description = d
				break
			}
		}
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func skillAgentName(app skillApplication) string {
	if app.AgentName != "" {
		return app.AgentName
	}
	return engineLabel(app.Agent)
}

func skillPlaces(apps []skillApplication) string {
	seen := map[string]bool{}
	var out []string
	for _, app := range apps {
		key := app.Machine + "\x00" + app.Agent
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, app.Machine+" · "+skillAgentName(app))
	}
	return strings.Join(out, "、")
}

// skillText drops the YAML front matter from the body, which the name and
// description already show, when there is anything left after it.
func skillText(body string) string {
	text := strings.TrimSpace(body)
	if !strings.HasPrefix(text, "---") {
		return text
	}
	if i := strings.Index(text[3:], "\n---"); i >= 0 {
		if rest := strings.TrimSpace(text[3+i+4:]); rest != "" {
			return rest
		}
	}
	return text
}

func (a *App) settingsSkills(c *ui.Context) {
	s, t := a.settings, c.Theme()
	// The magnifier sits inside the field, as the picker's search does.
	var input ui.Element
	row := ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).
		Padding(8, 11).Radius(9).Border(1, t.Border).Background(t.Background)
	row.Children(func() {
		ui.Icon(c, searchMark).Size(10, 10).TextColor(t.TextMuted)
		input = ui.TextInput(c, &s.skillQuery).Grow(1).MinWidth(0).
			Padding(0, 0).Border(0, t.Background).Background(t.Background).
			Placeholder("搜索 Skill、机器或 Agent")
	})
	if row.Clicked() {
		input.Focus()
	}
	for _, m := range s.machines {
		if err := s.agentErrs[m.Name]; err != "" {
			ui.Text(c, m.Name+" · 读取失败: "+err).FontSize(10.5).TextColor(t.Danger).
				SingleLine().Tooltip(err)
		}
	}

	query := strings.ToLower(strings.TrimSpace(s.skillQuery))
	groups := groupSkills(s.agents)
	shown := 0
	ui.Column(c).FillWidth().Children(func() {
		for _, g := range groups {
			if !g.matches(query) {
				continue
			}
			if shown > 0 {
				ui.Divider(c)
			}
			shown++
			a.settingsSkillCard(c, g)
		}
	})
	if !s.loading {
		switch {
		case len(groups) == 0:
			ui.Text(c, "还没有 Skill。Agent 上报后会出现在这里。").FontSize(11.5).TextColor(t.TextMuted)
		case shown == 0:
			ui.Text(c, "没有匹配的 Skill。").FontSize(11.5).TextColor(t.TextMuted)
		}
	}
}

// settingsSkillCard is one skill and where it lives. The header opens it;
// the chips name the agents, and the opened part shows the files and text.
func (a *App) settingsSkillCard(c *ui.Context, g skillGroup) {
	s, t := a.settings, c.Theme()
	open := s.skillOpen[g.Name]
	ui.Column(c).FillWidth().Clip().Children(func() {
		head := ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Padding(13, 6).Radius(8).Role(ui.RoleButton).Expanded(open).Label(g.Name)
		if head.Hovered() {
			head.Background(tint(t.Text, 0.035))
		}
		head.Children(func() {
			ui.Icon(c, boltOutlineMark).Size(16, 16).TextColor(a.colors(c).action)
			ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(4).Children(func() {
				ui.Text(c, g.Name).FontSize(13.5).FontWeight(600).SingleLine()
				if g.Description != "" {
					ui.Text(c, g.Description).FontSize(12).TextColor(t.TextMuted).
						SingleLine().Tooltip(g.Description)
				}
			})
			ui.Text(c, fmt.Sprintf("%d 个 Agent", len(g.places()))).FontSize(10.5).TextColor(t.TextMuted)
			arrow := chevronRightMark
			if open {
				arrow = chevronDownMark
			}
			ui.Icon(c, arrow).Size(9, 9).TextColor(t.TextMuted)
		})
		if head.Clicked() {
			if s.skillOpen == nil {
				s.skillOpen = map[string]bool{}
			}
			s.skillOpen[g.Name] = !open
		}

		ui.Row(c).Wrap().Gap(6).AlignItems(ui.Center).Padding(0, 6, 12, 34).Children(func() {
			for _, app := range g.places() {
				chip := ui.Row(c).Gap(5).AlignItems(ui.Center).
					Padding(2, 6).Radius(5).Border(1, t.Border)
				chip.Children(func() {
					engineAvatar(c, app.Agent, 11)
					ui.Text(c, app.Machine+" · "+skillAgentName(app)).FontSize(11).TextColor(t.TextMuted)
				})
			}
		})

		if !open {
			return
		}
		ui.Divider(c)
		ui.Column(c).Padding(12).Gap(8).Children(func() {
			for _, path := range g.paths() {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Icon(c, fileMark).Size(11, 11).TextColor(t.TextMuted)
					ui.Text(c, shortPath(path)).FontSize(10.5).TextColor(t.TextMuted).
						SingleLine().Tooltip(path)
				})
			}
			versions := g.versions()
			for i, v := range versions {
				text := skillText(v.Body)
				if text == "" {
					continue
				}
				if len(versions) > 1 {
					ui.Text(c, fmt.Sprintf("版本 %d · %s", i+1, skillPlaces(v.Apps))).
						FontSize(10.5).FontWeight(600).TextColor(t.TextMuted)
				}
				ui.Text(c, text).FontSize(11).Selectable().FillWidth()
			}
		})
	})
}
