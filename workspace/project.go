//go:build darwin || linux

package workspace

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ProjectRoot identifies a local project without trusting a remote URL, a
// workspace name or the caller's Git environment. A worktree can share private
// state only when the main checkout also points back at this checkout.
func ProjectRoot(cwd string) (string, error) {
	path, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("not a directory: %s", path)
	}
	entry := gitEntry(path)
	if entry == "" {
		return path, nil
	}
	root := filepath.Dir(entry)
	target, ok := strings.CutPrefix(gitPointer(entry), "gitdir:")
	if !ok {
		return root, nil
	}
	target = strings.TrimSpace(target)
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	target, err = filepath.EvalSymlinks(target)
	if err != nil {
		return root, nil
	}
	parent := filepath.Dir(target)
	common := filepath.Dir(parent)
	if filepath.Base(parent) != "worktrees" || filepath.Base(common) != ".git" {
		return root, nil
	}
	back, err := filepath.EvalSymlinks(gitPointer(filepath.Join(target, "gitdir")))
	if err != nil || back != entry {
		return root, nil
	}
	return filepath.Dir(common), nil
}

func gitPointer(path string) string {
	if path == "" {
		return ""
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8192 {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 8193))
	if err != nil || len(data) > 8192 {
		return ""
	}
	return strings.TrimSpace(string(data))
}
