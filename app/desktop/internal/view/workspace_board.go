package view

import (
	"context"
	"path/filepath"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

func (a *App) showWorkspaceBoard(n *tree.Node) {
	if !n.Workspace || n.Key == "" || a.newChat != nil {
		return
	}
	b := &agentBoard{workspaceKey: n.Key, workspaceName: n.Name, window: a.windowChoice}
	a.startBoard(b)
	a.loadBoardBranch(b)
}

func (a *App) loadBoardBranch(b *agentBoard) {
	// Snapshot only the registered local checkout. No remote probes or per-card Git calls.
	w, ok := a.boardRegistration(b.workspaceKey)
	if !ok || a.win == nil || !filepath.IsAbs(w.Path) {
		return
	}
	a.background(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _, head := composerGitPaths(ctx, w.Path)
		if head == "" {
			return
		}
		branch := composerGitBranch(head)
		a.onMain(func() {
			if a.board == b {
				b.branch, b.branchDir = branch, w.Path
				a.invalidate()
			}
		})
	})
}

// Intersect the actual workspace tree (including child agents and overrides)
// with matches from the flat timeline. A vanished workspace never widens scope.
func (b *agentBoard) workspaceSessions(roots []*tree.Node, visible []model.Session) []model.Session {
	for _, root := range roots {
		if root.Workspace && root.Key == b.workspaceKey {
			b.workspaceName = root.Name
			keys := make(map[string]bool, root.Count)
			for _, k := range archivableKeys(root) {
				keys[k] = true
			}
			return slices.DeleteFunc(visible, func(s model.Session) bool { return !keys[s.Key] })
		}
	}
	return nil
}

func (a *App) boardRegistration(key string) (source.Workspace, bool) {
	for _, w := range a.workspaces {
		id := w.GroupID
		if id == "" {
			id = w.ID
		}
		if id != "" && "ws:"+id == key {
			return w, true
		}
	}
	return source.Workspace{}, false
}

func (a *App) workspaceBoardHeader(c *ui.Context, b *agentBoard, width float32) {
	t := c.Theme()
	ink := a.colors(c).action
	w, local := a.boardRegistration(b.workspaceKey)
	ui.Column(c).FillWidth().Padding(0, 17, 14, 17).Gap(10).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			if local {
				if width > 680 && b.branch != "" && b.branchDir == w.Path {
					ui.Icon(c, branchMark).Size(15, 15).TextColor(ink)
					ui.Text(c, b.branch).FontSize(12).TextColor(ink).MaxWidth(160).SingleLine().Tooltip("打开看板时的本机分支 · " + b.branch)
					ui.Text(c, "/").TextColor(t.TextMuted).FontSize(12)
				}
				if width >= 580 {
					ui.Text(c, "本机新对话").FontSize(11.5).TextColor(t.TextMuted)
				}
				d := a.workspaceDefaults(w.ID)
				if d.Engine != "" {
					engineAvatar(c, d.Engine, 17)
					label := engineLabel(d.Engine)
					if d.Model != "" {
						label += "  ·  " + d.Model
					}
					if d.Effort != "" {
						label += "  ·  " + effortLabel(d.Effort)
					}
					ui.Text(c, label).FontSize(12.5).FontWeight(550).SingleLine().MinWidth(0).Shrink(1).Tooltip(label)
				} else {
					ui.Text(c, "跟随通用设置").FontSize(12).TextColor(t.TextMuted)
				}
				ui.Spacer(c)
				if _, ok := a.src.(workspacePrefs); ok && w.ID != "" {
					if ui.Button(c, "对话偏好").Disabled(a.savingWorkspaceDefaults).FontSize(12).Clicked() {
						a.openSettings()
						a.settings.tab = 1
						a.editWorkspaceDefaults(w)
						a.settings.preset.board = b
					}
				}
				if ui.PrimaryButton(c, "新建对话").Label("在工作空间新建对话").FontSize(12).Disabled(w.Path == "" || a.newChat != nil).Tooltip("在本机工作空间新建对话").Clicked() {
					a.openNewChat(w.Path)
					if a.newChat.Workspace != w.Name {
						a.newChat.Workspace, a.newChat.workspacePath = w.Name, ""
						a.syncNewChat(a.newChat)
					}
				}
			} else {
				ui.Text(c, "此工作空间尚未关联本机目录").FontSize(12).TextColor(t.TextMuted)
			}
		})
		if b.applied == "" && len(b.recent) > 0 && width >= 620 {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "最近更新").FontSize(11.5).TextColor(t.TextMuted)
				n := 3
				if width < 900 {
					n = 2
				}
				for _, s := range b.recent[:min(n, len(b.recent))] {
					c.Key(s.Key)
					title := tree.AgentLabel(*s)
					if title == "" {
						title = "未命名会话"
					}
					btn := ui.ButtonBase(c).Label("最近更新 · "+title).Tooltip(a.sessionTip(s)).Grow(1).Basis(0).MinWidth(0).Height(32).Padding(0, 9).Gap(6).AlignItems(ui.Center).Radius(7).Background(tint(t.Text, .045))
					if btn.Hovered() {
						btn.Background(t.SurfaceHover)
					}
					btn.Children(func() {
						engineAvatar(c, s.Engine, 14)
						ui.Text(c, title).FontSize(12).SingleLine().MinWidth(0).Shrink(1).Grow(1)
						ui.Text(c, relative(b.branches.updated(s))).FontSize(11).TextColor(t.TextMuted)
					})
					if btn.Clicked() {
						a.previewBoardSession(b, *s)
					}
				}
			})
		}
	})
}
