package view

import (
	"context"
	"os"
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
				a.checkPreview(p, p.preview)
			}
		})
	})
}

// The first watch callback also runs on registration. Compare with the
// opened descriptor so reattaching a watch is quiet and atomic saves are seen.
func (a *App) checkPreview(p *filePanel, item *panelPath) {
	if item.loading || item.reading || p.directoryScope().remote && !p.standalone {
		return
	}
	item.check++
	check, path, version := item.check, item.path, item.version
	a.background(func() {
		change := previewChange(path, version)
		a.onMain(func() {
			if a.filePane == p && p.preview == item && item.check == check && item.change != change {
				item.change = change
				a.invalidate()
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

func previewChange(path string, version os.FileInfo) string {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		if version != nil {
			return "文件暂时无法读取，已保留原预览"
		}
	} else if !sameFileIdentity(info, version) {
		return "文件已更新"
	}
	return ""
}

// Only the visible local bitmap is watched. Published assets and immutable
// result versions have no local snapshot and must not follow a disk path.
type imageSnapshot struct {
	path    string
	version os.FileInfo
	change  string
	cancel  context.CancelFunc
}

func (a *App) syncImageWatch(snapshot *imageSnapshot) {
	if a.imageWatch == snapshot {
		return
	}
	if a.imageWatch != nil {
		a.imageWatch.cancel()
		a.imageWatch = nil
	}
	if snapshot == nil || a.win == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	snapshot.cancel = cancel
	a.imageWatch = snapshot
	w := filePanelWatch{preview: snapshot.path}
	go watchLocalPaths(ctx, []string{filepath.Dir(snapshot.path)}, watchPreview, w.changed, func(_ uint8) {
		change := previewChange(snapshot.path, snapshot.version)
		mygo.RunOnMain(func() {
			if ctx.Err() == nil && a.imageWatch == snapshot && snapshot.change != change {
				snapshot.change = change
				a.invalidate()
			}
		})
	})
}

func (a *App) activeImageSnapshot() *imageSnapshot {
	if lb := a.lightbox; lb != nil && lb.index >= 0 && lb.index < len(lb.items) {
		return lb.items[lb.index].snapshot
	}
	if p := a.results.preview; p != nil {
		return p.snapshot
	}
	return nil
}
