//go:build darwin || linux

// Package workspace keeps the named directories a machine works in. A workspace is
// either a plain directory or a git repository; a repository entered through one of
// its worktrees is still the same workspace.
package workspace

import (
	"path/filepath"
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
