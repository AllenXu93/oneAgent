//go:build darwin || linux

package gateway

import (
	"net/http"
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
	var req struct {
		Machine string   `json:"machine"`
		Name    string   `json:"name"`
		Paths   []string `json:"paths"`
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
		Kind: "workspace_dirs", Name: req.Name, Paths: req.Paths,
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"result": result})
	return nil
}
