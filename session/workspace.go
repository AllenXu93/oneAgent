//go:build darwin || linux

package session

import (
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/pkg/workspace"
)

// additionalWorkspaceDirs returns all secondary root directories belonging to
// the session's workspace, excluding the session's current CWD.
func additionalWorkspaceDirs(root, wsName, cwd string) []string {
	registry, err := workspace.Open(root)
	if err != nil {
		return nil
	}
	if wsName == "" && cwd != "" {
		wsName = registry.Resolver().Name(cwd)
	}
	if wsName == "" {
		return nil
	}
	ws, err := registry.Get(wsName)
	if err != nil {
		return nil
	}
	dirs := ws.Directories()
	if len(dirs) <= 1 {
		return nil
	}
	canon := func(p string) string {
		p = filepath.Clean(p)
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return real
		}
		return p
	}
	cwdCanon := ""
	if cwd != "" {
		cwdCanon = canon(cwd)
	}
	seen := map[string]bool{}
	var out []string
	for _, d := range dirs {
		p := strings.TrimSpace(d.Path)
		if p == "" {
			continue
		}
		c := canon(p)
		if c == cwdCanon || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, p)
	}
	return out
}

// appendAdditionalDirsContext ensures multi-directory workspaces expose their
// additional root directories in RuntimeContext for CLIs such as Codex, Grok, and Pi.
func appendAdditionalDirsContext(runtimeCtx string, additionalDirs []string) string {
	if len(additionalDirs) == 0 {
		return runtimeCtx
	}
	if strings.Contains(runtimeCtx, "additional_dirs:") {
		return runtimeCtx
	}
	line := "additional_dirs: " + strings.Join(additionalDirs, ", ")
	trimmed := strings.TrimSpace(runtimeCtx)
	if trimmed == "" {
		return "[oneAgent Workspace]\n" + line
	}
	return trimmed + "\n" + line
}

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
		wsName := registry.Resolver().Name(dir)
		if p.Worktree != "" {
			key, legacyKey := "", ""
			if wsName != "" {
				if ws, getErr := registry.Get(wsName); getErr == nil {
					key, legacyKey = ws.ID, ws.Name
				}
			}
			if dir, err = workspace.CreateWorktreeAt(dir, filepath.Join(m.root, "worktrees"), key, legacyKey, p.Worktree); err != nil {
				return "", "", kindError{err, ErrInvalid}
			}
		}
		return dir, wsName, nil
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
