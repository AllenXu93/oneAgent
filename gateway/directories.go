//go:build darwin || linux

package gateway

import (
	"errors"
	"net/http"
	"strings"

	"github.com/AllenXu93/oneAgent/store"
)

// Directory names are machine metadata, not public session data. Keep paths
// out of access logs and require the same control scope as starting a run.
func (g *Gateway) browseDirectories(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "no-store")
	machine := r.PathValue("machine")
	if !g.machineAllowed(machine) {
		return forbidden("machine is not allowed")
	}
	var req struct {
		Path  string `json:"path"`
		After string `json:"after"`
	}
	if err := decodeLimit(r, &req, 64<<10); err != nil {
		return err
	}
	if len(req.Path) > 4096 || len(req.After) > 4096 || strings.ContainsRune(req.Path+req.After, 0) {
		return badRequest("invalid directory request")
	}
	ctx := r.Context()
	if online, err := g.store.Online(ctx, machine); err == nil && !online {
		return statusError{http.StatusServiceUnavailable, errors.New("机器离线，请在机器上线后重试")}
	}
	if info, err := g.store.ReadMachine(ctx, machine); err == nil && info.CommandVersion > 0 && info.CommandVersion < store.CommandBrowseVersion {
		return statusError{http.StatusConflict, errors.New("请更新目标机器上的 oneAgent 后再浏览目录")}
	}
	result, err := g.dispatchCommand(r, machine, store.Command{Kind: "browse_dirs", Path: req.Path, After: req.After})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}
