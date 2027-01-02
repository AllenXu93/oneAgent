package view

import (
	"context"
	"slices"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

type approvalSource interface {
	SetApproval(context.Context, daemonapi.FleetApproval) (string, error)
}

type approvalEditor struct {
	key, managed, expected string
	confirm, saving        bool
}

var approvalLabels = map[string]string{
	"native": "原生权限", "default": "默认权限", "interactive": "交互审批", "no-tools": "禁用工具", "bypass": "Full access",
}

func (a *App) composerMenuButton(c *ui.Context, id, label, tip string, full, disabled bool) ui.Element {
	t := c.Theme()
	c.Key(id)
	btn := ui.ButtonBase(c).Height(32).Padding(0, 5).Gap(5).AlignItems(ui.Center).Radius(7).
		Role(ui.RoleButton).Label(label).Tooltip(tip).Expanded(a.pickOpen == id).Disabled(disabled)
	if !disabled && (btn.Hovered() || a.pickOpen == id) {
		btn.Background(t.SurfaceHover)
	}
	fg := t.TextMuted
	if full {
		fg = t.Warning
		if !t.Dark {
			fg = fg.Mix(t.Text, 0.3)
		}
	}
	btn.Children(func() {
		ui.Text(c, label).FontSize(13).TextColor(fg).SingleLine()
		if !disabled {
			ui.Icon(c, chevronDownMark).Size(8, 8).TextColor(fg)
		}
	})
	return btn
}

func (a *App) newApproval(c *ui.Context, nc *newChatState) {
	mode := "default"
	if nc.Interactive {
		mode = "interactive"
	}
	btn := a.composerMenuButton(c, "new-approval", approvalLabels[mode], "新会话权限", false, nc.sending)
	spec := pickSpec{large: true, min: 200, max: 280, sections: []pickSection{{options: []pickOption{
		{label: "默认权限", value: "default", note: "沿用执行机设置", checked: !nc.Interactive},
		{label: "交互审批", value: "interactive", note: "审批与问答", checked: nc.Interactive},
	}}}}
	a.pickOpenOn(c, btn, "new-approval", spec, func(value string) { nc.Interactive = value == "interactive" })
}

func (a *App) sessionApproval(c *ui.Context, s model.Session) {
	mode := a.approvalMode
	synced := s.Key == a.approvalKey && s.ManagedID == a.approvalManaged && approvalLabels[mode] != ""
	src, ok := a.src.(approvalSource)
	ed := a.approvalEdit
	busy := s.Active || a.sending[s.Key] || len(a.pendings(s.Key)) > 0 || a.queueBusy(s.Key)
	label, tip := approvalLabels[mode], "修改会话权限"
	if mode == "native" {
		tip = "由原生 CLI 决定，点击修改会话权限"
	}
	managed := s.ManagedID != "" && s.Key == a.selected
	editable := managed && synced && ok && !busy && len(a.approvalOptions) > 0
	switch {
	case !managed:
		label, tip = "原生权限", "由原生 CLI 管理"
	case ed != nil && ed.saving:
		label, tip = "保存中…", "正在保存会话权限"
	case !synced:
		label, tip = "权限", "刷新会话权限"
	case busy:
		tip = "会话空闲且队列为空后可修改"
	case !editable:
		tip = "点击刷新权限。修改需要新版执行机支持"
	}
	btn := a.composerMenuButton(c, "approval", label, tip, synced && mode == "bypass", !managed || busy)
	if !editable {
		if btn.Clicked() {
			a.refreshQueued(s.Key)
		}
		if a.pickOpen == "approval" {
			a.pickOpen = ""
		}
		if ed != nil && !ed.saving {
			a.approvalEdit = nil
		}
		return
	}
	if ed != nil && (ed.key != s.Key || ed.managed != s.ManagedID || ed.expected != mode) {
		a.approvalEdit = nil
		return
	}
	if ed != nil && ed.confirm {
		open := !btn.Clicked()
		ui.PopoverBase(c, btn, &open, func(panel ui.Element) {
			t := c.Theme()
			panel.Width(280).Padding(14).Gap(10).Radius(10).Background(t.Surface).Border(1, t.Border).Shadow(0, 6, 18, 0, ui.RGBA(0, 0, 0, 0.12))
			panel.Children(func() {
				ui.Text(c, "为此会话开启 Full access？").FontSize(14).Bold()
				ui.Text(c, "从下一轮开始，Agent 可以直接修改文件和执行命令，无需逐次确认。").FontSize(12).TextColor(t.TextMuted)
				ui.Row(c).FillWidth().Gap(8).Children(func() {
					ui.Spacer(c)
					if ui.Button(c, "取消").Clicked() {
						open = false
					}
					if ui.Button(c, "确认开启 Full").TextColor(t.Danger).Clicked() {
						a.saveApproval(src, ed, "bypass")
					}
				})
			})
		})
		if !open && !ed.saving {
			a.approvalEdit = nil
		}
		return
	}

	var options []pickOption
	for _, choice := range a.approvalOptions {
		name := approvalLabels[choice]
		if name == "" || s.Remote && (choice == "bypass" || choice == "no-tools") {
			continue
		}
		checked := choice == mode || (choice == "default" && mode == "native")
		if choice == "default" {
			if mode == "native" {
				name = "由原生 CLI 决定"
			} else if !checked {
				name = "恢复默认"
			}
		}
		if choice == "bypass" {
			name = "Full · 跳过审批"
		}
		options = append(options, pickOption{label: name, value: choice, checked: checked, disabled: checked})
	}
	title := "会话权限"
	if s.Remote {
		title = "会话权限 · Full 需在执行机上开启"
	}
	spec := pickSpec{large: true, min: 220, max: 300, sections: []pickSection{{title: title, options: options}}}
	wasOpen := a.pickOpen == "approval"
	a.pickOpenOn(c, btn, "approval", spec, func(choice string) {
		edit := &approvalEditor{key: s.Key, managed: s.ManagedID, expected: mode, confirm: choice == "bypass"}
		a.approvalEdit = edit
		if !edit.confirm {
			a.saveApproval(src, edit, choice)
		}
	})
	if !wasOpen && a.pickOpen == "approval" {
		a.refreshQueued(s.Key)
	}
}

func (a *App) saveApproval(src approvalSource, ed *approvalEditor, mode string) {
	if ed != a.approvalEdit || ed.saving || ed.key != a.selected || !slices.Contains(a.approvalOptions, mode) || (mode == "bypass" && !ed.confirm) {
		return
	}
	ed.saving = true
	ed.confirm = false
	a.queueReadID++
	a.queueReadKey = ""
	p := daemonapi.FleetApproval{Key: ed.key, Change: store.ApprovalChange{ManagedID: ed.managed, Expected: ed.expected, Mode: mode}}
	a.watching.Add(1)
	a.background(func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		got, err := src.SetApproval(ctx, p)
		a.onMain(func() {
			if ed != a.approvalEdit {
				return
			}
			ed.saving = false
			if err != nil {
				a.sendErr = "修改权限失败 · " + err.Error()
				a.approvalEdit = nil
			} else {
				a.approvalMode = got
				a.approvalEdit = nil
			}
			a.refreshQueued(ed.key)
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	})
}
