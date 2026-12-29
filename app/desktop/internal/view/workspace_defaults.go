package view

import (
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/egoist/mygo/ui"
)

type workspacePrefs interface {
	WorkspaceDefaults(string) source.WorkspaceDefaults
	SetWorkspaceDefaults(string, source.WorkspaceDefaults) error
}

type workspacePresetEditor struct {
	board  *agentBoard
	id     string
	draft  source.WorkspaceDefaults
	err    string
	reveal bool
}

func (a *App) workspaceDefaults(id string) source.WorkspaceDefaults {
	if prefs, ok := a.src.(workspacePrefs); ok && id != "" {
		return prefs.WorkspaceDefaults(id)
	}
	return source.WorkspaceDefaults{}
}

// Only enter a preset once per destination. Redraws and asynchronous catalog
// refreshes must not overwrite choices made in the composer.
func (a *App) syncWorkspaceDefaults(nc *newChatState) {
	if nc.preserveSettings || nc.sameDir || nc.forkKey != "" || nc.forkFrom != "" {
		nc.presetID = ""
		return
	}
	id := ""
	if nc.Machine == "" && nc.Workspace != "" && nc.Workspace != noWorkspace && !nc.workspaceAuto && nc.taskSource.Key == "" {
		for _, w := range a.workspaces {
			if w.Name == nc.Workspace {
				id = w.ID
				break
			}
		}
	}
	if nc.presetID == id {
		return
	}
	if nc.presetID != "" {
		old := nc.beforePreset
		nc.Engine, nc.Model, nc.Effort = old.Engine, old.Model, old.Effort
		nc.ServiceTier, nc.defaultsEngine = nc.beforeTier, nc.beforeDefaults
		nc.presetID = ""
	}
	p := a.workspaceDefaults(id)
	if p.Engine == "" {
		return
	}
	nc.presetID = id
	nc.beforePreset = source.WorkspaceDefaults{Engine: nc.Engine, Model: nc.Model, Effort: nc.Effort}
	nc.beforeTier, nc.beforeDefaults = nc.ServiceTier, nc.defaultsEngine
	nc.Engine, nc.Model, nc.Effort = p.Engine, p.Model, p.Effort
	nc.ServiceTier = a.src.AgentDefaults("", p.Engine).ServiceTier
	nc.defaultsEngine = p.Engine
}

func (a *App) editWorkspaceDefaults(w source.Workspace) {
	if a.settings == nil || w.ID == "" || a.savingWorkspaceDefaults {
		return
	}
	a.pickOpen = ""
	a.settings.preset = &workspacePresetEditor{id: w.ID, draft: a.workspaceDefaults(w.ID), reveal: true}
	a.loadEngines()
}

func (a *App) closeWorkspaceEditor() {
	s := a.settings
	b := s.preset.board
	s.preset = nil
	if b != nil && s.tab == 1 && a.newChat == nil && a.board == nil {
		a.settings = nil
		a.board = b
	}
	a.invalidate()
}

func (a *App) saveWorkspaceDefaults() {
	s := a.settings
	prefs, ok := a.src.(workspacePrefs)
	if !ok || s == nil || s.preset == nil || a.savingWorkspaceDefaults {
		return
	}
	e := s.preset
	next := e.draft
	a.savingWorkspaceDefaults = true
	e.err = ""
	a.background(func() {
		err := prefs.SetWorkspaceDefaults(e.id, next)
		a.onMain(func() {
			a.savingWorkspaceDefaults = false
			if a.settings == s && s.preset == e {
				if err != nil {
					e.err = "保存失败，请重试"
				} else {
					a.closeWorkspaceEditor()
				}
			}
			a.sidebarResult("保存工作空间偏好", err)
			a.invalidate()
		})
	})
}

func (a *App) workspaceDefaultsEditor(c *ui.Context, w source.Workspace) {
	s := a.settings
	e := s.preset
	d := &e.draft
	t := c.Theme()
	ink := a.colors(c).action
	c.Key("defaults/" + w.ID)
	panel := ui.Column(c).FillWidth().Radius(12).Padding(15, 17).Gap(10).Border(1, tint(ink, .30)).Background(tint(ink, .035))
	if e.reveal {
		panel.ScrollIntoView()
		e.reveal = false
	}
	panel.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(7).Children(func() {
			ui.Icon(c, gearMark).Size(15, 15).TextColor(ink)
			ui.Text(c, w.Name+" · 新对话默认值").FontSize(14).FontWeight(630).SingleLine().Grow(1).Shrink(1).MinWidth(0)
			ui.Text(c, "仅本机").FontSize(11).TextColor(ink)
		})
		ui.Text(c, "从这个工作空间新建对话时使用。已有对话、分支和远端环境保持原设置。").FontSize(11.5).TextColor(t.TextMuted)
		if a.savingWorkspaceDefaults {
			ui.Text(c, "正在保存…").FontSize(12)
			return
		}
		info, available := a.newChatEngineInfo(&newChatState{}, d.Engine)
		valid := d.Engine == "" || available && (d.Model == "" || contains(info.Models, d.Model)) && (d.Effort == "" || contains(info.Efforts, d.Effort))
		ui.Row(c).FillWidth().Wrap().Gap(16).AlignItems(ui.Start).Children(func() {
			ui.Column(c).Gap(6).Children(func() {
				ui.Text(c, "默认 Agent").FontSize(12).FontWeight(550)
				label := "跟随通用设置"
				if d.Engine != "" {
					label = engineLabel(d.Engine)
				}
				spec := composerCLISpec(a.engines, a.enginesLoaded, d.Engine)
				spec.sections[0].options = append([]pickOption{{label: "跟随通用设置", checked: d.Engine == ""}}, spec.sections[0].options...)
				a.pickChip(c, "ws-agent", label, "选择默认 Agent", spec, func(v string) {
					if d.Engine != v {
						*d = source.WorkspaceDefaults{Engine: v}
					}
				})
			})
			if available && info.ID == d.Engine && d.Engine != "" {
				ui.Column(c).Gap(6).Children(func() {
					ui.Text(c, "模型").FontSize(12).FontWeight(550)
					a.startModelChip(c, "ws-model", info, &d.Model, true)
				})
				if len(info.Efforts) > 0 {
					ui.Column(c).Gap(6).Children(func() {
						ui.Text(c, "思考强度").FontSize(12).FontWeight(550)
						a.startEffortChip(c, "ws-effort", info.Efforts, &d.Effort, true)
					})
				}
			}
		})
		if e.err != "" {
			ui.Text(c, e.err).FontSize(12).TextColor(t.Danger)
		} else if !valid {
			ui.Text(c, "本机无法使用已选的 Agent、模型或思考强度，请重新选择。").FontSize(12).TextColor(t.Warning)
		}
		ui.Divider(c)
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			if ui.Button(c, "恢复通用设置").FontSize(12).Disabled(d.Engine == "").Clicked() {
				*d = source.WorkspaceDefaults{}
			}
			ui.Spacer(c)
			if ui.Button(c, "取消").FontSize(12).Clicked() {
				a.closeWorkspaceEditor()
			}
			if ui.PrimaryButton(c, "保存偏好").FontSize(12).Disabled(!valid).Clicked() {
				a.saveWorkspaceDefaults()
			}
		})
	})
}
