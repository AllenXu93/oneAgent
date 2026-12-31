//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/pkg/workitem"
	"github.com/AllenXu93/oneAgent/store"
	"golang.org/x/sys/unix"
)

var (
	errWorkNoPrimary          = errors.New("work item has no unique verified primary report")
	errWorkPrimaryUnavailable = errors.New("work primary report is missing or outside configured work roots")
)

func serveWorkAction[Request, Response any](mux *http.ServeMux, route string, action func(context.Context, Request) (Response, error)) {
	mux.HandleFunc("POST "+route, func(w http.ResponseWriter, r *http.Request) {
		var req Request
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 24<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid work request", http.StatusBadRequest)
			return
		}
		result, err := action(r.Context(), req)
		if err != nil && !errors.Is(err, store.ErrWorkConflict) && !errors.Is(err, store.ErrWorkNotFound) &&
			!errors.Is(err, workitem.ErrAmbiguousWork) && !errors.Is(err, errWorkUnavailable) &&
			!errors.Is(err, errWorkNoPrimary) && !errors.Is(err, errWorkPrimaryUnavailable) {
			err = errWorkUnavailable
		}
		writeFleet(w, result, err)
	})
}

func (d *daemon) prepareWork(ctx context.Context, req store.WorkPrepareRequest) (store.WorkPrepared, error) {
	var out store.WorkPrepared
	if d.work == nil {
		return out, errWorkUnavailable
	}
	if req.Root == "" {
		item, err := d.work.Resolve(ctx, req.Selector)
		if err != nil {
			return out, err
		}
		if item.Primary == "" {
			return out, errWorkNoPrimary
		}
		if !d.workPath(item.Primary, false) {
			return out, errWorkPrimaryUnavailable
		}
		return store.WorkPrepared{ID: item.ID, Directory: filepath.Dir(item.Primary), Primary: item.Primary}, nil
	}

	// The caller supplies the stable task directory name, including any date prefix.
	if req.Selector == "" || req.Selector == "." || strings.HasPrefix(req.Selector, ".") ||
		filepath.Base(req.Selector) != req.Selector || strings.TrimSpace(req.Selector) != req.Selector ||
		len(req.Selector) > 200 || !d.workPath(req.Root, true) {
		return out, errWorkUnavailable
	}
	base, err := filepath.EvalSymlinks(req.Root)
	if err != nil {
		return out, errWorkUnavailable
	}
	const primaryName = "工作记录.md"
	directory := filepath.Join(base, req.Selector)
	path := filepath.Join(directory, primaryName)
	report := store.WorkReport{Goal: req.Selector, Progress: "已准备工作记录", Outputs: []string{path}}
	if workitem.Validate(report) != nil || d.cfg.Excluded(directory) || d.cfg.Excluded(path) {
		return out, errWorkUnavailable
	}
	baseFD, err := unix.Open(base, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return out, err
	}
	defer unix.Close(baseFD)
	if err := unix.Mkdirat(baseFD, req.Selector, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return out, err
	}
	dirFD, err := unix.Openat(baseFD, req.Selector, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return out, err
	}
	defer unix.Close(dirFD)
	var baseStat, dirStat, pathStat unix.Stat_t
	if !d.workPath(directory, true) || unix.Fstat(baseFD, &baseStat) != nil ||
		unix.Fstat(dirFD, &dirStat) != nil || dirStat.Dev != baseStat.Dev {
		return out, errWorkUnavailable
	}
	fd, err := unix.Openat(dirFD, primaryName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err == nil {
		if err := unix.Close(fd); err != nil {
			return out, err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return out, err
	}
	if !d.workPath(path, false) ||
		unix.Fstatat(dirFD, primaryName, &pathStat, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		pathStat.Mode&unix.S_IFMT != unix.S_IFREG || pathStat.Dev != dirStat.Dev {
		return out, errWorkUnavailable
	}
	var visible unix.Stat_t
	if unix.Lstat(path, &visible) != nil || visible.Dev != pathStat.Dev || visible.Ino != pathStat.Ino {
		return out, errWorkUnavailable
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return out, errWorkUnavailable
	}
	item, err := d.work.PrepareFile(ctx, report, info.ModTime())
	if err != nil {
		return out, err
	}
	return store.WorkPrepared{ID: item.ID, Directory: directory, Primary: path}, nil
}

func (d *daemon) attachWork(ctx context.Context, req store.WorkAttachRequest) (store.WorkItem, error) {
	if d.work == nil || !d.workPath(req.Path, false) || req.Kind != "output" && req.Kind != "reference" {
		return store.WorkItem{}, errWorkUnavailable
	}
	item, err := d.work.Resolve(ctx, req.Selector)
	if err != nil {
		return store.WorkItem{}, err
	}
	path, err := filepath.EvalSymlinks(req.Path)
	if err != nil || !d.workPath(path, false) {
		return store.WorkItem{}, errWorkUnavailable
	}
	if err := d.work.Attach(ctx, item, path, req.Kind); err != nil {
		return store.WorkItem{}, err
	}
	return d.work.Resolve(ctx, item.ID)
}
