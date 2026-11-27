//go:build darwin || linux

// Package workspace keeps the named directories a machine works in. A workspace is
// either a plain directory or a git repository; a repository entered through one of
// its worktrees is still the same workspace.
package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// FileName is the registry's name inside the state directory.
const FileName = "workspaces.json"

// Version is the format of the registry file. A reader refuses a higher one.
// Version 2 added the cross-machine ID. Version 3 supports additional directories.
const Version = 3

// Kinds of workspace.
const (
	KindDir = "dir"
	KindGit = "git"
)

// Workspace groups one or more directories. Path is the default for new sessions.
// Repo is the repository root shared by worktrees of that default directory.
//
// ID is the workspace's identity across machines, independent of Path. A git
// workspace defaults to the repository's remote, so two checkouts at different
// paths are one workspace; anything else defaults to the name, which makes the
// same name on two machines one workspace. CreateWithID overrides it for a name
// that should not be inferred.
type Workspace struct {
	ID                    string      `json:"id"`
	Name                  string      `json:"name"`
	Path                  string      `json:"path"`
	Kind                  string      `json:"kind"`
	Repo                  string      `json:"repo,omitempty"`
	Created               time.Time   `json:"created_at"`
	AdditionalDirectories []Directory `json:"additional_directories,omitempty"`
	SourceProject         string      `json:"source_project,omitempty"`
	Pinned                bool        `json:"pinned,omitempty"`
	Position              int         `json:"position,omitempty"`
}

type Directory struct {
	Path string `json:"path"`
	Repo string `json:"repo,omitempty"`
}

func (w Workspace) Directories() []Directory {
	return append([]Directory{{Path: w.Path, Repo: w.Repo}}, w.AdditionalDirectories...)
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
	if real, err := filepath.EvalSymlinks(stateDir); err == nil {
		stateDir = real
	}
	r := &Registry{path: filepath.Join(stateDir, FileName)}
	migrated, err := r.read()
	if err != nil {
		return nil, err
	}
	if migrated {
		err = r.update(func() error { return nil })
	}
	return r, err
}

func (r *Registry) read() (bool, error) {
	data, err := os.ReadFile(r.path)
	if errors.Is(err, os.ErrNotExist) {
		r.entries = nil
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var saved file
	if err = json.Unmarshal(data, &saved); err != nil {
		return false, fmt.Errorf("read %s: %w", r.path, err)
	}
	if saved.Version > Version {
		return false, fmt.Errorf("workspace file version %d is newer than this oneagent supports (%d)", saved.Version, Version)
	}
	r.entries = saved.Workspaces
	// Version 1 had no ID. Give those entries the ID they would get today and
	// write the file once, so every later read and upload agrees.
	migrated := false
	for i := range r.entries {
		if strings.TrimSpace(r.entries[i].ID) == "" {
			r.entries[i].ID = defaultID(r.entries[i])
			migrated = true
		}
	}
	return migrated, nil
}

// List returns the workspaces in the order they were created.
func (r *Registry) List() []Workspace {
	out := make([]Workspace, len(r.entries))
	copy(out, r.entries)
	for i := range out {
		out[i].AdditionalDirectories = slices.Clone(out[i].AdditionalDirectories)
	}
	return out
}

// Get returns the workspace with this name.
func (r *Registry) Get(name string) (Workspace, error) {
	for _, w := range r.entries {
		if w.Name == name {
			w.AdditionalDirectories = slices.Clone(w.AdditionalDirectories)
			return w, nil
		}
	}
	return Workspace{}, fmt.Errorf("unknown workspace %q; run oneagent workspace list", name)
}

// Create registers name at path. A path inside a git repository becomes a git
// workspace: Path is the repository root and Repo the main root shared by worktrees.
// An empty path means the current directory. The ID is inferred from the repository
// remote, or from the name when there is no remote.
func (r *Registry) Create(name, path string) (Workspace, error) {
	return r.CreateWithID(name, path, "")
}

// CreateWithID registers name at path with an explicit cross-machine ID. An empty
// id asks for the inferred one, which is what Create does.
func (r *Registry) CreateWithID(name, path, id string) (Workspace, error) {
	if path == "" {
		path = "."
	}
	return r.create(name, id, []string{path}, true)
}

func (r *Registry) CreateDirectories(name string, paths []string) (Workspace, error) {
	return r.create(name, "", paths, false)
}

// CreateDirectoriesWithID registers name with multiple directories and an optional
// explicit cross-machine ID.
func (r *Registry) CreateDirectoriesWithID(name, id string, paths []string) (Workspace, error) {
	return r.create(name, id, paths, false)
}

// CreateFromProject converts a native provider project (such as a Codex project)
// into a oneAgent workspace, recording SourceProject so the sidebar merges them.
func (r *Registry) CreateFromProject(name, sourceProject string, paths []string) (Workspace, error) {
	name = strings.TrimSpace(name)
	sourceProject = strings.TrimSpace(sourceProject)
	if name == "" {
		return Workspace{}, errors.New("workspace name cannot be empty")
	}
	if strings.ContainsAny(name, `/\`) {
		return Workspace{}, fmt.Errorf("workspace name %q cannot contain a path separator", name)
	}
	if sourceProject == "" {
		return Workspace{}, errors.New("source project cannot be empty")
	}
	w := Workspace{Name: name, SourceProject: sourceProject, Created: time.Now().UTC()}
	err := r.update(func() error {
		for _, existing := range r.entries {
			if existing.SourceProject == sourceProject {
				w = existing
				return nil
			}
		}
		// Ensure unique name if a workspace with the same name already exists.
		base := w.Name
		for suffix := 2; ; suffix++ {
			if _, err := r.Get(w.Name); err != nil {
				break
			}
			w.Name = fmt.Sprintf("%s-%d", base, suffix)
		}
		if err := r.setDirectories(&w, paths, false); err != nil {
			return err
		}
		if w.ID == "" {
			w.ID = defaultID(w)
		}
		if err := checkID(w.ID); err != nil {
			return err
		}
		for _, existing := range r.entries {
			if existing.ID == w.ID {
				return fmt.Errorf("workspace id %q is already used by %q", w.ID, existing.Name)
			}
		}
		r.entries = append(r.entries, w)
		return nil
	})
	if err != nil {
		return Workspace{}, err
	}
	w.AdditionalDirectories = slices.Clone(w.AdditionalDirectories)
	return w, nil
}

// CompareOrder compares two workspaces by Pinned > Position > Name.
func CompareOrder(a, b Workspace) int {
	if a.Pinned != b.Pinned {
		if a.Pinned {
			return -1
		}
		return 1
	}
	if a.Position != b.Position {
		if a.Position > 0 && b.Position > 0 {
			if a.Position < b.Position {
				return -1
			}
			return 1
		}
		if a.Position > 0 {
			return -1
		}
		if b.Position > 0 {
			return 1
		}
	}
	return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
}

// SetPinned pins or unpins a workspace in the sidebar.
func (r *Registry) SetPinned(name string, pinned bool) error {
	return r.update(func() error {
		for i := range r.entries {
			if r.entries[i].Name == name {
				r.entries[i].Pinned = pinned
				return nil
			}
		}
		return fmt.Errorf("unknown workspace %q; run oneagent workspace list", name)
	})
}

// Move shifts a workspace up (delta < 0) or down (delta > 0) in manual order
// within its pinned/unpinned group and persists explicit 1-based Position values.
func (r *Registry) Move(name string, delta int) error {
	if delta == 0 {
		return nil
	}
	return r.update(func() error {
		idx := -1
		for i := range r.entries {
			if r.entries[i].Name == name {
				idx = i
				break
			}
		}
		if idx < 0 {
			return fmt.Errorf("unknown workspace %q; run oneagent workspace list", name)
		}
		pinned := r.entries[idx].Pinned
		var group []int
		for i := range r.entries {
			if r.entries[i].Pinned == pinned {
				group = append(group, i)
			}
		}
		slices.SortStableFunc(group, func(i, j int) int {
			return CompareOrder(r.entries[i], r.entries[j])
		})
		pos := slices.Index(group, idx)
		if pos < 0 {
			return nil
		}
		target := pos + delta
		if target < 0 {
			target = 0
		}
		if target >= len(group) {
			target = len(group) - 1
		}
		if target == pos {
			return nil
		}
		group[pos], group[target] = group[target], group[pos]
		for rank, entryIdx := range group {
			r.entries[entryIdx].Position = rank + 1
		}
		return nil
	})
}

// GitRemote returns the normalized git remote URL for path, or empty if none.
func GitRemote(path string) string {
	return gitRemote(path)
}

func (r *Registry) create(name, id string, paths []string, repositoryRoot bool) (Workspace, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Workspace{}, errors.New("workspace name cannot be empty")
	}
	if strings.ContainsAny(name, `/\`) {
		return Workspace{}, fmt.Errorf("workspace name %q cannot contain a path separator", name)
	}
	w := Workspace{Name: name, ID: strings.TrimSpace(id), Created: time.Now().UTC()}
	err := r.update(func() error {
		if _, err := r.Get(name); err == nil {
			return fmt.Errorf("workspace %q already exists", name)
		}
		if err := r.setDirectories(&w, paths, repositoryRoot); err != nil {
			return err
		}
		if w.ID == "" {
			w.ID = defaultID(w)
		}
		if err := checkID(w.ID); err != nil {
			return err
		}
		for _, existing := range r.entries {
			if existing.ID == w.ID {
				return fmt.Errorf("workspace id %q is already used by %q", w.ID, existing.Name)
			}
		}
		r.entries = append(r.entries, w)
		return nil
	})
	if err != nil {
		return Workspace{}, err
	}
	w.AdditionalDirectories = slices.Clone(w.AdditionalDirectories)
	return w, nil
}

func (r *Registry) SetDirectories(name string, paths []string) error {
	return r.update(func() error {
		for i := range r.entries {
			if r.entries[i].Name == name {
				return r.setDirectories(&r.entries[i], paths, false)
			}
		}
		return fmt.Errorf("unknown workspace %q; run oneagent workspace list", name)
	})
}

func (r *Registry) setDirectories(w *Workspace, paths []string, repositoryRoot bool) error {
	if len(paths) == 0 {
		return errors.New("workspace needs at least one directory")
	}
	current := make(map[string]Directory)
	if w.Path != "" {
		for _, dir := range w.Directories() {
			current[dir.Path] = dir
		}
	}
	dirs := make([]Directory, 0, len(paths))
	seen := make(map[string]bool, len(paths))
	for _, path := range paths {
		if path == "" {
			return errors.New("workspace directory cannot be empty")
		}
		dir, ok := current[path]
		if !ok {
			var err error
			dir, err = inspectDirectory(path, repositoryRoot)
			if err != nil {
				return err
			}
		}
		if seen[dir.Path] {
			return fmt.Errorf("workspace directory %q is listed more than once", dir.Path)
		}
		seen[dir.Path] = true
		for _, existing := range r.entries {
			if existing.Name == w.Name {
				continue
			}
			for _, registered := range existing.Directories() {
				if dir.Path == registered.Path || dir.Repo != "" && dir.Repo == registered.Repo {
					return fmt.Errorf("%s is already workspace %q", dir.Path, existing.Name)
				}
			}
		}
		dirs = append(dirs, dir)
	}
	w.Path, w.Repo = dirs[0].Path, dirs[0].Repo
	w.Kind = KindDir
	if w.Repo != "" {
		w.Kind = KindGit
	}
	w.AdditionalDirectories = dirs[1:]
	return nil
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

// ID returns the cross-machine ID registered for name, or the empty string.
func (r *Registry) ID(name string) string {
	if w, err := r.Get(name); err == nil {
		return w.ID
	}
	return ""
}

// Rename changes a workspace's name, keeping its directory and kind. Sessions
// are grouped by the name their registry entry carries, so they follow it.
func (r *Registry) Rename(oldName, newName string) error {
	newName = strings.TrimSpace(newName)
	if newName == "" {
		return errors.New("workspace name cannot be empty")
	}
	if strings.ContainsAny(newName, `/\`) {
		return fmt.Errorf("workspace name %q cannot contain a path separator", newName)
	}
	if newName == oldName {
		return nil
	}
	return r.update(func() error {
		if _, err := r.Get(newName); err == nil {
			return fmt.Errorf("workspace %q already exists", newName)
		}
		for i := range r.entries {
			if r.entries[i].Name == oldName {
				r.entries[i].Name = newName
				return nil
			}
		}
		return fmt.Errorf("unknown workspace %q; run oneagent workspace list", oldName)
	})
}

// Remove forgets a workspace. The directory and the sessions in it stay.
func (r *Registry) Remove(name string) error {
	return r.update(func() error {
		for i, w := range r.entries {
			if w.Name == name {
				r.entries = slices.Delete(r.entries, i, i+1)
				return nil
			}
		}
		return fmt.Errorf("unknown workspace %q; run oneagent workspace list", name)
	})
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
	// mu guards names: a manager keeps one resolver across calls, and those
	// calls can run on several goroutines (the window polls while it sends).
	mu    sync.Mutex
	names map[string]string
	// ids maps a name to its cross-machine ID. It is built once and never
	// changed, so it needs no lock of its own.
	ids map[string]string
}

// Resolver returns a resolver over the registry.
func (r *Registry) Resolver() *Resolver {
	ids := make(map[string]string, len(r.entries))
	for _, w := range r.entries {
		ids[w.Name] = w.ID
	}
	return &Resolver{registry: r, names: map[string]string{}, ids: ids}
}

// Name returns the workspace of cwd, or the empty string.
func (r *Resolver) Name(cwd string) string {
	if cwd == "" {
		return ""
	}
	physical, cleaned := r.paths(cwd)

	r.mu.Lock()
	name, ok := r.names[physical]
	if !ok {
		name, ok = r.names[cleaned]
	}
	r.mu.Unlock()
	if ok {
		return name
	}
	// resolveUncached can start git for a repository's worktree; checking both
	// the path the session stored and its physical path keeps that to once per
	// place, not once per row on every list. The lock is not held across it so
	// Prewarm can resolve several places at once.
	name = r.registry.resolveUncached(physical)
	r.mu.Lock()
	r.names[physical], r.names[cleaned] = name, name
	r.mu.Unlock()
	return name
}

// Prewarm resolves cwds before a caller asks for them one by one. Resolving a
// directory can start git; a list over hundreds of sessions therefore waits on
// one repository at a time. A few workers turn that wait into the slowest
// repository rather than the sum of all of them. The registry does not change
// while a resolver lives, so a concurrent duplicate answer is still the same.
func (r *Resolver) Prewarm(ctx context.Context, cwds []string) {
	pending := make(map[string]struct{}, len(cwds))
	for _, cwd := range cwds {
		if cwd == "" {
			continue
		}
		physical, cleaned := r.paths(cwd)
		r.mu.Lock()
		_, havePhysical := r.names[physical]
		_, haveCleaned := r.names[cleaned]
		r.mu.Unlock()
		if !havePhysical && !haveCleaned {
			pending[cleaned] = struct{}{}
		}
	}
	if len(pending) == 0 {
		return
	}
	work := make(chan string)
	var wg sync.WaitGroup
	workers := min(8, len(pending))
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for cwd := range work {
				if ctx.Err() != nil {
					continue
				}
				r.Name(cwd)
			}
		}()
	}
	for cwd := range pending {
		work <- cwd
	}
	close(work)
	wg.Wait()
}

// paths returns a directory's physical (symlink-resolved) and cleaned forms.
func (r *Resolver) paths(cwd string) (physical, cleaned string) {
	cleaned = filepath.Clean(cwd)
	physical = cleaned
	if real, err := filepath.EvalSymlinks(cleaned); err == nil {
		physical = real
	}
	return physical, cleaned
}

// ID returns the cross-machine ID of the workspace holding cwd, or the empty
// string when no workspace does.
func (r *Resolver) ID(cwd string) string {
	return r.ids[r.Name(cwd)]
}

// HandoffRoot groups isolated review checkouts by persistent workspace ID.
func (r *Registry) HandoffRoot(id string) string {
	return filepath.Join(filepath.Dir(r.path), "handoff-checkouts", fmt.Sprintf("%x", sha256.Sum256([]byte(id))))
}

func (r *Registry) resolveUncached(cwd string) string {
	if underDir(cwd, filepath.Join(filepath.Dir(r.path), "handoff-checkouts")) {
		for _, w := range r.entries {
			if underDir(cwd, r.HandoffRoot(w.ID)) {
				return w.Name
			}
		}
	}

	best, bestLen := "", -1
	repositories := make(map[string]string)
	for _, w := range r.entries {
		for _, dir := range w.Directories() {
			if underDir(cwd, dir.Path) && len(dir.Path) > bestLen {
				best, bestLen = w.Name, len(dir.Path)
			}
			if dir.Repo != "" {
				repositories[dir.Repo] = w.Name
			}
		}
	}
	if best != "" {
		return best
	}
	if len(repositories) == 0 {
		return ""
	}
	return repositories[repoRoot(cwd)]
}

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

func (r *Registry) update(change func() error) error {
	if err := os.MkdirAll(filepath.Dir(r.path), 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(r.path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	if _, err = r.read(); err != nil {
		return err
	}
	previous := slices.Clone(r.entries)
	if err = change(); err == nil {
		err = r.save()
	}
	if err != nil {
		r.entries = previous
	}
	return err
}

func (r *Registry) save() error {
	// Single-directory entries remain writable by older clients.
	version := 2
	for _, w := range r.entries {
		if len(w.AdditionalDirectories) > 0 {
			version = Version
			break
		}
	}
	data, err := json.MarshalIndent(file{Version: version, Workspaces: r.entries}, "", "  ")
	if err != nil {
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

// defaultID is the ID a workspace gets when none is given: the repository's
// remote for a git workspace, and the name otherwise. A remote is the same in
// every checkout and on every machine; a name is the user's own label, so using
// it means the same label on two machines is one workspace.
func defaultID(w Workspace) string {
	if w.Kind == KindGit {
		if remote := gitRemote(w.Path); remote != "" {
			return "git:" + remote
		}
	}
	return "name:" + strings.TrimSpace(w.Name)
}

// checkID rejects an ID that cannot be addressed from a URL or compared without
// confusion.
func checkID(id string) error {
	if id == "" {
		return errors.New("workspace id cannot be empty")
	}
	if strings.ContainsAny(id, " \t\r\n") {
		return fmt.Errorf("workspace id %q cannot contain whitespace", id)
	}
	return nil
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

// repoRoot returns the main repository root of cwd, or the empty string when cwd is
// not in a git work tree.
func repoRoot(cwd string) string {
	// Most listed directories are not in a repository at all (or no longer
	// exist). Checking for a .git on the way up costs a few stats; asking git
	// would start it for each of them only to watch it fail, which is the
	// larger part of resolving hundreds of sessions.
	entry := gitEntry(cwd)
	if entry == "" {
		return ""
	}
	// A checkout keeps .git in a directory; its parent is the root, no git call
	// needed.
	if info, err := os.Stat(entry); err == nil && info.IsDir() {
		return filepath.Dir(entry)
	}
	// A worktree's .git file points into the main checkout's metadata. The
	// workspace is the main checkout, so the pointer is enough. Reading it is
	// what keeps a list over many worktrees from starting git for every one.
	if data, err := os.ReadFile(entry); err == nil {
		target := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(data)), "gitdir:"))
		if target != "" {
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(entry), target)
			}
			target = filepath.Clean(target)
			if i := strings.Index(target, "/.git/worktrees/"); i > 0 {
				return target[:i]
			}
		}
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
