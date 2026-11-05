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
	switch {
	case p.CreateWorkspace != "":
		created, err := registry.Create(p.CreateWorkspace, p.CWD)
		if err != nil {
			return "", "", kindError{err, ErrInvalid}
		}
		dir, name = created.Path, created.Name
	case p.Workspace != "":
		found, err := registry.Get(p.Workspace)
		if err != nil {
			return "", "", kindError{err, ErrInvalid}
		}
		dir, name = found.Path, found.Name
	default:
		if dir, err = resolveDir(p.CWD); err != nil {
			return "", "", err
		}
		name = registry.Resolver().Name(dir)
	}
	if p.Worktree == "" {
		return dir, name, nil
	}
	found, err := registry.Get(name)
	if err != nil {
		return "", "", kindError{err, ErrInvalid}
	}
	if dir, err = found.CreateWorktree(filepath.Join(m.root, "worktrees"), p.Worktree); err != nil {
		return "", "", kindError{err, ErrInvalid}
	}
	return dir, name, nil
}
