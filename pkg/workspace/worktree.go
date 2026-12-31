//go:build darwin || linux

package workspace

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func shortHash(id string) string {
	sum := sha256.Sum256([]byte(id))
	return fmt.Sprintf("%x", sum[:6])
}

// WorktreeInfo describes one git worktree associated with a workspace.
type WorktreeInfo struct {
	Path    string `json:"path"`
	Branch  string `json:"branch,omitempty"`
	Head    string `json:"head,omitempty"`
	Dirty   bool   `json:"dirty"`
	Managed bool   `json:"managed"`
}

// CreateWorktree makes a git worktree of the workspace in root/<shortHash(w.ID)>/name
// and returns its path. It reuses the worktree if it already exists (checking both
// the ID-hashed path and the legacy name-based path for backward compatibility).
// The branch is named after the worktree, and is created from HEAD when it does not exist.
func (w Workspace) CreateWorktree(root, name string) (string, error) {
	if w.Kind != KindGit {
		return "", fmt.Errorf("workspace %q is a directory, not a git repository; --worktree needs one", w.Name)
	}
	return CreateWorktreeAt(w.Path, root, w.ID, w.Name, name)
}

// CreateWorktreeAt makes or reuses a git worktree for repoPath under
// root/<shortHash(key)>/name, also checking legacy root/<legacyKey>/name for reuse.
func CreateWorktreeAt(repoPath, root, key, legacyKey, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("--worktree needs a name")
	}
	top, err := gitOutput(repoPath, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("%q is not a git repository; --worktree needs one", repoPath)
	}
	if key == "" {
		key = filepath.Clean(top)
	}
	path := filepath.Join(root, shortHash(key), name)
	if wtTop, err := gitOutput(path, "rev-parse", "--show-toplevel"); err == nil && samePath(wtTop, path) {
		return path, nil
	}
	if legacyKey != "" {
		legacyPath := filepath.Join(root, legacyKey, name)
		if wtTop, err := gitOutput(legacyPath, "rev-parse", "--show-toplevel"); err == nil && samePath(wtTop, legacyPath) {
			return legacyPath, nil
		}
	}
	// If any existing worktree (including the main checkout or a sibling worktree)
	// already has this branch checked out, reuse it so all linked sessions targeting
	// the same branch stay in one worktree instead of failing git worktree add.
	if existing, err := ListWorktreeRefs(top); err == nil {
		for _, info := range existing {
			if info.Branch == name && info.Path != "" {
				return info.Path, nil
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	if _, err := gitOutput(top, "show-ref", "--verify", "--quiet", "refs/heads/"+name); err == nil {
		if _, err = gitOutput(top, "worktree", "add", path, name); err != nil {
			return "", err
		}
		return path, nil
	}
	if _, err := gitOutput(top, "worktree", "add", "-b", name, path); err != nil {
		return "", err
	}
	return path, nil
}

// ListWorktrees lists git worktrees for repoPath. If managedRoot is non-empty,
// worktrees located under managedRoot are marked Managed=true.
func ListWorktrees(repoPath, managedRoot string) ([]WorktreeInfo, error) {
	list, err := ListWorktreeRefs(repoPath)
	if err != nil {
		return nil, err
	}
	for i := range list {
		cur := &list[i]
		if managedRoot != "" {
			cur.Managed = underDir(canonPath(cur.Path), canonPath(managedRoot))
		}
		if status, err := gitOutput(cur.Path, "status", "--porcelain"); err == nil && strings.TrimSpace(status) != "" {
			cur.Dirty = true
		}
	}
	return list, nil
}

// ListWorktreeRefs lists each worktree's path, branch and HEAD.
func ListWorktreeRefs(repoPath string) ([]WorktreeInfo, error) {
	out, err := gitOutput(repoPath, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var list []WorktreeInfo
	var cur *WorktreeInfo
	flush := func() {
		if cur == nil || cur.Path == "" {
			return
		}
		list = append(list, *cur)
		cur = nil
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur = &WorktreeInfo{Path: strings.TrimSpace(strings.TrimPrefix(line, "worktree "))}
		case cur != nil && strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimSpace(strings.TrimPrefix(line, "HEAD "))
		case cur != nil && strings.HasPrefix(line, "branch "):
			ref := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			cur.Branch = strings.TrimPrefix(ref, "refs/heads/")
		}
	}
	flush()
	return list, nil
}

// RemoveWorktree removes worktreePath from repoPath. When force is false, it
// checks `git status --porcelain` first and refuses to remove a dirty worktree.
func RemoveWorktree(repoPath, worktreePath string, force bool) error {
	if strings.TrimSpace(worktreePath) == "" {
		return errors.New("worktree path cannot be empty")
	}
	if !force {
		status, err := gitOutput(worktreePath, "status", "--porcelain")
		if err != nil {
			return fmt.Errorf("check worktree status %q: %w", worktreePath, err)
		}
		if strings.TrimSpace(status) != "" {
			return fmt.Errorf("worktree %q has uncommitted changes; commit or discard them before removing", worktreePath)
		}
	}
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, worktreePath)
	_, err := gitOutput(repoPath, args...)
	return err
}

// samePath reports whether two paths name the same directory, following symlinks that
// exist. A path that cannot be resolved is compared as written.
func samePath(a, b string) bool {
	return canonPath(a) == canonPath(b)
}

func canonPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}
