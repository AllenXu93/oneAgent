package view

import (
	"context"

	"github.com/AllenXu93/oneAgent/daemonapi"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/handoff"
	"github.com/egoist/mygo/ui"
)

type workspaceRulesSource interface {
	WorkspaceRules(context.Context, daemonapi.WorkspaceRulesAction) (handoff.WorkspaceRulesVersion, error)
}

type workspaceRulesEditor struct {
	group  string
	cli    string
	text   string
	rules  handoff.WorkspaceRulesVersion
	busy   bool
	loaded bool
	err    string
}

func (a *App) openWorkspaceRules(group string) {
	if a.settings.rules != nil && a.settings.rules.group == group {
		a.settings.rules = nil
		return
	}
	editor := &workspaceRulesEditor{group: group}
	a.settings.rules = editor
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

func (a *App) settingsWorkspaceRules(c *ui.Context, editor *workspaceRulesEditor) {
	if editor.err != "" {
		ui.Text(c, editor.err).FontSize(11).TextColor(c.Theme().Danger)
	}
	if editor.busy {
		ui.Text(c, "正在同步工作区规则…").FontSize(11)
		return
	}
	if !editor.loaded {
		if ui.Button(c, "重试").Clicked() {
			a.loadWorkspaceRules(editor, nil)
		}
		return
	}
	options := []pickOption{{label: "共享 AGENTS.md", checked: editor.cli == ""}}
	label := "共享 AGENTS.md"
	for _, id := range engine.IDs() {
		name := engineLabel(id) + " 补充规则"
		options = append(options, pickOption{label: name, value: id, checked: editor.cli == id})
		if editor.cli == id {
			label = name
		}
	}
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		a.pickChip(c, "workspace-rules-scope", label, "选择共享规则或 CLI 补充规则", pickSpec{min: 160, sections: []pickSection{{options: options}}}, func(id string) {
			editor.update()
			editor.cli = id
			editor.show()
		})
		ui.Spacer(c)
		if ui.PrimaryButton(c, "保存").Clicked() {
			editor.update()
			a.loadWorkspaceRules(editor, &editor.rules)
		}
	})
	ui.TextArea(c, &editor.text).FillWidth().Height(188).Placeholder(label).FontSize(12)
}
