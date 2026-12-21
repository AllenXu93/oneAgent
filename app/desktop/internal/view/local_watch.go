package view

import (
	"context"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"
	"github.com/fsnotify/fsnotify"
)

const (
	watchDirectory uint8 = 1 << iota
	watchPreview
)

type filePanelWatch struct {
	panel        *filePanel
	dir, preview string
	cancel       context.CancelFunc
}

func (a *App) syncFileWatch(p *filePanel) {
	var dir, preview string
	if p != nil && (!p.directoryScope().remote || p.standalone) {
		if !p.listCollapsed && p.mode == workspaceFiles && p.dir != nil {
			dir = p.dir.path
		}
		if p.preview != nil {
			preview = p.preview.path
		}
	}
	if w := a.fileWatch; w != nil {
		if w.panel == p && w.dir == dir && w.preview == preview {
			return
		}
		w.cancel()
		a.fileWatch = nil
	}
	if a.win == nil || dir == "" && preview == "" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	w := &filePanelWatch{panel: p, dir: dir, preview: preview, cancel: cancel}
	a.fileWatch = w
	var dirs []string
	var initial uint8
	if dir != "" {
		dirs = append(dirs, dir)
		initial |= watchDirectory
	}
	if preview != "" {
		if parent := filepath.Dir(preview); parent != dir {
			dirs = append(dirs, parent)
		}
		initial |= watchPreview
	}
	go watchLocalPaths(ctx, dirs, initial, w.changed, func(changed uint8) {
		mygo.RunOnMain(func() {
			if a.fileWatch != w || a.filePane != p || a.settings != nil {
				return
			}
			if changed != 0 {
				a.invalidateLocalFileStatCache()
			}
			if changed&watchDirectory != 0 && !p.listCollapsed && p.mode == workspaceFiles && p.dir != nil && p.dir.path == dir {
				a.reloadPanelPath(p, p.dir, true)
			}
			if changed&watchPreview != 0 && p.preview != nil && p.preview.path == preview {
				a.reloadPanelPath(p, p.preview, false)
			}
		})
	})
}

func (w *filePanelWatch) changed(e fsnotify.Event) uint8 {
	const structure = fsnotify.Create | fsnotify.Remove | fsnotify.Rename
	var changed uint8
	path := filepath.Clean(e.Name)
	if w.dir != "" && e.Op&structure != 0 && (path == w.dir || filepath.Dir(path) == w.dir) {
		changed |= watchDirectory
	}
	if w.preview != "" && path == w.preview && e.Op&(fsnotify.Write|structure) != 0 {
		changed |= watchPreview
	}
	return changed
}

// watchLocalPaths batches the events emitted by one save or checkout.
// Register directory watches before reading so an atomic replacement is seen.
func watchLocalPaths(ctx context.Context, dirs []string, initial uint8, changed func(fsnotify.Event) uint8, refresh func(uint8)) {
	watch, err := fsnotify.NewWatcher()
	if err != nil {
		refresh(initial)
		return
	}
	defer watch.Close()
	watched := false
	for _, dir := range dirs {
		if watch.Add(dir) == nil {
			watched = true
		}
	}
	if ctx.Err() != nil {
		return
	}
	refresh(initial)
	if !watched {
		return
	}
	var pending uint8
	var tick <-chan time.Time
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-watch.Events:
			if !ok {
				return
			}
			pending |= changed(e)
		case _, ok := <-watch.Errors:
			if !ok {
				return
			}
			pending |= initial
		case <-tick:
			refresh(pending)
			pending, tick = 0, nil
		}
		if pending != 0 && tick == nil {
			timer.Reset(90 * time.Millisecond)
			tick = timer.C
		}
	}
}
