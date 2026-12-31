//go:build darwin || linux

package gateway

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/store"
)

// sessionFile asks the source machine for one file under a session's working
// directory. The path is only a request: the machine resolves the session's
// own CWD and refuses anything outside it.
func (g *Gateway) sessionFile(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseRef(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	row, err := fleet.Get(ctx, g.store, ref)
	if err != nil {
		return notFound(err)
	}
	if row.Owner != "" {
		return badRequest("这个会话的内容由宿主保存，无法读取文件")
	}
	if online, err := g.store.Online(ctx, ref.Machine); err == nil && !online {
		return statusError{http.StatusServiceUnavailable,
			fmt.Errorf("源机器 %s 当前离线，无法读取文件", ref.Machine)}
	}
	path := strings.TrimSpace(r.URL.Query().Get("path"))
	if path == "" {
		return badRequest("path is required")
	}
	if len(path) > 4096 || strings.ContainsRune(path, 0) {
		return badRequest("invalid path")
	}
	if info, err := g.store.ReadMachine(ctx, ref.Machine); err == nil &&
		info.CommandVersion > 0 && info.CommandVersion < store.CommandReadFileVersion {
		return statusError{http.StatusConflict, errors.New("源机器上的 oneAgent 需要更新后才能读取文件")}
	}
	result, err := g.dispatchCommand(r, row.Machine, store.Command{
		Kind: "read_file", Engine: ref.Engine, NativeID: ref.NativeID, Path: path,
	})
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, result)
	return nil
}
