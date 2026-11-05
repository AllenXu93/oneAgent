//go:build darwin || linux

// Package workspace keeps the named directories a machine works in. A workspace is
// either a plain directory or a git repository; a repository entered through one of
// its worktrees is still the same workspace.
package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// FileName is the registry's name inside the state directory.
const FileName = "workspaces.json"

// Version is the format of the registry file. A reader refuses a higher one.
const Version = 1

// Kinds of workspace.
const (
	KindDir = "dir"
	KindGit = "git"
)

// Workspace is one named place to work. Path is the directory a session starts in;
// for a git workspace it is the repository (or worktree) root. Repo is the main
// repository root shared by every worktree, so sessions in another worktree still
// belong to this workspace.
type Workspace struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	Kind    string    `json:"kind"`
	Repo    string    `json:"repo,omitempty"`
	Created time.Time `json:"created_at"`
}

// Registry is the workspaces on this machine, stored in the state directory.
type Registry struct {
	path    string
	entries []Workspace
}

type file struct {
	Version    int         `json:"version"`
	Workspaces []Workspace `json:"workspaces"`
}

// Open reads the registry in stateDir. A missing file is an empty registry.
func Open(stateDir string) (*Registry, error) {
	r := &Registry{path: filepath.Join(stateDir, FileName)}
	data, err := os.ReadFile(r.path)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	var saved file
	if err = json.Unmarshal(data, &saved); err != nil {
		return nil, fmt.Errorf("read %s: %w", r.path, err)
	}
	if saved.Version > Version {
		return nil, fmt.Errorf("workspace file version %d is newer than this oneagent supports (%d)", saved.Version, Version)
	}
	r.entries = saved.Workspaces
	return r, nil
}

// List returns the workspaces in the order they were created.
func (r *Registry) List() []Workspace {
	out := make([]Workspace, len(r.entries))
	copy(out, r.entries)
	return out
}

// Get returns the workspace with this name.
func (r *Registry) Get(name string) (Workspace, error) {
	for _, w := range r.entries {
		if w.Name == name {
			return w, nil
		}
	}
	return Workspace{}, fmt.Errorf("unknown workspace %q; run oneagent workspace list", name)
}

// Create registers name at path. A path inside a git repository becomes a git
// workspace: Path is the repository root and Repo the main root shared by worktrees.
// An empty path means the current directory.
func (r *Registry) Create(name, path string) (Workspace, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Workspace{}, errors.New("workspace name cannot be empty")
	}
	if strings.ContainsAny(name, `/\`) {
		return Workspace{}, fmt.Errorf("workspace name %q cannot contain a path separator", name)
	}
	if _, err := r.Get(name); err == nil {
		return Workspace{}, fmt.Errorf("workspace %q already exists", name)
	}
	if path == "" {
		path = "."
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return Workspace{}, err
	}
	// Store the real path, so a session's cwd compares the same way whether or not
	// the user reached it through a symlink.
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	info, err := os.Stat(abs)
	if err != nil {
		return Workspace{}, err
	}
	if !info.IsDir() {
		return Workspace{}, fmt.Errorf("workspace %q must be a directory", abs)
	}
	w := inspect(abs)
	w.Name = name
	w.Created = time.Now().UTC()
	for _, existing := range r.entries {
		if existing.Kind == KindGit && w.Kind == KindGit && existing.Repo != "" && existing.Repo == w.Repo {
			return Workspace{}, fmt.Errorf("%s is already workspace %q", w.Path, existing.Name)
		}
		if existing.Path == w.Path {
			return Workspace{}, fmt.Errorf("%s is already workspace %q", w.Path, existing.Name)
		}
	}
	r.entries = append(r.entries, w)
	if err = r.save(); err != nil {
		r.entries = r.entries[:len(r.entries)-1]
		return Workspace{}, err
	}
	return w, nil
}

// Remove forgets a workspace. The directory and the sessions in it stay.
func (r *Registry) Remove(name string) error {
	for i, w := range r.entries {
		if w.Name == name {
			r.entries = append(r.entries[:i], r.entries[i+1:]...)
			return r.save()
		}
	}
	return fmt.Errorf("unknown workspace %q; run oneagent workspace list", name)
}

// Resolve names the workspace a directory belongs to: the longest path that holds it,
// or else the git repository shared with the directory. Empty when no workspace holds
// it. A Resolver caches answers for a list, since a repository can have many sessions.
func (r *Registry) Resolve(cwd string) string {
	return r.Resolver().Name(cwd)
}

// Resolver answers Resolve repeatedly, remembering the directories it has seen.
type Resolver struct {
	registry *Registry
	names    map[string]string
}

// Resolver returns a resolver over the registry.
func (r *Registry) Resolver() *Resolver {
	return &Resolver{registry: r, names: map[string]string{}}
}

// Name returns the workspace of cwd, or the empty string.
func (r *Resolver) Name(cwd string) string {
	if cwd == "" {
		return ""
	}
	cwd = filepath.Clean(cwd)
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = real
	}
	if name, ok := r.names[cwd]; ok {
		return name
	}
	name := r.registry.resolveUncached(cwd)
	r.names[cwd] = name
	return name
}

func (r *Registry) resolveUncached(cwd string) string {
	best, bestLen := "", -1
	for _, w := range r.entries {
		if underDir(cwd, w.Path) && len(w.Path) > bestLen {
			best, bestLen = w.Name, len(w.Path)
		}
	}
	if best != "" {
		return best
	}
	hasGit := false
	for _, w := range r.entries {
		if w.Kind == KindGit && w.Repo != "" {
			hasGit = true
			break
		}
	}
	if !hasGit {
		return ""
	}
	repo := repoRoot(cwd)
	if repo == "" {
		return ""
	}
	for _, w := range r.entries {
		if w.Kind == KindGit && w.Repo == repo {
			return w.Name
		}
	}
	return ""
}

// CreateWorktree makes a git worktree of the workspace in root/name and returns its
// path. It reuses the worktree if it already exists. The branch is named after the
// worktree, and is created from HEAD when it does not exist.
func (w Workspace) CreateWorktree(root, name string) (string, error) {
	if w.Kind != KindGit {
		return "", fmt.Errorf("workspace %q is a directory, not a git repository; --worktree needs one", w.Name)
	}
	if strings.TrimSpace(name) == "" {
		return "", errors.New("--worktree needs a name")
	}
	path := filepath.Join(root, w.Name, name)
	if top, err := gitOutput(path, "rev-parse", "--show-toplevel"); err == nil {
		// git reports the physical path, so a symlinked state directory or TMPDIR would
		// otherwise make the worktree look like a different checkout.
		if samePath(top, path) {
			return path, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	if _, err := gitOutput(w.Path, "show-ref", "--verify", "--quiet", "refs/heads/"+name); err == nil {
		if _, err = gitOutput(w.Path, "worktree", "add", path, name); err != nil {
			return "", err
		}
		return path, nil
	}
	if _, err := gitOutput(w.Path, "worktree", "add", "-b", name, path); err != nil {
		return "", err
	}
	return path, nil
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

func (r *Registry) save() error {
	data, err := json.MarshalIndent(file{Version: Version, Workspaces: r.entries}, "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(r.path), 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(r.path), ".workspaces-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(append(data, '\n')); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), r.path)
}

// inspect describes a directory. For a git repository Path is the worktree root and
// Repo the main repository root, which every linked worktree shares.
func inspect(path string) Workspace {
	top, err := gitOutput(path, "rev-parse", "--show-toplevel")
	if err != nil {
		return Workspace{Path: path, Kind: KindDir}
	}
	w := Workspace{Path: filepath.Clean(top), Kind: KindGit, Repo: filepath.Clean(top)}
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

// repoRoot returns the main repository root of cwd, or the empty string when cwd is
// not in a git work tree.
func repoRoot(cwd string) string {
	if _, err := gitOutput(cwd, "rev-parse", "--show-toplevel"); err != nil {
		return ""
	}
	if common, err := gitOutput(cwd, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil && filepath.Base(common) == ".git" {
		return filepath.Clean(filepath.Dir(common))
	}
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
func underDir(cwd, dir string) bool {
	cwd, dir = filepath.Clean(cwd), filepath.Clean(dir)
	return cwd == dir || strings.HasPrefix(cwd, strings.TrimSuffix(dir, "/")+"/")
}

func gitOutput(dir string, args ...string) (string, error) {
	full := append([]string{"-C", dir}, args...)
	out, err := exec.Command("git", full...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
