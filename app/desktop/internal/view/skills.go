package view

import (
	"fmt"
	"sort"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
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

// skillPaths returns the distinct source files in place order.
func skillPaths(apps []skillApplication) []string {
	seen := map[string]bool{}
	var out []string
	for _, app := range apps {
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

// Only hide a Skill header with recognizable metadata. Paired horizontal
// rules are valid Markdown, and leading indentation can be a code block.
func skillText(body string) string {
	text := strings.Trim(body, "\r\n")
	first, rest, _ := strings.Cut(text, "\n")
	if strings.TrimRight(first, " \t\r") == "---" {
		metadata := false
		for rest != "" {
			var line string
			line, rest, _ = strings.Cut(rest, "\n")
			if strings.TrimRight(line, " \t\r") == "---" {
				if metadata && strings.TrimSpace(rest) != "" {
					text = strings.Trim(rest, "\r\n")
				}
				break
			}
			if strings.HasPrefix(line, "name:") || strings.HasPrefix(line, "description:") {
				metadata = true
			}
		}
	}
	if strings.HasPrefix(text, "    ") || strings.HasPrefix(text, "\t") {
		return text
	}
	return strings.TrimSpace(text)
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
			a.settingsSkillRow(c, g, query)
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

func (a *App) settingsSkillRow(c *ui.Context, g skillGroup, query string) {
	t := c.Theme()
	places := g.places()
	row := ui.ButtonBase(c).Row().FillWidth().Label(g.Name).AlignItems(ui.Center).Padding(15, 8).Gap(12).Radius(9)
	if row.Hovered() {
		row.Background(tint(t.Text, .04))
	}
	row.Children(func() {
		ui.Icon(c, boltOutlineMark).Size(16, 16).TextColor(a.colors(c).action)
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(5).Children(func() {
			ui.Text(c, g.Name).FontSize(14).FontWeight(600).SingleLine().Tooltip(g.Name)
			if g.Description != "" {
				ui.Text(c, g.Description).FontSize(12).TextColor(t.TextMuted).SingleLine().Tooltip(g.Description)
			}
		})
		ui.Row(c).Gap(6).MaxWidth(150).AlignItems(ui.Center).Tooltip(skillPlaces(places)).Children(func() {
			for _, place := range places[:min(3, len(places))] {
				engineAvatar(c, place.Agent, 15)
			}
			if len(places) == 1 {
				ui.Text(c, places[0].Machine).FontSize(11.5).SingleLine().Shrink(1).MinWidth(0).TextColor(t.TextMuted)
			} else if len(places) > 3 {
				ui.Text(c, fmt.Sprintf("+%d", len(places)-3)).FontSize(11.5).TextColor(t.TextMuted)
			}
		})
		ui.Icon(c, chevronRightMark).Size(10, 10).TextColor(t.TextMuted)
	})
	if row.Clicked() {
		d := &skillDialog{name: g.Name, versions: g.versions()}
		// Show the matching source first without changing version order.
		for i, v := range d.versions {
			source := skillGroup{Name: g.Name, Applications: v.Apps}
			if source.matches(query) {
				d.index = i
				break
			}
		}
		a.settings.skillDetail = d
	}
}

// Keep the source and Markdown together even if agent discovery refreshes
// the list while a document is open.
type skillDialog struct {
	name     string
	versions []skillVersion
	index    int
	renderer markdown.Options
}

func (a *App) showSkill(c *ui.Context, s *settingsState) {
	d, t := s.skillDetail, c.Theme()
	width, height := c.Size()
	open := true
	index := d.index
	ui.DialogBase(c, &open, func(back, panel ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, .4))
		panel.Column().Label(d.name).Width(min(760, width-40)).Height(min(680, height-56)).
			Radius(16).Background(t.Background).Border(1, t.Border).Clip().Children(func() {
			v := d.versions[index]
			places := skillPlaces(v.Apps)
			ui.Row(c).FillWidth().AlignItems(ui.Center).Padding(16, 18, 16, 24).Gap(10).Children(func() {
				ui.Icon(c, boltOutlineMark).Size(20, 20).TextColor(a.colors(c).action)
				ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
					ui.Text(c, d.name).FontSize(17).FontWeight(650).SingleLine().Tooltip(d.name)
					ui.Text(c, places).FontSize(11.5).TextColor(t.TextMuted).SingleLine().Tooltip(places)
				})
				if len(d.versions) > 1 {
					ui.Row(c).AlignItems(ui.Center).Gap(3).Children(func() {
						if iconAction(c, chevronLeftMark, "上一版本", "上一版本").Disabled(d.index == 0).Clicked() {
							d.index--
						}
						ui.Text(c, fmt.Sprintf("版本 %d / %d", index+1, len(d.versions))).FontSize(12).TextColor(t.TextMuted)
						if iconAction(c, chevronRightMark, "下一版本", "下一版本").Disabled(d.index == len(d.versions)-1).Clicked() {
							d.index++
						}
					})
				}
				if v.Body != "" {
					a.copyIcon(c, v.Body, "复制 Markdown 源文")
				}
				if iconAction(c, xMark, "关闭 Skill 详情", "关闭（Esc）").Clicked() {
					open = false
				}
			})
			ui.Divider(c)
			c.Key(index)
			ui.Scroll(c).FillWidth().Grow(1).MinHeight(0).Children(func() {
				ui.Column(c).FillWidth().Padding(22, 28, 32, 28).Gap(16).Children(func() {
					for _, app := range v.Apps {
						if desc := strings.TrimSpace(app.Skill.Description); desc != "" {
							ui.Text(c, desc).FillWidth().FontSize(13).TextColor(t.TextMuted).Selectable()
							break
						}
					}
					if text := skillText(v.Body); text != "" {
						// Skill sources may be remote. Do not use the active chat's
						// local file resolver or load images on opening the dialog.
						d.renderer.Theme = a.md.Theme
						d.renderer.ShareSelection = true
						markdown.View(c, text, &d.renderer).FillWidth()
					} else {
						ui.Text(c, "此版本没有提供正文。").TextColor(t.TextMuted).FontSize(13)
					}
				})
			})
			if paths := skillPaths(v.Apps); len(paths) > 0 {
				all := strings.Join(paths, "\n")
				path := shortPath(paths[0])
				if len(paths) > 1 {
					path += fmt.Sprintf("  +%d", len(paths)-1)
				}
				ui.Divider(c)
				ui.Row(c).FillWidth().Padding(7, 18, 7, 24).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Icon(c, fileMark).Size(13, 13).TextColor(t.TextMuted)
					ui.Text(c, path).FontSize(11.5).TextColor(t.TextMuted).Grow(1).MinWidth(0).SingleLine().TruncateMiddle().Tooltip(all)
					a.copyIcon(c, all, "复制文件路径")
				})
			}
		})
	})
	if !open {
		s.skillDetail = nil
	}
}
