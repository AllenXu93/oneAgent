package view

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// workspaceListRow is one line of the workspace list. It is either a workspace
// on this machine (Local set) or one that only other machines have registered
// (Remote, with the server group and no local directory).
type workspaceListRow struct {
	Local  *source.Workspace
	Group  *source.WorkspaceGroup
	Name   string
	Remote bool
}

func (a *App) settingsWorkspaces(c *ui.Context) {
	t := c.Theme()
	s := a.settings
	a.settingsWorkspaceDisplay(c)

	startCreate := func() {
		s.wsCreateOpen, s.wsName, s.wsPaths, s.wsErr = true, "", nil, ""
		s.wsCreateMachine, s.wsCreateMissing = "", false
	}
	head := ui.Row(c).FillWidth().AlignItems(ui.Center)
	head.Children(func() {
		ui.Text(c, "目录与环境").FontSize(14).FontWeight(650)
		ui.Spacer(c)
		if ui.Button(c, "新建…").Tooltip("在本机或远端环境创建工作空间").Clicked() {
			startCreate()
		}
	})
	ui.Text(c, "同一工作空间可以关联多个目录，在不同环境中使用各自的路径。").FontSize(11.5).TextColor(t.TextMuted)
	rows := a.workspaceRows()
	if len(rows) == 0 && !s.loading && s.err == "" {
		ui.Column(c).FillWidth().Center().Padding(28, 16).Border(1, t.Border).Radius(12).Gap(8).Children(func() {
			ui.Icon(c, workspaceMark).Size(24, 24).TextColor(a.colors(c).action)
			ui.Text(c, "还没有工作空间").FontSize(14).FontWeight(600)
			ui.Text(c, "选择一个已有的本机目录，或点「新建…」关联多个目录和远端环境。").FontSize(12).TextAlign(ui.Center).TextColor(t.TextMuted)
			if ui.Button(c, "选择本机目录…").Disabled(s.wsSaving).Clicked() {
				startCreate()
				a.pickSettingsWorkspaceDirs(s, &s.wsPaths)
			}
		})
	}
	if len(rows) > 0 {
		ui.Column(c).FillWidth().Children(func() {
			for i := range rows {
				if i > 0 {
					ui.Divider(c)
				}
				a.settingsWorkspaceRow(c, rows, i)
				if w := rows[i].Local; w != nil && s.preset != nil && w.ID == s.preset.id {
					a.workspaceDefaultsEditor(c, *w)
					if a.settings != s {
						return
					}
				}
			}
		})
		if a.settings != s {
			return
		}
	}
	a.workspaceEditDialog(c)
	a.workspaceCreateDialog(c)
	a.workspaceRulesDialog(c)
	a.workspaceMappingDialog(c)
}

// workspaceCreateDialog fills in a new workspace in a modal, so the page is the
// list and nothing else. The name and its directories go in one step.
func (a *App) workspaceCreateDialog(c *ui.Context) {
	s := a.settings
	if s == nil || !s.wsCreateOpen {
		return
	}
	t := c.Theme()
	ui.Modal(c, &s.wsCreateOpen, func() {
		ui.Text(c, "新建工作空间").FontSize(15).FontWeight(600)
		ui.Text(c, "名称会出现在侧栏和新建对话的目录候选里；一个工作空间可以关联多个目录。").
			FontSize(10.5).TextColor(t.TextMuted)
		a.workspaceCreateEnvironment(c, s)
		ui.TextInput(c, &s.wsName).Placeholder("名称").Width(320).Disabled(s.wsSaving)
		a.workspaceDirectoryInputs(c, s, &s.wsPaths, s.wsCreateMachine == "")
		if s.wsCreateMachine != "" {
			ui.Checkbox(c, &s.wsCreateMissing, "创建缺失目录").Disabled(s.wsSaving)
		}
		ui.Row(c).FillWidth().Justify(ui.End).Gap(8).Children(func() {
			if ui.Button(c, "取消").Disabled(s.wsSaving).Clicked() {
				s.wsCreateOpen = false
			}
			if ui.PrimaryButton(c, "创建工作空间").Disabled(s.wsSaving).Clicked() {
				a.saveWorkspaceDirectories(s)
			}
		})
		if s.wsErr != "" {
			ui.Text(c, s.wsErr).FontSize(10.5).TextColor(t.Danger).SingleLine().Tooltip(s.wsErr)
		}
	})
	if !s.wsCreateOpen {
		s.wsErr = ""
	}
}

func (a *App) workspaceCreateEnvironment(c *ui.Context, s *settingsState) {
	machine := s.wsCreateMachine
	label := "本机"
	if machine != "" {
		label = machine
	}
	options := []pickOption{{label: "本机", checked: machine == ""}}
	for _, m := range s.machines {
		if m.Local || m.Name == "" {
			continue
		}
		note := ""
		if !m.Online {
			note = "离线"
		}
		options = append(options, pickOption{label: m.Name, value: m.Name, checked: m.Name == machine, note: note})
	}
	if s.wsSaving {
		ui.Text(c, "环境 · "+label).FontSize(11)
		return
	}
	a.pickChip(c, "workspace-create-environment", "环境 · "+label, "选择创建工作空间的环境",
		pickSpec{min: 150, sections: []pickSection{{title: "环境", options: options}}}, func(selected string) {
			if selected != s.wsCreateMachine {
				s.wsCreateMachine, s.wsCreateMissing, s.wsPaths, s.wsErr = selected, false, nil, ""
			}
		})
}

// workspaceRows lists this machine's workspaces in registry order, then the
// server groups no local workspace belongs to. A local workspace and its group
// are one row, so a workspace never shows twice.
func (a *App) workspaceRows() []workspaceListRow {
	s := a.settings
	if s == nil {
		return nil
	}
	byID := make(map[string]*source.WorkspaceGroup, len(s.groups))
	for i := range s.groups {
		byID[s.groups[i].ID] = &s.groups[i]
	}
	used := make(map[string]bool, len(s.groups))
	rows := make([]workspaceListRow, 0, len(s.workspaces)+len(s.groups))
	for i := range s.workspaces {
		w := &s.workspaces[i]
		row := workspaceListRow{Local: w, Name: w.Name}
		if row.Name == "" {
			row.Name = w.ID
		}
		if g := byID[w.GroupID]; g != nil {
			row.Group = g
			used[g.ID] = true
		}
		rows = append(rows, row)
	}
	for i := range s.groups {
		g := &s.groups[i]
		if used[g.ID] {
			continue
		}
		name := g.Name
		if name == "" {
			name = g.ID
		}
		rows = append(rows, workspaceListRow{Group: g, Name: name, Remote: true})
	}
	return rows
}

func (a *App) settingsWorkspaceRow(c *ui.Context, rows []workspaceListRow, i int) {
	t := c.Theme()
	s := a.settings
	r := rows[i]
	buildMenu := func(m *ui.Menu) {
		if r.Local != nil {
			if m.Item("编辑…").Disabled(s.wsSaving).Chosen() {
				a.openWorkspaceEdit(*r.Local)
			}
		}
		if r.Group != nil {
			if m.Item("目录映射…").Disabled(s.wsSaving).Chosen() {
				s.wsMappingOpen, s.wsMappingGroup, s.wsRemote, s.wsErr = true, r.Group.ID, nil, ""
			}
			if m.Item("共享规则…").Chosen() {
				a.openWorkspaceRules(r.Group.ID)
			}
		}
		if r.Local == nil {
			return
		}
		m.Separator()
		if m.Item("取消工作空间").Disabled(s.wsSaving).Chosen() {
			a.removeSettingsWorkspace(r.Local.Name)
		}
	}
	row := ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).
		Padding(14, 6).Radius(8)
	if row.Hovered() {
		row.Background(tint(t.Text, .035))
	}
	row.ContextMenu(buildMenu)
	row.Children(func() {
		ui.Icon(c, workspaceMark).Size(14, 14).TextColor(t.TextMuted)
		ui.Column(c).Grow(1).MinWidth(0).Shrink(1).Gap(2).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, r.Name).FontSize(13.5).FontWeight(600).SingleLine().Shrink(1).MinWidth(0)
				if r.Local != nil {
					if d := a.workspaceDefaults(r.Local.ID); d.Engine != "" {
						engineAvatar(c, d.Engine, 13)
						ui.Text(c, engineLabel(d.Engine)).FontSize(11).TextColor(a.colors(c).action).SingleLine()
					}
				}
			})
			if r.Local != nil {
				for _, path := range r.Local.Directories() {
					ui.Text(c, "本机 · "+shortPath(path)).FontSize(12).TextColor(t.TextMuted).SingleLine().
						Tooltip(path)
				}
				if others := remoteMembers(r.Group, localMachineName(s)); len(others) > 0 {
					ui.Text(c, "其他环境 · "+strings.Join(others, "、")).FontSize(10.5).
						TextColor(t.TextMuted).SingleLine().Tooltip(groupMemberPaths(*r.Group))
				}
				return
			}
			if r.Group.Repo != "" {
				ui.Text(c, r.Group.Repo).FontSize(10.5).TextColor(t.TextMuted).SingleLine()
			}
			for _, member := range r.Group.Members {
				paths := member.AllPaths()
				ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "环境 · "+member.Machine).FontSize(10.5).TextColor(t.TextMuted).SingleLine()
					if len(paths) > 0 {
						ui.Text(c, shortPath(paths[0])).MinWidth(0).Shrink(1).FontSize(10.5).
							TextColor(t.TextMuted).SingleLine().Tooltip(strings.Join(paths, "\n"))
					}
				})
			}
		})
		if r.Local == nil {
			more := moreButton(c)
			more.Menu(buildMenu)
			return
		}
		// Order, pin and rename are one click each and read as icons. The
		// rarer actions stay in the menu, which also opens on right click.
		// Remote-only rows follow the local ones; the arrows must only move
		// past another local workspace, or "down" would look enabled but do
		// nothing at the end of the local list.
		hasBefore, hasAfter := false, false
		for _, other := range rows[:i] {
			hasBefore = hasBefore || other.Local != nil
		}
		for _, other := range rows[i+1:] {
			hasAfter = hasAfter || other.Local != nil
		}
		ui.Row(c).Gap(2).AlignItems(ui.Center).Shrink(0).Children(func() {
			if r.Local.ID != "" {
				if _, ok := a.src.(workspacePrefs); ok {
					workspaceIcon(c, gearMark, "对话偏好 · "+r.Name, a.colors(c).action, !a.savingWorkspaceDefaults, func() { a.editWorkspaceDefaults(*r.Local) })
				}
			}
			workspaceIcon(c, chevronUpMark, "上移", t.TextMuted, !s.wsSaving && hasBefore,
				func() { a.moveWorkspace(r.Local.Name, -1) })
			workspaceIcon(c, chevronDownMark, "下移", t.TextMuted, !s.wsSaving && hasAfter,
				func() { a.moveWorkspace(r.Local.Name, 1) })
			pinTip, pinColor := "置顶", t.TextMuted
			if r.Local.Pinned {
				pinTip, pinColor = "取消置顶", t.Accent
			}
			workspaceIcon(c, pinMark, pinTip, pinColor, !s.wsSaving,
				func() { a.setWorkspacePinned(r.Local.Name, !r.Local.Pinned) })
			workspaceIcon(c, pencilMark, "编辑名称和目录", t.TextMuted, !s.wsSaving, func() {
				a.openWorkspaceEdit(*r.Local)
			})
			moreButton(c).Menu(buildMenu)
		})
	})
}

// openWorkspaceEdit fills the edit dialog from the row: name, directories and
// the multi-machine switch are edited in one place.
func (a *App) openWorkspaceEdit(w source.Workspace) {
	s := a.settings
	if s == nil {
		return
	}
	s.wsEditOpen, s.wsEdit = true, w.Name
	s.wsEditName = w.Name
	s.wsRenamed, s.wsSavedPaths = false, nil
	s.wsEditPaths = slices.Clone(w.Directories())
	s.wsEditGroup = w.GroupID
	s.wsEditMulti = len(remoteMembers(a.workspaceGroup(w.GroupID), localMachineName(s))) > 0
	s.wsRemote = nil
	s.wsErr = ""
}

func (a *App) workspaceGroup(id string) *source.WorkspaceGroup {
	s := a.settings
	if s == nil || id == "" {
		return nil
	}
	for i := range s.groups {
		if s.groups[i].ID == id {
			return &s.groups[i]
		}
	}
	return nil
}

// workspaceEditDialog is one modal for everything about a local workspace. The
// multi-machine half stays folded behind the checkbox.
func (a *App) workspaceEditDialog(c *ui.Context) {
	s := a.settings
	if s == nil || !s.wsEditOpen {
		return
	}
	t := c.Theme()
	ui.Modal(c, &s.wsEditOpen, func() {
		ui.Text(c, "编辑工作空间").FontSize(15).FontWeight(600)
		hint := "依次保存名称、目录和多机器设置。"
		if s.wsRenamed || len(s.wsSavedPaths) > 0 {
			hint = "已保存名称「" + s.wsEdit + "」"
			if len(s.wsSavedPaths) > 0 {
				hint += "和目录"
			}
			hint += "。关闭不会撤销已保存的更改。"
		}
		ui.Text(c, hint).FontSize(12).TextColor(t.TextMuted).MaxLines(3).Tooltip(hint)
		ui.TextInput(c, &s.wsEditName).Placeholder("名称").Width(320).Disabled(s.wsSaving)
		a.workspaceDirectoryInputs(c, s, &s.wsEditPaths, true)
		a.workspaceMultiEditor(c)
		ui.Row(c).FillWidth().Justify(ui.End).Gap(8).Children(func() {
			if ui.Button(c, "取消").Disabled(s.wsSaving).Clicked() {
				s.wsEditOpen = false
			}
			label := "保存"
			if s.wsSaving {
				label = "正在保存…"
			} else if s.wsErr != "" && (s.wsRenamed || len(s.wsSavedPaths) > 0) {
				label = "继续保存"
			}
			if ui.PrimaryButton(c, label).Disabled(s.wsSaving).Clicked() {
				a.saveWorkspaceEdit()
			}
		})
		if s.wsErr != "" {
			ui.Text(c, s.wsErr).FontSize(10.5).TextColor(t.Danger).SingleLine().Tooltip(s.wsErr)
		}
	})
	if !s.wsEditOpen {
		s.wsErr = ""
	}
}

// workspaceMultiEditor is the optional part of the edit dialog: a checkbox,
// then, once ticked, the server name it saves and the workspaces it can join.
func (a *App) workspaceMultiEditor(c *ui.Context) {
	s := a.settings
	t := c.Theme()
	group := a.workspaceGroup(s.wsEditGroup)
	ui.Checkbox(c, &s.wsEditMulti, "多机器工作空间").Disabled(s.wsSaving)
	if !s.wsEditMulti {
		return
	}
	switch {
	case s.serverErr != "":
		hint := "服务器上还没有读到工作空间，暂时不能设置。"
		if strings.Contains(s.serverErr, "未配置网关") {
			hint = "在「运行环境」里填上网关地址和 token，即可让多台机器共用一个工作空间。"
		}
		ui.Text(c, hint).FontSize(10.5).TextColor(t.TextMuted)
		return
	case group == nil:
		ui.Text(c, "这个工作空间还没有同步到服务器，稍后重试或检查网关配置。").
			FontSize(10.5).TextColor(t.TextMuted)
		return
	}
	ui.Text(c, "保存后，上面填的名称就是它在服务器上的工作空间名；其它机器注册同一份代码时会归进来。").
		FontSize(10.5).TextColor(t.TextMuted)
	if len(group.Members) > 0 {
		ui.Text(c, "各机器上的目录（本机用上面的目录，其它机器在这里改并保存）：").
			FontSize(10.5).TextColor(t.TextMuted).Padding(4, 0)
		for _, member := range group.Members {
			a.workspaceMemberDirectories(c, member)
		}
	}
	targets := workspaceMergeTargets(s.groups, group)
	if len(targets) == 0 {
		return
	}
	ui.Text(c, "合并到已有工作空间：").FontSize(10.5).TextColor(t.TextMuted).Padding(4, 0)
	for _, target := range targets {
		target := target
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Padding(6, 8).Radius(6).
			Background(tint(t.Text, 0.03)).Children(func() {
			ui.Column(c).Grow(1).Gap(1).Children(func() {
				name := target.Name
				if name == "" {
					name = target.ID
				}
				ui.Text(c, name).FontSize(11.5).FontWeight(600).SingleLine()
				ui.Text(c, groupMembers(target, localMachineName(s))).FontSize(10.5).
					TextColor(t.TextMuted).SingleLine().Tooltip(groupMemberPaths(target))
			})
			if ui.Button(c, "合并").Disabled(s.wsSaving).Clicked() {
				a.mergeWorkspaceInto(group.ID, target.ID)
			}
		})
	}
}

func workspaceMappingOptions(groups []source.WorkspaceGroup, target *source.WorkspaceGroup) []pickSection {
	occupied := make(map[string]bool, len(target.Members))
	for _, member := range target.Members {
		occupied[member.Machine] = true
	}
	byMachine := map[string][]pickOption{}
	for _, group := range groups {
		if group.ID == target.ID {
			continue
		}
		for _, member := range group.Members {
			paths := member.AllPaths()
			if member.Machine == "" || occupied[member.Machine] || len(paths) == 0 {
				continue
			}
			label := member.Name
			if label == "" {
				label = shortPath(paths[0])
			}
			key := group.ID + "\x00" + member.Machine + "\x00" + member.Key
			byMachine[member.Machine] = append(byMachine[member.Machine], pickOption{
				label: label, note: shortPath(paths[0]), tip: strings.Join(paths, "\n"), value: key,
			})
		}
	}
	machines := make([]string, 0, len(byMachine))
	for machine := range byMachine {
		machines = append(machines, machine)
	}
	slices.Sort(machines)
	sections := make([]pickSection, 0, len(machines))
	for _, machine := range machines {
		sections = append(sections, pickSection{title: machine, options: byMachine[machine]})
	}
	return sections
}

func (a *App) openHandoffMapping(form *linkedCreateForm) {
	a.openSettings()
	a.settings.tab, a.settings.returnHandoff = 1, form
	a.showHandoffMapping(form)
}

func (a *App) showHandoffMapping(form *linkedCreateForm) {
	if form.scope != nil && a.workspaceGroup(form.scope.Group) != nil {
		a.settings.wsMappingGroup, a.settings.wsMappingOpen = form.scope.Group, true
	}
}

func (a *App) workspaceMappingDialog(c *ui.Context) {
	s := a.settings
	if !s.wsMappingOpen {
		return
	}
	group := a.workspaceGroup(s.wsMappingGroup)
	if group == nil {
		s.wsMappingOpen = false
		return
	}
	ui.Modal(c, &s.wsMappingOpen, func() {
		ui.Text(c, "目录映射 · "+group.Name).FontSize(15).FontWeight(600).SingleLine()
		ui.Text(c, "每个环境使用自己的目录，并读取此工作空间的共享规则。").
			FontSize(10.5).TextColor(c.Theme().TextMuted)
		for _, member := range group.Members {
			a.workspaceMemberDirectories(c, member)
			if member.Mapped && ui.Button(c, "恢复 "+member.Machine+" 的自动分组").Disabled(s.wsSaving).Clicked() {
				a.saveWorkspaceMapping(store.WorkspaceMapping{Machine: member.Machine, Key: member.Key, From: group.ID})
			}
		}
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			sections := workspaceMappingOptions(s.groups, group)
			if len(sections) > 0 && !s.wsSaving {
				a.pickChip(c, "workspace-mapping", "添加环境目录…", "选择该环境已登记的工作空间",
					pickSpec{search: true, placeholder: "搜索已登记的工作空间", min: 220, max: 400, sections: sections}, func(value string) {
						parts := strings.SplitN(value, "\x00", 3)
						if len(parts) == 3 {
							a.saveWorkspaceMapping(store.WorkspaceMapping{From: parts[0], Machine: parts[1], Key: parts[2], To: group.ID})
						}
					})
			} else if s.wsSaving {
				ui.Text(c, "正在保存映射…").FontSize(11)
			} else {
				ui.Text(c, "没有可添加的已登记环境目录").FontSize(11).TextColor(c.Theme().TextMuted)
			}
			ui.Spacer(c)
			if ui.Button(c, "完成").Disabled(s.wsSaving).Clicked() {
				s.wsMappingOpen = false
			}
		})
		if s.wsErr != "" {
			ui.Text(c, s.wsErr).FontSize(11).TextColor(c.Theme().Danger).SingleLine().Tooltip(s.wsErr)
		}
	})
}

func (a *App) saveWorkspaceMapping(req store.WorkspaceMapping) {
	s := a.settings
	if s == nil || s.wsSaving {
		return
	}
	s.wsSaving, s.wsErr = true, ""
	a.background(func() {
		err := a.src.SetWorkspaceMapping(context.Background(), req)
		groups, readErr := a.src.WorkspaceGroups(context.Background())
		workspaces, workspaceErr := a.src.Workspaces(context.Background())
		a.onMain(func() {
			if a.settings != s {
				return
			}
			s.wsSaving = false
			if readErr == nil {
				s.groups = groups
			}
			if err != nil {
				s.wsErr = err.Error()
			} else if readErr != nil {
				s.wsErr = readErr.Error()
			}
			if workspaceErr == nil {
				s.workspaces = workspaces
				a.setWorkspaces(workspaces)
			}
			if readErr == nil {
				a.setWorkspaceGroups(groups)
			}
			a.invalidate()
		})
	})
}

// wsRemoteDirs is one other machine's directory list inside the edit dialog.
// The paths live here while the dialog is open; saving sends them to the daemon
// on that machine, which owns its registry.
type wsRemoteDirs struct {
	paths []string
	busy  bool
	err   string
}

// workspaceMemberDirectories draws one member of a multi-machine workspace. The
// local machine edits the list above the checkbox; another machine's list is
// saved on that machine.
func (a *App) workspaceMemberDirectories(c *ui.Context, member store.WorkspaceRef) {
	s := a.settings
	t := c.Theme()
	name := member.Name
	if name == "" {
		name = member.Key
	}
	machine := member.Machine
	if machine == "" {
		machine = "未知机器"
	}
	if member.Machine == "" || a.isLocalWorkspaceRef(member) {
		paths := member.AllPaths()
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Padding(4, 0).Children(func() {
			ui.Text(c, "本机 · "+name).FontSize(10.5).FontWeight(600).SingleLine()
			ui.Text(c, strings.Join(paths, "   ")).FontSize(10.5).TextColor(t.TextMuted).
				SingleLine().Tooltip(strings.Join(paths, "\n"))
		})
		return
	}
	editor := a.remoteWorkspaceDirs(member)
	ui.Column(c).FillWidth().Gap(6).Padding(8, 10).Radius(8).
		Background(tint(t.Text, 0.03)).Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, machine+" · "+name).FontSize(11).FontWeight(600).SingleLine()
			ui.Spacer(c)
			if ui.Button(c, "保存").Disabled(editor.busy || s.wsSaving).Clicked() {
				a.saveRemoteWorkspaceDirs(member, editor)
			}
		})
		a.remoteDirectoryInputs(c, editor)
		if editor.err != "" {
			ui.Text(c, editor.err).FontSize(10.5).TextColor(t.Danger).SingleLine().Tooltip(editor.err)
		}
	})
}

// isLocalWorkspaceRef reports whether a server member is the workspace being
// edited. The machine name settles it; before the machine list loads, the
// registry key is the fallback.
func (a *App) isLocalWorkspaceRef(member store.WorkspaceRef) bool {
	s := a.settings
	if local := localMachineName(s); local != "" {
		return member.Machine == local
	}
	for _, w := range s.workspaces {
		if w.Name == member.Name && w.ID == member.Key {
			return true
		}
	}
	return false
}

func (a *App) remoteWorkspaceDirs(member store.WorkspaceRef) *wsRemoteDirs {
	s := a.settings
	key := member.Machine + "\x00" + member.Key
	if s.wsRemote == nil {
		s.wsRemote = map[string]*wsRemoteDirs{}
	}
	editor := s.wsRemote[key]
	if editor == nil {
		editor = &wsRemoteDirs{paths: member.AllPaths()}
		if len(editor.paths) == 0 {
			editor.paths = []string{""}
		}
		s.wsRemote[key] = editor
	}
	return editor
}

// remoteDirectoryInputs edits another machine's directories. There is no
// directory picker: a dialog on this machine would choose this machine's paths.
func (a *App) remoteDirectoryInputs(c *ui.Context, editor *wsRemoteDirs) {
	list := editor.paths
	if len(list) == 0 {
		list = []string{""}
		editor.paths = list
	}
	remove := -1
	for i := range list {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			label := "目录"
			if i == 0 {
				label = "默认目录"
			}
			ui.Text(c, label).FontSize(10.5).Width(56)
			ui.TextInput(c, &list[i]).Placeholder("/路径").Grow(1).Disabled(editor.busy)
			if ui.Button(c, "移除").Disabled(editor.busy || len(list) == 1).Clicked() {
				remove = i
			}
		})
	}
	if remove >= 0 {
		editor.paths = slices.Delete(list, remove, remove+1)
	}
	if ui.Button(c, "添加目录").Disabled(editor.busy).Clicked() {
		editor.paths = append(list, "")
	}
}

func (a *App) saveRemoteWorkspaceDirs(member store.WorkspaceRef, editor *wsRemoteDirs) {
	s := a.settings
	if s == nil || editor.busy {
		return
	}
	name := member.Name
	if name == "" {
		name = member.Key
	}
	paths := slices.Clone(editor.paths)
	for i := range paths {
		paths[i] = strings.TrimSpace(paths[i])
	}
	paths = slices.DeleteFunc(paths, func(path string) bool { return path == "" })
	if len(paths) == 0 {
		editor.err = "请添加至少一个目录"
		return
	}
	editor.busy, editor.err = true, ""
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		err := a.src.SaveWorkspaceDirectories(context.Background(), daemonapi.FleetWorkspaceDirectories{
			Machine: member.Machine, Name: name, Paths: paths,
		})
		a.onMain(func() {
			if a.settings != s {
				return
			}
			editor.busy = false
			if err != nil {
				editor.err = "保存失败: " + err.Error()
			} else {
				editor.paths = paths
				a.loadWorkspaceGroups()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// saveWorkspaceEdit sends the name, the directories, and, when the switch is
// on, the server name in one go. A rename that succeeds but a later step that
// fails is reported as that step's error; the name is already what it says.
func (a *App) saveWorkspaceEdit() {
	s := a.settings
	if s == nil || s.wsSaving {
		return
	}
	old := s.wsEdit
	name := strings.TrimSpace(s.wsEditName)
	group, multi := s.wsEditGroup, s.wsEditMulti
	paths := slices.Clone(s.wsEditPaths)
	for i := range paths {
		paths[i] = strings.TrimSpace(paths[i])
	}
	paths = slices.DeleteFunc(paths, func(path string) bool { return path == "" })
	if name == "" {
		s.wsErr = "名称不能为空"
		return
	}
	if len(paths) == 0 {
		s.wsErr = "请添加至少一个目录"
		return
	}
	// A partial save is durable. Resume from its actual name and only
	// write directories again when the user has changed them.
	savedPaths := slices.Clone(s.wsSavedPaths)
	accepted := old
	s.wsSaving, s.wsErr = true, ""
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx := context.Background()
		fail := func(prefix string, err error) {
			a.onMain(func() {
				if a.settings != s {
					return
				}
				s.wsSaving = false
				s.wsErr = prefix + err.Error()
				if accepted != old || !slices.Equal(savedPaths, s.wsSavedPaths) {
					s.wsRenamed = s.wsRenamed || accepted != old
					s.wsEdit, s.wsSavedPaths = accepted, savedPaths
					a.reloadWorkspaces()
					a.reloadList()
					a.reloadSettings()
				}
				if a.win != nil {
					a.win.Invalidate()
				}
			})
		}
		if name != old {
			if err := a.src.RenameWorkspace(ctx, old, name); err != nil {
				fail("重命名失败: ", err)
				return
			}
			accepted = name
		}
		if !slices.Equal(paths, savedPaths) {
			if err := a.src.SaveWorkspaceDirectories(ctx, daemonapi.FleetWorkspaceDirectories{Name: name, Paths: paths}); err != nil {
				fail("保存目录失败: ", err)
				return
			}
			savedPaths = paths
		}
		if multi && group != "" {
			if _, err := a.src.MergeWorkspaces(ctx, []string{group}, name); err != nil {
				fail("设置多机器失败: ", err)
				return
			}
		}
		a.onMain(func() {
			if a.settings != s {
				return
			}
			s.wsSaving = false
			s.wsEditOpen = false
			a.reloadWorkspaces()
			a.reloadList()
			a.reloadSettings()
			a.loadWorkspaceGroups()
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// mergeWorkspaceInto folds this workspace's server group into another one.
// The rows keep their names; the server group becomes the target.
func (a *App) mergeWorkspaceInto(group, target string) {
	s := a.settings
	if s == nil || s.wsSaving {
		return
	}
	s.wsSaving, s.wsErr = true, ""
	go func() {
		_, err := a.src.MergeWorkspaces(context.Background(), []string{group, target}, "")
		a.onMain(func() {
			if a.settings != s {
				return
			}
			s.wsSaving = false
			if err != nil {
				s.wsErr = "合并失败: " + err.Error()
			} else {
				s.wsEditOpen = false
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

// workspaceMergeTargets returns the server workspaces this one can join: the
// same git address, and not itself.
func workspaceMergeTargets(groups []source.WorkspaceGroup, mine *source.WorkspaceGroup) []source.WorkspaceGroup {
	out := make([]source.WorkspaceGroup, 0, len(groups))
	for _, g := range groups {
		if g.ID == mine.ID || g.Repo != mine.Repo {
			continue
		}
		out = append(out, g)
	}
	return out
}

// remoteMembers labels the members that are not on this machine.
func remoteMembers(g *source.WorkspaceGroup, local string) []string {
	if g == nil {
		return nil
	}
	var out []string
	for _, m := range g.Members {
		if m.Machine != "" && m.Machine == local {
			continue
		}
		name := m.Name
		if name == "" {
			name = m.Key
		}
		machine := m.Machine
		if machine == "" {
			machine = "未知机器"
		}
		out = append(out, machine+" · "+name)
	}
	return out
}

func moreButton(c *ui.Context) ui.Element {
	t := c.Theme()
	more := ui.Row(c).Width(20).Height(20).Radius(5).Shrink(0).
		Justify(ui.Center).AlignItems(ui.Center).Tooltip("更多操作")
	if more.Hovered() {
		more.Background(t.SurfaceHover)
	}
	more.Children(func() {
		ui.Icon(c, moreMark).Size(12, 12).TextColor(t.TextMuted)
	})
	return more
}

// workspaceIcon is a quiet row action: a small icon with a tooltip. The text
// buttons it replaces made occasional actions look like the point of the row.
func workspaceIcon(c *ui.Context, mark *ui.SVG, tip string, color ui.Color, enabled bool, run func()) {
	t := c.Theme()
	if !enabled {
		color = tint(t.TextMuted, 0.35)
	}
	btn := ui.ButtonBase(c).Label(tip).Disabled(!enabled).Width(22).Height(24).Radius(5).Shrink(0).
		Justify(ui.Center).AlignItems(ui.Center).Tooltip(tip)
	if enabled && btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		ui.Icon(c, mark).Size(12, 12).TextColor(color)
	})
	if enabled && btn.Clicked() {
		run()
	}
}

func localMachineName(s *settingsState) string {
	for _, m := range s.machines {
		if m.Local {
			return m.Name
		}
	}
	return ""
}

func groupMembers(g source.WorkspaceGroup, local string) string {
	labels := make([]string, 0, len(g.Members))
	for _, m := range g.Members {
		name := m.Name
		if name == "" {
			name = m.Key
		}
		machine := m.Machine
		if machine == "" {
			machine = "未知机器"
		} else if machine == local {
			machine = "本机"
		}
		labels = append(labels, machine+" · "+name)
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

func (a *App) workspaceDirectoryInputs(c *ui.Context, s *settingsState, paths *[]string, local bool) {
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
		if local && ui.Button(c, "选择目录…").Disabled(s.wsSaving).Clicked() {
			a.pickSettingsWorkspaceDirs(s, paths)
		}
	})
}

func (a *App) pickSettingsWorkspaceDirs(s *settingsState, target *[]string) {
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
			if a.settings != s || s.wsSaving || target == &s.wsEditPaths && !s.wsEditOpen ||
				target == &s.wsPaths && (!s.wsCreateOpen || s.wsCreateMachine != "") {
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

func (a *App) saveWorkspaceDirectories(s *settingsState) {
	name := strings.TrimSpace(s.wsName)
	paths := slices.Clone(s.wsPaths)
	if name == "" {
		s.wsErr = "名称不能为空"
		return
	}
	for i := range paths {
		paths[i] = strings.TrimSpace(paths[i])
	}
	paths = slices.DeleteFunc(paths, func(path string) bool { return path == "" })
	if len(paths) == 0 {
		s.wsErr = "请添加至少一个目录"
		return
	}
	machine := s.wsCreateMachine
	if machine != "" {
		for _, path := range paths {
			if !filepath.IsAbs(path) {
				s.wsErr = "请输入远端机器上的绝对路径"
				return
			}
		}
		for _, target := range s.machines {
			if target.Name == machine && !target.Online {
				s.wsErr = machine + " 已离线"
				return
			}
		}
	}
	req := daemonapi.FleetWorkspaceDirectories{
		Name: name, Paths: paths, Create: true, Machine: machine, CreateMissing: machine != "" && s.wsCreateMissing,
	}
	s.wsSaving, s.wsErr = true, ""
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		err := a.src.SaveWorkspaceDirectories(context.Background(), req)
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
				s.wsErr = "创建工作空间失败: " + err.Error()
			} else {
				s.wsCreateOpen = false
				s.wsName, s.wsPaths = "", nil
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
