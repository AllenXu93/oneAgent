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
	err                    string
}

var approvalLabels = map[string]string{
	"default": "默认策略", "native": "由原生 CLI 决定", "interactive": "交互审批",
	"no-tools": "禁用工具", "bypass": "Full · 跳过审批",
}

func (a *App) sessionApproval(c *ui.Context, s model.Session) {
	t := c.Theme()
	label := "未同步"
	synced := s.Key == a.approvalKey && s.ManagedID == a.approvalManaged && approvalLabels[a.approvalMode] != ""
	if s.ManagedID == "" {
		label = "原生 CLI 管理"
	} else if synced {
		label = approvalLabels[a.approvalMode]
	}
	src, ok := a.src.(approvalSource)
	ed := a.approvalEdit
	busy := s.Active || len(a.pendings(s.Key)) != 0 || a.queueBusy(s.Key)
	editable := ok && synced && len(a.approvalOptions) > 0 && !busy
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, "权限 · "+label).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
		switch {
		case s.ManagedID == "" || s.Key != a.selected:
			return
		case ed != nil && ed.saving:
			ui.Text(c, "保存中…").FontSize(11.5).TextColor(t.TextMuted)
		case busy:
			ui.Text(c, "空闲后可修改").FontSize(11.5).TextColor(t.TextMuted)
		case !editable:
			if ui.Button(c, "刷新权限").Tooltip("需要支持权限设置的执行机和空闲的托管会话").FontSize(11.5).Padding(3, 7).Clicked() {
				a.refreshQueued(s.Key)
			}
		case ed == nil:
			if ui.Button(c, "修改权限").FontSize(11.5).Padding(3, 7).Clicked() {
				a.approvalEdit = &approvalEditor{key: s.Key, managed: s.ManagedID, expected: a.approvalMode}
			}
		default:
			if ui.Button(c, "取消").FontSize(11.5).Padding(3, 7).Clicked() {
				a.approvalEdit = nil
			}
		}
	})
	if !editable || ed == nil || a.approvalEdit != ed || ed.key != s.Key || ed.managed != s.ManagedID || ed.expected != a.approvalMode {
		return
	}
	if ed.err != "" {
		ui.Text(c, ed.err).TextColor(t.Danger).FontSize(12)
	}
	if ed.confirm {
		ui.Text(c, "仅此会话后续轮次生效。Agent 可能直接修改文件、执行命令，无需逐次确认。").TextColor(t.Danger).FontSize(12)
		if ui.Button(c, "确认开启 Full").TextColor(t.Danger).FontSize(12).Clicked() {
			a.saveApproval(src, ed, "bypass")
		}
		return
	}
	ui.Row(c).FillWidth().Wrap().Gap(6).AlignItems(ui.Center).Children(func() {
		for _, mode := range a.approvalOptions {
			name := approvalLabels[mode]
			if name == "" || (s.Remote && mode == "bypass") {
				continue
			}
			selected := mode == ed.expected || (mode == "default" && ed.expected == "native")
			if mode == "default" && !selected {
				name = "恢复默认"
			}
			if ui.Button(c, name).FontSize(12).Padding(4, 8).Disabled(selected).Clicked() {
				if mode == "bypass" {
					ed.confirm = true
					ed.err = ""
				} else {
					a.saveApproval(src, ed, mode)
				}
			}
		}
	})
	if s.Remote {
		ui.Text(c, "开启 Full 请在执行机上操作").FontSize(11.5).TextColor(t.TextMuted)
	}
}

func (a *App) saveApproval(src approvalSource, ed *approvalEditor, mode string) {
	if ed != a.approvalEdit || ed.saving || ed.key != a.selected || !slices.Contains(a.approvalOptions, mode) || (mode == "bypass" && !ed.confirm) {
		return
	}
	ed.saving = true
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
				ed.err = err.Error()
				ed.confirm = false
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
