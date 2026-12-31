//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/workitem"
	"github.com/AllenXu93/oneAgent/store"
)

func (d *daemon) serveWorkFiles(mux *http.ServeMux) {
	serveWorkAction(mux, "/work/prepare", d.prepareWork)
	serveWorkAction(mux, "/work/attach", d.attachWork)
	mux.HandleFunc("POST /work/register", func(w http.ResponseWriter, r *http.Request) {
		var req store.WorkFileRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 24<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid work file", http.StatusBadRequest)
			return
		}
		item, err := d.registerWorkFile(r.Context(), req)
		if err != nil {
			http.Error(w, "work file not eligible", http.StatusBadRequest)
			return
		}
		writeFleet(w, item, nil)
	})
}

func (d *daemon) registerWorkFile(ctx context.Context, req store.WorkFileRequest) (store.WorkItem, error) {
	reject := func() (store.WorkItem, error) { return store.WorkItem{}, errWorkUnavailable }
	if d.work == nil || !d.workPath(req.CWD, true) || workitem.Validate(req.Report) != nil || len(req.Report.Outputs) == 0 {
		return reject()
	}
	base, err := filepath.EvalSymlinks(req.CWD)
	if err != nil {
		return reject()
	}
	var modified time.Time
	originalOutputs := slices.Clone(req.Report.Outputs)
	for i, output := range req.Report.Outputs {
		path := strings.TrimSpace(output)
		if slices.Contains(req.Report.References, path) || strings.Contains(path, "://") {
			return reject()
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(req.CWD, path)
		}
		if !d.workPath(path, false) {
			return reject()
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return reject()
		}
		rel, err := filepath.Rel(base, resolved)
		if err != nil || !filepath.IsLocal(rel) || slices.Contains(req.Report.References, rel) || slices.Contains(req.Report.References, resolved) {
			return reject()
		}
		if i == 0 {
			info, err := os.Stat(resolved)
			if err != nil || !info.Mode().IsRegular() {
				return reject()
			}
			modified = info.ModTime()
		}
		req.Report.Outputs[i] = resolved
	}
	return d.work.RegisterFile(ctx, req.Report, modified, originalOutputs...)
}
