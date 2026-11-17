//go:build darwin || linux

package gateway

import (
	"net/http"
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
// They must share a git address; the app uses the same rule before asking.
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
