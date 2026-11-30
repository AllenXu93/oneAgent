package view

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/daemonapi"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func (a *App) settingsWorkspaces(c *ui.Context) {
	t := c.Theme()
	s := a.settings
	ui.Text(c, "一个工作空间可以关联多个目录。首个目录用于从工作空间开始新对话。").
		FontSize(11.5).TextColor(t.TextMuted)
	for _, w := range s.workspaces {
		if s.wsEdit == w.Name {
			ui.Column(c).FillWidth().Gap(8).Padding(10, 12).Radius(8).
				Background(tint(t.Text, 0.03)).Children(func() {
				ui.Text(c, w.Name).FontSize(12.5).FontWeight(600)
				a.workspaceDirectoryInputs(c, s, &s.wsEditPaths)
				ui.Row(c).Gap(8).Children(func() {
					if ui.PrimaryButton(c, "保存目录").Disabled(s.wsSaving).Clicked() {
						a.saveWorkspaceDirectories(s, false)
					}
					if ui.Button(c, "取消").Disabled(s.wsSaving).Clicked() {
						s.wsEdit, s.wsEditPaths, s.wsErr = "", nil, ""
					}
				})
			})
			continue
		}
		w := w
		row := ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).
			Padding(10, 12).Radius(8).Background(tint(t.Text, 0.03))
		row.Children(func() {
			ui.Icon(c, workspaceMark).Size(14, 14).TextColor(t.TextMuted)
			if s.rename == w.Name {
				ui.TextInput(c, &s.renameText).Grow(1)
				if ui.PrimaryButton(c, "确定").Clicked() {
					a.renameWorkspace(w, s.renameText)
				}
				if ui.Button(c, "取消").Clicked() {
					s.rename = ""
				}
				return
			}
			ui.Column(c).Grow(1).Gap(2).Children(func() {
				name := w.Name
				if name == "" {
					name = w.ID
				}
				if w.Pinned {
					name = "★ " + name
				}
				ui.Text(c, name).FontSize(12.5).FontWeight(600).SingleLine()
				for _, path := range w.Directories() {
					ui.Text(c, shortPath(path)).FontSize(10.5).TextColor(t.TextMuted).SingleLine().
						Tooltip(path)
				}
			})
			pinLabel := "置顶"
			if w.Pinned {
				pinLabel = "取消置顶"
			}
			if ui.Button(c, pinLabel).Disabled(s.wsSaving).Clicked() {
				a.setWorkspacePinned(w.Name, !w.Pinned)
			}
			if ui.Button(c, "上移").Disabled(s.wsSaving).Clicked() {
				a.moveWorkspace(w.Name, -1)
			}
			if ui.Button(c, "下移").Disabled(s.wsSaving).Clicked() {
				a.moveWorkspace(w.Name, 1)
			}
			if ui.Button(c, "编辑目录").Disabled(s.wsSaving).Clicked() {
				s.wsEdit, s.wsEditPaths = w.Name, slices.Clone(w.Directories())
				s.rename, s.wsErr = "", ""
			}
			if ui.Button(c, "重命名").Clicked() {
				s.rename, s.renameText = w.Name, w.Name
			}
			if ui.Button(c, "取消 workspace").Clicked() {
				a.removeSettingsWorkspace(w.Name)
			}
		})
	}
	if len(s.workspaces) == 0 {
		ui.Text(c, "还没有工作空间。").
			FontSize(11.5).TextColor(t.TextMuted).Padding(6, 0)
	}

	ui.Divider(c)
	ui.Text(c, "新建工作空间").FontSize(12.5).FontWeight(600)
	ui.TextInput(c, &s.wsName).Placeholder("名称").Width(180).Disabled(s.wsSaving)
	a.workspaceDirectoryInputs(c, s, &s.wsPaths)
	if ui.PrimaryButton(c, "创建").Disabled(s.wsSaving).Clicked() {
		a.saveWorkspaceDirectories(s, true)
	}
	if s.wsErr != "" {
		ui.Text(c, s.wsErr).FontSize(10.5).TextColor(t.Danger).SingleLine().Tooltip(s.wsErr)
	}

	ui.Divider(c)
	ui.Text(c, "服务器工作空间").FontSize(12.5).FontWeight(600)
	ui.Text(c, "服务器给合并后的 workspace 一个独立 ID，机器上的 workspace 保留自己的 ID。同一个 git 地址的会自动归到一起，也可以选几个手动合并。").
		FontSize(11.5).TextColor(t.TextMuted)
	if s.serverErr != "" {
		hint := "服务器上还没有读到工作空间。"
		if strings.Contains(s.serverErr, "未配置网关") {
			hint = "未配置网关：在 config.toml 的 [remote] 填上 url 和 token 后，才能把多台机器的 workspace 合到一起。"
		}
		ui.Text(c, hint).FontSize(11).TextColor(t.TextMuted).Padding(2, 0)
		if !strings.Contains(s.serverErr, "未配置网关") {
			ui.Text(c, s.serverErr).FontSize(10.5).TextColor(t.Danger).SingleLine().Tooltip(s.serverErr)
		}
		return
	}
	if len(s.groups) == 0 {
		ui.Text(c, "服务器上还没有 workspace。在机器上注册 workspace 后会自动出现。").
			FontSize(11).TextColor(t.TextMuted).Padding(2, 0)
		return
	}
	for _, g := range s.groups {
		a.settingsGroupRow(c, g)
		if s.rules != nil && s.rules.group == g.ID {
			a.settingsWorkspaceRules(c, s.rules)
		}
	}
	selected := a.selectedGroups()
	if len(selected) == 0 {
		ui.Text(c, "选两个以上可合并的 workspace。").
			FontSize(10.5).TextColor(t.TextMuted).Padding(2, 0)
		return
	}
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, fmt.Sprintf("已选 %d 个", len(selected))).FontSize(11).TextColor(t.TextMuted)
		if len(selected) > 1 {
			if ok, reason := groupsShareRepo(selected); !ok {
				ui.Text(c, reason).FontSize(10.5).TextColor(t.Danger)
			} else if ui.PrimaryButton(c, "合并所选").Clicked() && !s.merging {
				a.mergeSelectedWorkspaces()
			}
		}
		if s.merging {
			ui.Text(c, "合并中…").FontSize(10.5).TextColor(t.TextMuted)
		}
	})
	if s.mergeErr != "" {
		ui.Text(c, s.mergeErr).FontSize(10.5).TextColor(t.Danger).SingleLine().Tooltip(s.mergeErr)
	}
}

// settingsGroupRow is one server workspace: its own ID, the git address it
// belongs to, and the machine workspaces under it. The button only marks it for
// a merge; nothing changes until 合并所选.
func (a *App) settingsGroupRow(c *ui.Context, g source.WorkspaceGroup) {
	t := c.Theme()
	s := a.settings
	selected := s.groupSel[g.ID]
	row := ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Padding(10, 12).Radius(8).
		Background(tint(t.Text, 0.03))
	if selected {
		row.Background(tint(t.Text, 0.07))
	}
	row.Children(func() {
		ui.Icon(c, workspaceMark).Size(14, 14).TextColor(t.TextMuted)
		ui.Column(c).Grow(1).Gap(2).Children(func() {
			name := g.Name
			if name == "" {
				name = g.ID
			}
			ui.Text(c, name).FontSize(12.5).FontWeight(600).SingleLine()
			detail := g.ID
			if g.Repo != "" {
				detail += "  ·  " + g.Repo
			}
			ui.Text(c, detail).FontSize(10.5).TextColor(t.TextMuted).SingleLine().Tooltip(g.ID)
			if members := groupMembers(g); members != "" {
				ui.Text(c, members).FontSize(10.5).TextColor(t.TextMuted).SingleLine().
					Tooltip(groupMemberPaths(g))
			}
		})
		label := "选择"
		if selected {
			label = "已选"
		}
		if ui.Button(c, label).Clicked() {
			if selected {
				delete(s.groupSel, g.ID)
			} else {
				s.groupSel[g.ID] = true
			}
		}
		if ui.Button(c, "规则").Clicked() {
			a.openWorkspaceRules(g.ID)
		}
	})
}

// selectedGroups returns the chosen server workspaces in the order they show,
// so the first is the merge target.
func (a *App) selectedGroups() []source.WorkspaceGroup {
	s := a.settings
	if s == nil {
		return nil
	}
	out := make([]source.WorkspaceGroup, 0, len(s.groupSel))
	for _, g := range s.groups {
		if s.groupSel[g.ID] {
			out = append(out, g)
		}
	}
	return out
}

// groupsShareRepo reports whether a merge is allowed: every chosen workspace
// must name the same git address. Directory workspaces all have "" and can be
// merged with each other.
func groupsShareRepo(groups []source.WorkspaceGroup) (bool, string) {
	if len(groups) < 2 {
		return false, "至少选择两个 workspace"
	}
	for _, g := range groups[1:] {
		if g.Repo != groups[0].Repo {
			return false, "只能合并同一个 git 地址的 workspace"
		}
	}
	return true, ""
}

func groupMembers(g source.WorkspaceGroup) string {
	labels := make([]string, 0, len(g.Members))
	for _, m := range g.Members {
		name := m.Name
		if name == "" {
			name = m.Key
		}
		labels = append(labels, m.Machine+" · "+name)
	}
	return strings.Join(labels, "   ")
}

func groupMemberPaths(g source.WorkspaceGroup) string {
	lines := make([]string, 0, len(g.Members))
	for _, m := range g.Members {
		lines = append(lines, m.Machine+" · "+m.Key+"\n"+m.Path)
	}
	return strings.Join(lines, "\n\n")
}

// mergeSelectedWorkspaces asks the server to merge what the user chose. The
// rows keep their own IDs; the server workspace becomes the heading they share.
func (a *App) mergeSelectedWorkspaces() {
	s := a.settings
	if s == nil || s.merging {
		return
	}
	selected := a.selectedGroups()
	if len(selected) < 2 {
		return
	}
	if ok, reason := groupsShareRepo(selected); !ok {
		s.mergeErr = reason
		return
	}
	ids := make([]string, 0, len(selected))
	for _, g := range selected {
		ids = append(ids, g.ID)
	}
	s.merging, s.mergeErr = true, ""
	go func() {
		_, err := a.src.MergeWorkspaces(context.Background(), ids, "")
		a.onMain(func() {
			if a.settings != s {
				return
			}
			s.merging = false
			if err != nil {
				s.mergeErr = "合并失败: " + err.Error()
			} else {
				s.groupSel = map[string]bool{}
			}
			a.loadWorkspaceGroups()
			if err == nil {
				a.reloadWorkspaces()
				a.reloadList()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) workspaceDirectoryInputs(c *ui.Context, s *settingsState, paths *[]string) {
	list := *paths
	if len(list) == 0 {
		list = []string{""}
		*paths = list
	}
	remove := -1
	for i := range list {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			label := "目录"
			if i == 0 {
				label = "默认目录"
			}
			ui.Text(c, label).FontSize(10.5).Width(56)
			ui.TextInput(c, &list[i]).Placeholder("/路径").Grow(1).Disabled(s.wsSaving)
			if ui.Button(c, "移除").Disabled(s.wsSaving || len(list) == 1).Clicked() {
				remove = i
			}
		})
	}
	if remove >= 0 {
		*paths = slices.Delete(list, remove, remove+1)
	}
	ui.Row(c).Gap(8).Children(func() {
		if ui.Button(c, "添加目录").Disabled(s.wsSaving).Clicked() {
			*paths = append(list, "")
		}
		if ui.Button(c, "选择目录…").Disabled(s.wsSaving).Clicked() {
			a.pickSettingsWorkspaceDirs(s, paths)
		}
	})
}

func (a *App) pickSettingsWorkspaceDirs(s *settingsState, target *[]string) {
	editing := s.wsEdit
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:    a.win,
			Title:     "选择工作空间目录",
			Directory: true,
			Multiple:  true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		a.onMain(func() {
			if a.settings != s || s.wsSaving || target == &s.wsEditPaths && s.wsEdit != editing {
				return
			}
			*target = slices.DeleteFunc(*target, func(path string) bool { return strings.TrimSpace(path) == "" })
			for _, path := range paths {
				if !slices.Contains(*target, path) {
					*target = append(*target, path)
				}
			}
			if target == &s.wsPaths && strings.TrimSpace(s.wsName) == "" {
				s.wsName = baseName(paths[0])
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func baseName(path string) string {
	path = strings.TrimRight(path, "/")
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i+1:]
	}
	return path
}

func (a *App) saveWorkspaceDirectories(s *settingsState, create bool) {
	name, paths := s.wsEdit, s.wsEditPaths
	if create {
		name, paths = strings.TrimSpace(s.wsName), s.wsPaths
	}
	if name == "" {
		s.wsErr = "名称不能为空"
		return
	}
	paths = slices.Clone(paths)
	for i := range paths {
		paths[i] = strings.TrimSpace(paths[i])
	}
	paths = slices.DeleteFunc(paths, func(path string) bool { return path == "" })
	if len(paths) == 0 {
		s.wsErr = "请添加至少一个目录"
		return
	}
	s.wsSaving, s.wsErr = true, ""
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		err := a.src.SaveWorkspaceDirectories(context.Background(), daemonapi.FleetWorkspaceDirectories{
			Name: name, Paths: paths, Create: create,
		})
		a.onMain(func() {
			s.wsSaving = false
			if err == nil {
				a.reloadWorkspaces()
				a.reloadList()
			}
			if a.settings != s {
				return
			}
			if err != nil {
				s.wsErr = "保存工作空间目录失败: " + err.Error()
			} else {
				if create {
					s.wsName, s.wsPaths = "", nil
				} else {
					s.wsEdit, s.wsEditPaths = "", nil
				}
				a.reloadSettings()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) renameWorkspace(w source.Workspace, name string) {
	s := a.settings
	if s == nil {
		return
	}
	name = strings.TrimSpace(name)
	if name == "" {
		s.wsErr = "名称不能为空"
		return
	}
	s.wsErr = ""
	go func() {
		err := a.src.RenameWorkspace(context.Background(), w.Name, name)
		a.onMain(func() {
			if a.settings != s {
				return
			}
			if err != nil {
				s.wsErr = "重命名失败: " + err.Error()
			} else {
				s.rename = ""
				a.reloadWorkspaces()
				a.reloadSettings()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) removeSettingsWorkspace(name string) {
	s := a.settings
	if s == nil {
		return
	}
	go func() {
		err := a.src.RemoveWorkspace(context.Background(), name)
		a.onMain(func() {
			if a.settings != s {
				return
			}
			if err != nil {
				s.wsErr = "取消失败: " + err.Error()
			} else {
				a.reloadWorkspaces()
				a.reloadSettings()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}
