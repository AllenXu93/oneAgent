package view

import (
	"fmt"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

// A native project name is authoritative even when its folder happens to be
// registered under a different name in oneAgent's workspace registry.
func (a *App) groupLabel(n *tree.Node) (label, workspace string) {
	if n.Project {
		return n.Name, ""
	}
	if n.Workspace {
		return n.Name, n.Name
	}
	if name := a.workspaceAt(n.Path); name != "" {
		return name, name
	}
	return n.Name, ""
}

// openGroupChat prepares a new conversation only. Existing sends, forks and
// terminal attachment continue to use the session's own CWD.
func (a *App) openGroupChat(n *tree.Node) {
	path := n.ActionPath()
	if path == "" || (nodeRemote(n) && nodeMachine(n) == "") {
		return
	}
	a.openNewChatMachine(path, nodeMachine(n))
	if n.Project {
		// A provider project is not a oneAgent workspace registration.
		a.newChat.Workspace, a.newChat.workspacePath = noWorkspace, ""
		a.syncNewChat(a.newChat)
	}
}

// Project membership comes from the provider. These actions must never rename
// or remove a oneAgent workspace which happens to have the same path.
func (a *App) projectMenu(m *ui.Menu, n *tree.Node, keys []string) {
	if path := n.ProjectPath; path != "" {
		if !nodeRemote(n) || nodeMachine(n) != "" {
			label := "在项目目录新对话"
			if machine := nodeMachine(n); machine != "" {
				label = "在 " + machine + " 项目目录新对话"
			}
			if m.Item(label).Chosen() {
				a.openGroupChat(n)
			}
		}
		if m.Item("复制项目路径").Chosen() {
			copyText(path)
		}
		if !nodeRemote(n) && m.Item("在 Finder 中显示项目").Chosen() {
			revealPath(path)
		}
		// A native project row stands where its directory would be, so the
		// workspace registration a directory row offers has to be here too.
		if nodeMachine(n) == "" && !nodeRemote(n) {
			if n.ProjectID != "" {
				if m.Item("转为 oneAgent 工作空间").Chosen() {
					a.convertProjectToWorkspace(n)
				}
			} else if a.workspaceAt(path) == "" {
				if m.Item("设为 workspace…").Chosen() {
					a.beginWorkspaceCreate(path)
				}
			}
		}
		if len(keys) > 0 {
			m.Separator()
		}
	}
	if len(keys) > 0 && m.Item(fmt.Sprintf("归档此项目的 %d 个会话", len(keys))).Chosen() {
		a.archiveSessions(keys)
	}
}
