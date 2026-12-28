//go:build darwin || linux

package workspace

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// GitRemote returns the normalized git remote URL for path, or empty if none.
func GitRemote(path string) string {
	return gitRemote(path)
}

func inspectDirectory(path string, repositoryRoot bool) (Directory, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Directory{}, err
	}
	// Store the real path, so a session's cwd compares the same way whether or not
	// the user reached it through a symlink.
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	info, err := os.Stat(abs)
	if err != nil {
		return Directory{}, err
	}
	if !info.IsDir() {
		return Directory{}, fmt.Errorf("workspace %q must be a directory", abs)
	}
	dir := inspect(abs)
	if !repositoryRoot && dir.Path != abs {
		return Directory{Path: abs}, nil
	}
	return dir, nil
}

// inspect describes a directory. For a git repository Path is the worktree root and
// Repo the main repository root, which every linked worktree shares.
func inspect(path string) Directory {
	top, err := gitOutput(path, "rev-parse", "--show-toplevel")
	if err != nil {
		return Directory{Path: path}
	}
	w := Directory{Path: filepath.Clean(top), Repo: filepath.Clean(top)}
	common, err := gitOutput(path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		common, err = gitOutput(path, "rev-parse", "--git-common-dir")
		if err == nil && !filepath.IsAbs(common) {
			common = filepath.Join(path, common)
		}
	}
	if err == nil && filepath.Base(common) == ".git" {
		w.Repo = filepath.Clean(filepath.Dir(common))
	}
	return w
}

// gitRemote returns the first configured remote in a normalized form. origin is
// preferred, so a machine with several remotes still agrees with the others.
func gitRemote(path string) string {
	if out, err := gitOutput(path, "remote", "get-url", "origin"); err == nil {
		if remote := normalizeRemote(out); remote != "" {
			return remote
		}
	}
	out, err := gitOutput(path, "remote")
	if err != nil {
		return ""
	}
	for _, name := range strings.Fields(out) {
		url, err := gitOutput(path, "remote", "get-url", name)
		if err != nil {
			continue
		}
		if remote := normalizeRemote(url); remote != "" {
			return remote
		}
	}
	return ""
}

// normalizeRemote turns the ways git writes a repository's address into one
// value: host and path, without a scheme, user, port, leading slash or .git
// suffix. An https clone, an ssh clone and a scp-like address of the same
// repository therefore match.
func normalizeRemote(remote string) string {
	remote = strings.TrimSpace(remote)
	if remote == "" {
		return ""
	}
	var host, repoPath string
	if strings.Contains(remote, "://") {
		parsed, err := url.Parse(remote)
		if err != nil {
			return ""
		}
		if parsed.Scheme == "file" {
			return "file:" + strings.TrimSuffix(filepath.Clean(parsed.Path), ".git")
		}
		host, repoPath = parsed.Hostname(), parsed.Path
	} else if i := strings.IndexByte(remote, ':'); i > 0 {
		// The scp-like form, [user@]host:path. A Windows drive letter is not
		// relevant here: this package builds on darwin and linux only.
		host, repoPath = remote[:i], remote[i+1:]
		if at := strings.LastIndexByte(host, '@'); at >= 0 {
			host = host[at+1:]
		}
	} else {
		return "file:" + strings.TrimSuffix(filepath.Clean(remote), ".git")
	}
	host = strings.ToLower(strings.TrimSpace(host))
	repoPath = strings.Trim(strings.TrimSpace(repoPath), "/")
	repoPath = strings.TrimSuffix(repoPath, ".git")
	repoPath = strings.Trim(repoPath, "/")
	if host == "" || repoPath == "" {
		return ""
	}
	return host + "/" + repoPath
}

// linkedRoot reads only the Git pointer. Submodules have a .git file too,
// but their gitdir is not a worktree administration directory.
func linkedRoot(entry string) string {
	if entry == "" {
		return ""
	}
	info, err := os.Lstat(entry)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8192 {
		return ""
	}
	f, err := os.Open(entry)
	if err != nil {
		return ""
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 8193))
	if err != nil || len(data) > 8192 {
		return ""
	}
	target, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return ""
	}
	target = strings.TrimSpace(target)
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(entry), target)
	}
	parent := filepath.Dir(filepath.Clean(target))
	if filepath.Base(parent) == "worktrees" && filepath.Base(filepath.Dir(parent)) == ".git" {
		return filepath.Dir(filepath.Dir(parent))
	}
	return ""
}

// repoRoot resolves an ordinary checkout or a nonstandard Git layout.
func repoRoot(cwd, entry string) string {
	if entry == "" {
		return ""
	}
	// A checkout keeps .git in a directory; its parent is the root, no git call
	// needed.
	if info, err := os.Stat(entry); err == nil && info.IsDir() {
		return filepath.Dir(entry)
	}
	// A submodule or another layout: let git answer.
	// The common git directory is the repository's .git for both a checkout and
	// a worktree, so one call tells the main root.
	if common, err := gitOutput(cwd, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil {
		if filepath.Base(common) == ".git" {
			return filepath.Clean(filepath.Dir(common))
		}
	}
	// Git before 2.31 has no --path-format; ask the same question relative to
	// the directory then.
	if common, err := gitOutput(cwd, "rev-parse", "--git-common-dir"); err == nil {
		if !filepath.IsAbs(common) {
			common = filepath.Join(cwd, common)
		}
		if filepath.Base(common) == ".git" {
			return filepath.Clean(filepath.Dir(common))
		}
	}
	if top, err := gitOutput(cwd, "rev-parse", "--show-toplevel"); err == nil {
		return filepath.Clean(top)
	}
	return ""
}

// underDir reports whether cwd is dir or a directory below it.
// gitEntry returns the .git entry at cwd or one of its parents, or the empty
// string. A worktree has a .git file there, and a checkout a .git directory.
func gitEntry(cwd string) string {
	dir := filepath.Clean(cwd)
	for {
		entry := filepath.Join(dir, ".git")
		if _, err := os.Lstat(entry); err == nil {
			return entry
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func gitOutput(dir string, args ...string) (string, error) {
	full := append([]string{"-C", dir}, args...)
	out, err := exec.Command("git", full...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
