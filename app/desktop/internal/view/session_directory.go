package view

import (
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

// canOpenSameDirChat reports whether s has enough of a place to start a
// conversation beside it: a directory, and a machine to run it on when the
// session is remote. A directory with no machine on the other side would
// silently fall back to this machine, which is not where the session lives.
func canOpenSameDirChat(s model.Session) bool {
	if strings.TrimSpace(s.CWD) == "" {
		return false
	}
	return !s.Remote || strings.TrimSpace(s.Machine) != ""
}

// canOpenSameDirChat is the same check for callers that already hold the
// window, as the row menus do.
func (a *App) canOpenSameDirChat(s model.Session) bool {
	return canOpenSameDirChat(s)
}

// openSameDirChat opens an independent, empty new-conversation page at the
// session's own directory. It deliberately carries only the source's engine,
// model and effort: no task, fork, transcript or draft follows it, and the
// source session's own draft is left where it is. The directory is never
// widened to a workspace root or moved to this machine.
func (a *App) openSameDirChat(s model.Session) {
	if !canOpenSameDirChat(s) {
		return
	}
	machine := ""
	if s.Remote {
		machine = strings.TrimSpace(s.Machine)
	}
	a.openNewChatMachine(s.CWD, machine)
	nc := a.newChat
	if nc == nil {
		return
	}
	// Reuse the source's CLI and its last choices where the target's catalog
	// still offers them; syncNewChat clears either when it does not.
	nc.Engine, nc.Model, nc.Effort = s.Engine, s.Model, s.Effort
	nc.ServiceTier = a.src.AgentDefaults(machine, s.Engine).ServiceTier
	nc.preserveSettings = true
	nc.Draft, nc.Attachments = "", nil
	nc.taskSource, nc.follow = model.Session{}, false
	nc.forkKey, nc.forkFrom = "", ""

	// Ownership comes from the directory itself, never from the row's manual
	// workspace override. A directory below a registered workspace keeps that
	// workspace as its group while the conversation still starts exactly here.
	nc.Workspace, nc.workspacePath, nc.workspaceAuto = noWorkspace, "", false
	if machine == "" {
		if name, ok := a.sessionDirectoryWorkspace(nc.Dir); ok {
			nc.Workspace, nc.workspacePath, nc.workspaceAuto = name, nc.Dir, true
		}
	}
	// The first message carries the exact directory and no redirect fields.
	// The automatic workspace above is only how the card labels the place.
	nc.sameDir = true
	nc.UseWorktree, nc.Worktree, nc.CreateWorkspace = false, "", ""
	a.sendErr = ""
	a.syncNewChat(nc)
	a.invalidate()
}

// sessionDirectoryWorkspace finds the registered workspace that owns dir,
// taking the deepest registered directory as the tree does. It ignores the
// session's manual workspace fields on purpose: the same directory always
// belongs to the same workspace.
func (a *App) sessionDirectoryWorkspace(dir string) (string, bool) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return "", false
	}
	if name := a.workspaceAt(dir); name != "" {
		return name, true
	}
	best, bestLen := "", 0
	for _, w := range a.workspaces {
		if strings.TrimSpace(w.Name) == "" {
			continue
		}
		for _, root := range w.Directories() {
			root = strings.TrimSpace(root)
			if root == "" {
				continue
			}
			root = filepath.Clean(root)
			if !store.UnderDir(dir, root) {
				continue
			}
			if len(root) > bestLen {
				best, bestLen = w.Name, len(root)
			}
		}
	}
	return best, best != ""
}

// workspaceOwns reports whether dir is at or below one of the workspace's
// registered directories.
func (a *App) workspaceOwns(name, dir string) bool {
	name, dir = strings.TrimSpace(name), strings.TrimSpace(dir)
	if name == "" || name == noWorkspace || dir == "" {
		return false
	}
	for _, w := range a.workspaces {
		if w.Name != name {
			continue
		}
		for _, root := range w.Directories() {
			root = strings.TrimSpace(root)
			if root != "" && store.UnderDir(dir, filepath.Clean(root)) {
				return true
			}
		}
	}
	return false
}

// sessionDirectoryTrigger makes the header's existing location name a menu
// without adding a button or a taller line. The menu button consumes the
// press before the header's drag strip does, so it neither starts a window
// drag nor disturbs the toolbar beside it.
func (a *App) sessionDirectoryTrigger(c *ui.Context, s model.Session, prefix string, iconOnly bool) {
	t := c.Theme()
	btn := ui.Row(c).Height(20).Padding(0, 3).Radius(5).AlignItems(ui.Center).
		Label(prefix).Tooltip(s.CWD)
	if btn.Hovered() {
		btn.Background(tint(t.Text, 0.06))
	}
	btn.Children(func() {
		if iconOnly {
			ui.Icon(c, chevronDownMark).Size(12, 12).TextColor(t.TextMuted)
		} else {
			ui.Text(c, prefix).MaxWidth(110).FontSize(12).TextColor(t.TextMuted).SingleLine()
		}
	})
	btn.PopoverMenuButton(func(m *ui.Menu) {
		a.sessionDirectoryMenu(m, s)
	})
}

// sessionDirectoryMenu shows where the conversation lives and the actions
// that start from that same place. The manual workspace commands stay in the
// sidebar's session menu; this one only reads the true directory and machine.
func (a *App) sessionDirectoryMenu(m *ui.Menu, s model.Session) {
	m.MaxWidth(440)
	if dir := s.CWD; strings.TrimSpace(dir) != "" {
		m.Item(dir).Disabled(true).Tooltip("工作目录")
	} else {
		m.Item("目录未上报").Disabled(true)
	}
	machine := "本机"
	if s.Remote {
		machine = strings.TrimSpace(s.Machine)
		if machine == "" {
			machine = "未知机器"
		}
	}
	m.Item(machine).Disabled(true).Tooltip("运行机器")
	m.Separator()

	same := m.Item("在同目录新建对话").Tooltip(s.CWD)
	same.Disabled(!canOpenSameDirChat(s))
	if same.Chosen() {
		a.openSameDirChat(s)
	}
	if m.Item("在工作空间中定位").Chosen() {
		a.locateSessionWorkspace(s)
	}
	dir := strings.TrimSpace(s.CWD)
	copyItem := m.Item("复制工作目录")
	copyItem.Disabled(dir == "")
	if copyItem.Chosen() {
		copyText(s.CWD)
	}
	if !s.Remote {
		finder := m.Item("在本机 Finder 中显示")
		finder.Disabled(dir == "")
		if finder.Chosen() {
			revealPath(localWorkingDir(s.CWD))
		}
	}
}
