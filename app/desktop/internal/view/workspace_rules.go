package view

import (
	"context"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/egoist/mygo/ui"
)

type workspaceRulesSource interface {
	WorkspaceRules(context.Context, daemonapi.WorkspaceRulesAction) (handoff.WorkspaceRulesVersion, error)
}

type workspaceRulesEditor struct {
	group  string
	name   string
	cli    string
	text   string
	rules  handoff.WorkspaceRulesVersion
	busy   bool
	loaded bool
	saved  bool
	err    string
}

func (a *App) openWorkspaceRules(group string) {
	s := a.settings
	if s == nil {
		return
	}
	name := group
	if g := a.workspaceGroup(group); g != nil && g.Name != "" {
		name = g.Name
	}
	editor := &workspaceRulesEditor{group: group, name: name}
	s.rules, s.rulesOpen = editor, true
	a.loadWorkspaceRules(editor, nil)
}

func (a *App) loadWorkspaceRules(editor *workspaceRulesEditor, save *handoff.WorkspaceRulesVersion) {
	src, ok := a.src.(workspaceRulesSource)
	if !ok {
		editor.err = "当前连接不支持工作区规则"
		return
	}
	editor.busy, editor.err = true, ""
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		rules, err := src.WorkspaceRules(ctx, daemonapi.WorkspaceRulesAction{ID: editor.group, Save: save})
		a.onMain(func() {
			editor.busy = false
			if err != nil {
				editor.err = err.Error()
			} else {
				editor.rules, editor.loaded = rules, true
				editor.saved = save != nil
				editor.show()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (editor *workspaceRulesEditor) show() {
	editor.text = editor.rules.Shared
	if editor.cli != "" {
		editor.text = editor.rules.CLI[editor.cli]
	}
}

func (editor *workspaceRulesEditor) update() {
	if editor.cli == "" {
		editor.rules.Shared = editor.text
		return
	}
	if editor.text == "" {
		delete(editor.rules.CLI, editor.cli)
		return
	}
	if editor.rules.CLI == nil {
		editor.rules.CLI = map[string]string{}
	}
	editor.rules.CLI[editor.cli] = editor.text
}

// workspaceRulesDialog edits one server workspace's AGENTS.md rules. The rules
// belong to the server workspace, not to this machine's registry, so they live
// in their own dialog instead of unfolding under a row.
func (a *App) workspaceRulesDialog(c *ui.Context) {
	s := a.settings
	if s == nil {
		return
	}
	if !s.rulesOpen {
		s.rules = nil
		return
	}
	if s.rules == nil {
		return
	}
	t := c.Theme()
	editor := s.rules
	ui.Modal(c, &s.rulesOpen, func() {
		ui.Text(c, "共享规则").FontSize(15).FontWeight(600)
		ui.Text(c, editor.name+"：这些规则会随会话发给每台机器上的 Agent。").
			FontSize(10.5).TextColor(t.TextMuted).Width(520)
		if editor.err != "" {
			ui.Text(c, editor.err).FontSize(11.5).TextColor(t.Danger).Width(520).
				MaxLines(2).Tooltip(editor.err)
		}
		if editor.busy {
			ui.Text(c, "正在同步工作区规则…").FontSize(11).TextColor(t.TextMuted)
		}
		if !editor.loaded {
			if !editor.busy {
				ui.Row(c).Width(520).Children(func() {
					if ui.Button(c, "重试").Clicked() {
						a.loadWorkspaceRules(editor, nil)
					}
				})
			}
		} else {
			options := []pickOption{{label: "共享 AGENTS.md", checked: editor.cli == ""}}
			label := "共享 AGENTS.md"
			for _, id := range engine.IDs() {
				name := engineLabel(id) + " 补充规则"
				options = append(options, pickOption{label: name, value: id, checked: editor.cli == id})
				if editor.cli == id {
					label = name
				}
			}
			ui.Row(c).Width(520).Gap(8).AlignItems(ui.Center).Children(func() {
				a.pickChip(c, "workspace-rules-scope", label, "选择共享规则或 CLI 补充规则", pickSpec{min: 160, sections: []pickSection{{options: options}}}, func(id string) {
					editor.update()
					editor.cli = id
					editor.show()
					editor.saved = false
				})
				ui.Spacer(c)
				if editor.saved && !editor.busy {
					ui.Text(c, "已保存").FontSize(10.5).TextColor(t.TextMuted)
				}
			})
			ui.TextArea(c, &editor.text).Width(520).Height(240).Placeholder(label).FontSize(12).
				Disabled(editor.busy)
		}
		ui.Row(c).Width(520).Justify(ui.End).Gap(8).Children(func() {
			if ui.Button(c, "关闭").Clicked() {
				s.rulesOpen = false
			}
			if editor.loaded && ui.PrimaryButton(c, "保存").Disabled(editor.busy).Clicked() {
				editor.update()
				editor.saved = false
				a.loadWorkspaceRules(editor, &editor.rules)
			}
		})
	})
}
