//go:build darwin || linux

package gateway

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/store"
)

// workspaces lists the server's workspaces with the machine workspaces merged
// into each. The server ID belongs to the server; the machine keys inside are
// what the registries on each machine call them.
func (g *Gateway) workspaces(w http.ResponseWriter, r *http.Request) error {
	groups, err := g.store.WorkspaceGroups(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, groups)
	return nil
}

// mergeWorkspaces puts several machine workspaces under one server workspace.
// They must share a git address; the app uses the same rule before asking. One
// ID with a name names that server workspace instead of merging it.
func (g *Gateway) mergeWorkspaces(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		IDs  []string `json:"ids"`
		Name string   `json:"name"`
	}
	if err := decodeLimit(r, &req, 1<<20); err != nil {
		return err
	}
	group, err := g.store.MergeWorkspaces(r.Context(), req.IDs, req.Name)
	if err != nil {
		return badRequest("%v", err)
	}
	writeJSON(w, http.StatusOK, group)
	return nil
}

// workspaceDirectories sends a directory change to the machine that owns the
// registry. The server cannot write the member paths itself: the machine's next
// report would overwrite them.
func (g *Gateway) workspaceDirectories(w http.ResponseWriter, r *http.Request) error {
	return g.changeWorkspaceDirectories(w, r, "workspace_dirs")
}

func (g *Gateway) createWorkspace(w http.ResponseWriter, r *http.Request) error {
	return g.changeWorkspaceDirectories(w, r, "workspace_create")
}

func (g *Gateway) changeWorkspaceDirectories(w http.ResponseWriter, r *http.Request, kind string) error {
	var req struct {
		Machine       string   `json:"machine"`
		Name          string   `json:"name"`
		Paths         []string `json:"paths"`
		CreateMissing bool     `json:"create_missing"`
	}
	if err := decodeLimit(r, &req, 1<<20); err != nil {
		return err
	}
	if req.Machine == "" {
		return badRequest("machine is required")
	}
	if !g.machineAllowed(req.Machine) {
		return forbidden("machine %s is not allowed", req.Machine)
	}
	if strings.TrimSpace(req.Name) == "" || len(req.Paths) == 0 {
		return badRequest("workspace name and at least one directory are required")
	}
	result, err := g.dispatchCommand(r, req.Machine, store.Command{
		Kind: kind, Name: req.Name, Paths: req.Paths, CreateMissing: kind == "workspace_create" && req.CreateMissing,
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"result": result})
	return nil
}

func (g *Gateway) setWorkspaceMapping(w http.ResponseWriter, r *http.Request) error {
	db, ok := g.store.(store.WorkspaceMappingStore)
	if !ok {
		return statusError{http.StatusNotImplemented, errors.New("workspace mapping is not supported by this store")}
	}
	var req store.WorkspaceMapping
	if err := decodeLimit(r, &req, 16<<10); err != nil {
		return err
	}
	if req.Key == "" || req.Machine == "" || req.From == "" {
		return badRequest("machine, workspace key and current group are required")
	}
	if !g.machineAllowed(req.Machine) {
		return forbidden("machine is not allowed")
	}
	if req.To != "" {
		info, err := g.store.ReadMachine(r.Context(), req.Machine)
		if err != nil || !slices.ContainsFunc(info.Workspaces, func(w store.WorkspaceRef) bool {
			return w.Key == req.Key && len(w.AllPaths()) > 0
		}) {
			return badRequest("workspace is missing from the machine registry")
		}
	}
	if err := db.SetWorkspaceMapping(r.Context(), req); err != nil {
		return badRequest("%v", err)
	}
	g.hub.publish(store.Ref{}, streamWorkspacesChanged)
	writeJSON(w, http.StatusOK, struct{}{})
	return nil
}
