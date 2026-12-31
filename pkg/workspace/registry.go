//go:build darwin || linux

package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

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
	return r.create(name, id, []string{path}, true, false)
}

func (r *Registry) CreateDirectories(name string, paths []string) (Workspace, error) {
	return r.create(name, "", paths, false, false)
}

// CreateDirectoriesAndParents creates missing directories before registering the workspace.
func (r *Registry) CreateDirectoriesAndParents(name string, paths []string) (Workspace, error) {
	return r.create(name, "", paths, false, true)
}

// CreateDirectoriesWithID registers name with multiple directories and an optional
// explicit cross-machine ID.
func (r *Registry) CreateDirectoriesWithID(name, id string, paths []string) (Workspace, error) {
	return r.create(name, id, paths, false, false)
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

func (r *Registry) create(name, id string, paths []string, repositoryRoot, createMissing bool) (Workspace, error) {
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
		if createMissing {
			for _, path := range paths {
				if !filepath.IsAbs(path) {
					return fmt.Errorf("workspace directory must be absolute: %q", path)
				}
				if info, err := os.Stat(path); err == nil && !info.IsDir() {
					return fmt.Errorf("workspace path is not a directory: %q", path)
				} else if err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
			for _, path := range paths {
				if err := os.MkdirAll(path, 0700); err != nil {
					return err
				}
			}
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
