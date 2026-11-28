//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/workspace"
)

// Workspaces lists the named directories registered on this machine.
func (f *Fleet) Workspaces(context.Context) ([]FleetWorkspace, error) {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return nil, err
	}
	list := registry.List()
	slices.SortStableFunc(list, workspace.CompareOrder)
	groups := f.workspacesByKey()
	out := make([]FleetWorkspace, 0, len(list))
	for _, w := range list {
		item := FleetWorkspace{
			ID: w.ID, Name: w.Name, Path: w.Path,
			SourceProject: w.SourceProject, Pinned: w.Pinned, Position: w.Position,
		}
		for _, dir := range w.Directories() {
			item.Paths = append(item.Paths, dir.Path)
		}
		if group, ok := groups[w.ID]; ok {
			item.GroupID = group.ID
		}
		out = append(out, item)
	}
	return out, nil
}

// WorkspaceGroups reads the last synchronized workspace group snapshot.
func (f *Fleet) WorkspaceGroups(context.Context) ([]store.WorkspaceGroup, error) {
	if !f.remoteConfigured() {
		return nil, f.remoteUnavailable("读取服务器工作空间")
	}
	f.remoteMu.RLock()
	defer f.remoteMu.RUnlock()
	return slices.Clone(f.remoteGroups), nil
}

// MergeWorkspaces puts several server workspaces' machine workspaces under one.
// The server enforces that they share a git address.
func (f *Fleet) MergeWorkspaces(ctx context.Context, ids []string, name string) (store.WorkspaceGroup, error) {
	f.remoteCfgMu.RLock()
	backend, ok := f.remote.(workspaceBackend)
	gen := f.remoteGen
	on := f.remoteOn
	f.remoteCfgMu.RUnlock()
	if !ok || !on {
		return store.WorkspaceGroup{}, f.remoteUnavailable("合并工作空间")
	}
	ctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	defer cancel()
	group, err := backend.MergeWorkspaces(ctx, ids, name)
	if err != nil {
		return store.WorkspaceGroup{}, err
	}
	// The next list must not group by the groups that no longer exist.
	f.refreshWorkspaceGroups(ctx, backend, gen)
	return group, nil
}

func (f *Fleet) CreateWorkspace(_ context.Context, name, path string) error {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return err
	}
	if _, err = registry.Create(name, path); err != nil {
		return err
	}
	f.reportMachine()
	return nil
}

func (f *Fleet) SaveWorkspaceDirectories(_ context.Context, req FleetWorkspaceDirectories) error {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return err
	}
	if req.Create {
		_, err = registry.CreateDirectories(req.Name, req.Paths)
	} else {
		err = registry.SetDirectories(req.Name, req.Paths)
	}
	if err != nil {
		return err
	}
	f.reportMachine()
	return nil
}

func (f *Fleet) RenameWorkspace(_ context.Context, oldName, newName string) error {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return err
	}
	if err = registry.Rename(oldName, newName); err != nil {
		return err
	}
	f.reportMachine()
	return nil
}

func (f *Fleet) RemoveWorkspace(_ context.Context, name string) error {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return err
	}
	if err = registry.Remove(name); err != nil {
		return err
	}
	f.reportMachine()
	return nil
}

func (f *Fleet) SetWorkspacePinned(_ context.Context, name string, pinned bool) error {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return err
	}
	if err = registry.SetPinned(name, pinned); err != nil {
		return err
	}
	f.reportMachine()
	return nil
}

func (f *Fleet) MoveWorkspace(_ context.Context, name string, delta int) error {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return err
	}
	if err = registry.Move(name, delta); err != nil {
		return err
	}
	f.reportMachine()
	return nil
}

func (f *Fleet) ConvertProjectToWorkspace(_ context.Context, engineName, projectID, name, fallbackPath string) (FleetWorkspace, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return FleetWorkspace{}, errors.New("project id cannot be empty")
	}
	var paths []string
	if engineName == "" || engineName == "codex" {
		paths = engine.CodexProjectRoots(projectID)
	}
	if len(paths) == 0 && strings.TrimSpace(fallbackPath) != "" {
		paths = []string{strings.TrimSpace(fallbackPath)}
	}
	if len(paths) == 0 {
		return FleetWorkspace{}, errors.New("project has no local directories to register")
	}
	if strings.TrimSpace(name) == "" {
		name = filepath.Base(filepath.Clean(paths[0]))
	}
	sourceProject := projectID
	if engineName != "" {
		sourceProject = engineName + ":" + projectID
	}
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return FleetWorkspace{}, err
	}
	w, err := registry.CreateFromProject(name, sourceProject, paths)
	if err != nil {
		return FleetWorkspace{}, err
	}
	f.reportMachine()
	item := FleetWorkspace{
		ID: w.ID, Name: w.Name, Path: w.Path,
		SourceProject: w.SourceProject, Pinned: w.Pinned, Position: w.Position,
	}
	for _, dir := range w.Directories() {
		item.Paths = append(item.Paths, dir.Path)
	}
	return item, nil
}

func (f *Fleet) SetSessionWorkspaceOverride(ctx context.Context, key, workspaceID string) error {
	if f.db == nil {
		return errors.New("local store is unavailable")
	}
	if err := f.db.SetWorkspaceOverride(ctx, key, workspaceID); err != nil {
		return err
	}
	f.invalidateLocalRows()
	f.bus.PublishList()
	return nil
}
