//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/store"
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
		if group, ok := groups[workspaceMemberKey{f.cfg.Machine, w.ID}]; ok {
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

func (f *Fleet) SetWorkspaceMapping(ctx context.Context, req store.WorkspaceMapping) error {
	f.remoteCfgMu.RLock()
	backend, ok := f.remote.(interface {
		workspaceBackend
		store.WorkspaceMappingStore
	})
	gen, on := f.remoteGen, f.remoteOn
	f.remoteCfgMu.RUnlock()
	if !ok || !on {
		return f.remoteUnavailable("设置工作区目录映射")
	}
	ctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	defer cancel()
	if err := backend.SetWorkspaceMapping(ctx, req); err != nil {
		return err
	}
	f.refreshWorkspaceGroups(ctx, backend, gen)
	return nil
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

// SaveWorkspaceDirectoriesOn changes another machine's workspace directories.
// The registry belongs to the machine that owns it, so the change travels as a
// command; the wait afterwards lets the server see the machine's new report
// before the settings page reloads the groups.
func (f *Fleet) SaveWorkspaceDirectoriesOn(ctx context.Context, req FleetWorkspaceDirectories) error {
	if req.Machine == "" {
		return errors.New("machine is required")
	}
	if strings.TrimSpace(req.Name) == "" || len(req.Paths) == 0 {
		return errors.New("workspace name and at least one directory are required")
	}
	client := f.remoteClient()
	if client == nil {
		return f.remoteUnavailable("设置其它机器的工作空间目录")
	}
	ctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	defer cancel()
	command := store.Command{Kind: "workspace_dirs", Name: req.Name, Paths: slices.Clone(req.Paths)}
	if req.Create {
		command.Kind, command.CreateMissing = "workspace_create", req.CreateMissing
	}
	if _, err := client.Dispatch(ctx, req.Machine, command); err != nil {
		return err
	}
	groups, ok := client.(workspaceBackend)
	if !ok {
		return nil
	}
	f.remoteCfgMu.RLock()
	gen := f.remoteGen
	f.remoteCfgMu.RUnlock()
	// The other machine reports through its own upload loop, so the first read
	// can still be the old paths. Give it a moment, then keep what it has.
	deadline := time.Now().Add(3 * time.Second)
	for {
		f.refreshWorkspaceGroups(ctx, groups, gen)
		if f.hasWorkspacePaths(req.Machine, req.Name, req.Paths) || time.Now().After(deadline) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
	}
}

// hasWorkspacePaths reports whether the last group snapshot shows the machine's
// workspace with exactly these directories.
func (f *Fleet) hasWorkspacePaths(machine, name string, paths []string) bool {
	f.remoteMu.RLock()
	groups := f.remoteGroups
	f.remoteMu.RUnlock()
	for _, group := range groups {
		for _, member := range group.Members {
			if member.Machine == machine && (member.Name == name || member.Key == name) {
				return slices.Equal(member.AllPaths(), paths)
			}
		}
	}
	return false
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
