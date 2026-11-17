package view

import (
	"fmt"
	"sort"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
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
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, "默认模型").FontSize(11).Width(90)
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
			ui.Text(c, "默认思考强度").FontSize(11).Width(90)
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
}

type skillApplication struct {
	Machine, Agent string
	Skill          store.Skill
}

type skillGroup struct {
	Name, Description string
	Applications      []skillApplication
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
				g.Applications = append(g.Applications, skillApplication{Machine: machine, Agent: agent.ID, Skill: skill})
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
			if app.Skill.Description != "" {
				g.Description = app.Skill.Description
				break
			}
		}
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (a *App) settingsSkills(c *ui.Context) {
	s, t := a.settings, c.Theme()
	ui.TextInput(c, &s.skillQuery).Placeholder("搜索 Skill、机器或 Agent").FillWidth()
	for _, m := range s.machines {
		if err := s.agentErrs[m.Name]; err != "" {
			ui.Text(c, m.Name+" · 读取失败: "+err).FontSize(11).TextColor(t.Danger)
		} else {
			for _, e := range s.agents[m.Name] {
				if e.Installed && e.Skills == nil {
					ui.Text(c, m.Name+" · "+e.Name+" 尚未上报 Skill").FontSize(11).TextColor(t.TextMuted)
				}
			}
		}
	}
	count := 0
	query := strings.ToLower(strings.TrimSpace(s.skillQuery))
	for _, g := range groupSkills(s.agents) {
		search := g.Name + " " + g.Description
		for _, app := range g.Applications {
			search += " " + app.Machine + " " + app.Agent + " " + app.Skill.Description
		}
		if query != "" && !strings.Contains(strings.ToLower(search), query) {
			continue
		}
		count++
		ui.Column(c).FillWidth().Gap(5).Padding(12).Radius(8).Background(tint(t.Text, 0.03)).Children(func() {
			ui.Text(c, g.Name).FontSize(13).FontWeight(600)
			if g.Description != "" {
				ui.Text(c, g.Description).FontSize(11).TextColor(t.TextMuted)
			}
			bodies := map[string]bool{}
			for _, app := range g.Applications {
				bodies[app.Skill.Body] = true
			}
			label := fmt.Sprintf("应用于 %d 个机器 / Agent 组合", len(g.Applications))
			if len(bodies) > 1 {
				label += fmt.Sprintf(" · %d 个内容版本", len(bodies))
			}
			ui.Text(c, label).FontSize(10.5).TextColor(t.TextMuted)
			for _, app := range g.Applications {
				ui.Text(c, app.Machine+" · "+app.Agent).FontSize(11).FontWeight(600)
				a.settingsSkillEntry(c, "all/"+app.Machine+"/"+app.Agent+"/"+g.Name, app.Skill)
			}
		})
	}
	if count == 0 && !s.loading {
		ui.Text(c, "没有匹配的 Skill。").FontSize(11).TextColor(t.TextMuted)
	}
}

func (a *App) settingsSkillEntry(c *ui.Context, key string, skill store.Skill) {
	s, t := a.settings, c.Theme()
	row := ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center)
	row.Children(func() {
		label := "展开"
		if s.skillOpen[key] {
			label = "收起"
		}
		if ui.Button(c, label).Clicked() {
			if s.skillOpen == nil {
				s.skillOpen = map[string]bool{}
			}
			s.skillOpen[key] = !s.skillOpen[key]
		}
		ui.Text(c, skill.Name).FontSize(11)
		ui.Text(c, shortPath(skill.Path)).FontSize(10).TextColor(t.TextMuted).SingleLine().Tooltip(skill.Path)
	})
	if s.skillOpen[key] {
		if skill.Description != "" {
			ui.Text(c, skill.Description).FontSize(11).TextColor(t.TextMuted)
		}
		ui.Text(c, skill.Body).FontSize(11).Selectable().FillWidth()
	}
}
