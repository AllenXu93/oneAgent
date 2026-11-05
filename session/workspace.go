//go:build darwin || linux

package session

import (
	"path/filepath"

	"github.com/AllenXu93/oneAgent/workspace"
)

// WorkspaceRegistry opens the workspaces registered on this machine. The empty
// stateDir means the default one, the same as NewManager.
func WorkspaceRegistry(dir string) (*workspace.Registry, error) {
	root, err := stateDir(dir)
	if err != nil {
		return nil, err
	}
	return workspace.Open(root)
}

// runDir resolves where a new session runs and the workspace it belongs to. A
// session started in a registered workspace's own directory without naming it still
// belongs to that workspace, so plain new and new --workspace agree.
func (m *Manager) runDir(p RunParams) (dir, name string, err error) {
	registry, err := workspace.Open(m.root)
	if err != nil {
		return "", "", err
	}
	var target workspace.Workspace
	newWorkspace := false
	switch {
	case p.CreateWorkspace != "":
		if target, err = registry.Create(p.CreateWorkspace, p.CWD); err != nil {
			return "", "", kindError{err, ErrInvalid}
		}
		newWorkspace = true
	case p.Workspace != "":
		if target, err = registry.Get(p.Workspace); err != nil {
			return "", "", kindError{err, ErrInvalid}
		}
	default:
		if dir, err = resolveDir(p.CWD); err != nil {
			return "", "", err
		}
		return dir, registry.Resolver().Name(dir), nil
	}
	dir, name = target.Path, target.Name
	if p.Worktree == "" {
		return dir, name, nil
	}
	if dir, err = target.CreateWorktree(filepath.Join(m.root, "worktrees"), p.Worktree); err != nil {
		// The workspace existed only for this run, so a worktree it cannot make must
		// not leave it registered behind.
		if newWorkspace {
			_ = registry.Remove(target.Name)
		}
		return "", "", kindError{err, ErrInvalid}
	}
	return dir, name, nil
}
