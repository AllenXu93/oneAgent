package view

import (
	"bytes"
	"cmp"
	"image"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
)

const (
	workspaceFiles = iota
	conversationFiles
)

const (
	fileListWidthDefault float32 = 240
	fileListWidthMin     float32 = 160
	fileListWidthMax     float32 = 360
)

type fileScope struct {
	key, cwd, machine string
	remote            bool
}

type filePanel struct {
	assistantThread string
	scope           fileScope
	origin          model.Session
	standalone      bool
	mode            int
	dir             *panelPath
	preview         *panelPath
	opening         *panelPath
	list            *ui.ListState
	sessionList     ui.ListState
	listWidth       float32
	listSplitWidth  float32
	listLastWidth   float32
	listCollapsed   bool
	expanded        bool
	revealPath      string
	revealPending   bool
	filesDetail     *model.Detail
	filesLoading    bool
	files           []sessionFile
	format          int
	scroll          ui.ScrollState
	renderer        markdown.Options
}

type panelPath struct {
	path        string
	loading     bool
	directory   bool
	entries     []os.DirEntry
	code        *editor.State
	image       ui.ImageSource
	view        imageViewport
	message     string
	truncated   bool
	unsupported bool
	unavailable bool
	markdown    string
	reading     bool
	reread      bool
	version     os.FileInfo
	check       uint64
	change      string
	targetLine  int
	jumpToLine  bool
}

func (a *App) fileScope() fileScope {
	scope := fileScope{key: a.selected}
	if a.detail != nil {
		s := a.detail.Session
		scope.cwd, scope.machine, scope.remote = s.CWD, s.Machine, s.Remote
	}
	return scope
}

func (a *App) showFiles(mode int) *filePanel {
	if a.btw != nil {
		a.btw.collapsed = true
	}
	scope := a.fileScope()
	p := a.filePane
	if p == nil || p.scope != scope || p.origin.Key != "" || p.standalone {
		if scope.remote {
			mode = conversationFiles
		}
		p = &filePanel{scope: scope, listWidth: fileListWidthDefault}
		a.filePane = p
	}
	p.mode = mode
	return p
}

func (a *App) showConversationFiles(s model.Session) *filePanel {
	if s.Key == a.selected {
		return a.showFiles(conversationFiles)
	}
	p := &filePanel{scope: a.fileScope(), origin: s, mode: conversationFiles, listWidth: fileListWidthDefault}
	a.filePane = p
	return p
}

// expandWorkingDirectory is also used from the toolbox path row. There
// the path means the session root, even after browsing into a subfolder.
func (a *App) expandWorkingDirectory() {
	a.dismissResultForFile()
	p := a.showFiles(workspaceFiles)
	p.listCollapsed = false
	p.revealPath, p.revealPending = "", false
	if scope := p.directoryScope(); !scope.remote && filepath.IsAbs(localWorkingDir(scope.cwd)) {
		a.openPanelDirectory(p, localWorkingDir(scope.cwd), "")
	} else {
		p.dir = nil
	}
}

func (a *App) toggleWorkspaceDirectory() {
	if a.results.panel != nil {
		a.expandWorkingDirectory()
		return
	}
	p := a.filePane
	if p != nil && !p.standalone && !p.scope.remote && p.mode != workspaceFiles {
		p.mode = workspaceFiles
		p.listCollapsed = false
		if p.preview != nil {
			a.locateFileInDirectory(p, p.preview.path)
		}
		return
	}
	a.toggleFileList()
}

func (a *App) toggleFileList() {
	p := a.filePane
	switch {
	case p == nil:
		a.showFiles(workspaceFiles)
	case p.preview == nil:
		a.filePane = nil
	default:
		p.listCollapsed = !p.listCollapsed
		if !p.listCollapsed && p.mode == workspaceFiles {
			a.locateFileInDirectory(p, p.preview.path)
		}
	}
}

func (p *filePanel) directoryScope() fileScope {
	if s := p.origin; s.Key != "" {
		return fileScope{key: s.Key, cwd: s.CWD, machine: s.Machine, remote: s.Remote}
	}
	return p.scope
}

func (a *App) browseFolder(path string) {
	if a.btw != nil {
		a.btw.collapsed = true
	}
	a.closeBoard()
	p := &filePanel{scope: a.fileScope(), standalone: true, listWidth: fileListWidthDefault}
	a.filePane = p
	a.openPanelDirectory(p, path, "")
}

func (a *App) openPanelDirectory(p *filePanel, path, revealPath string) {
	path = filepath.Clean(path)
	item := &panelPath{path: path, loading: true, directory: true}
	p.dir, p.list = item, &ui.ListState{}
	p.revealPath = revealPath
	p.revealPending = revealPath != ""
	if scope := p.directoryScope(); scope.remote && !p.standalone {
		item.loading = false
		item.message = "文件位于远端机器 " + scope.machine
		return
	}
	a.reloadPanelPath(p, item, true)
}

func (a *App) locateFileInDirectory(p *filePanel, targetFile string) {
	if p == nil || targetFile == "" || (p.preview != nil && p.preview.unavailable) {
		return
	}
	if scope := p.directoryScope(); scope.remote && !p.standalone {
		return
	}
	p.mode = workspaceFiles
	p.listCollapsed = false
	a.syncPanelDirToFile(p, targetFile, true)
}

func (a *App) syncPanelDirToFile(p *filePanel, targetFile string, center bool) {
	targetFile = filepath.Clean(targetFile)
	targetDir := filepath.Dir(targetFile)
	if !filepath.IsAbs(targetDir) {
		p.revealPending = false
		return
	}
	if p.dir != nil && p.dir.path == targetDir {
		if p.dir.loading {
			p.revealPath, p.revealPending = targetFile, true
			return
		}
		scrollPanelListToPath(p, targetFile, center)
		p.revealPending = false
		return
	}
	a.openPanelDirectory(p, targetDir, targetFile)
}

func scrollPanelListToPath(p *filePanel, targetFile string, center bool) {
	if p.dir == nil || p.list == nil || targetFile == "" || filepath.Dir(targetFile) != p.dir.path {
		return
	}
	base := filepath.Base(targetFile)
	for i, e := range p.dir.entries {
		if e.Name() == base {
			if center {
				p.list.ScrollTo(i, ui.Center)
			} else {
				p.list.ScrollIntoView(i)
			}
			return
		}
	}
}

func (a *App) readPanelPath(p *filePanel, path string, directory bool) {
	a.readPanelPathAtLine(p, path, directory, 0)
}

func (a *App) readPanelPathAtLine(p *filePanel, path string, directory bool, line int) {
	if directory {
		a.openPanelDirectory(p, path, "")
		return
	}
	a.openPanelFile(p, path, line, true)
}

func (a *App) readPathInPane(p *filePanel, path string, directory bool, line int) {
	if directory {
		a.openPanelDirectory(p, path, "")
		return
	}
	a.openPanelFileInPane(p, path, line, true)
}

func (a *App) openPanelFile(p *filePanel, path string, line int, syncDir bool) {
	a.fileRequest++
	path = filepath.Clean(path)
	scope := p.directoryScope()
	if (!scope.remote || p.standalone) && a.openLocalMedia(path) {
		return
	}
	a.openPanelFileInPane(p, path, line, syncDir)
}

func (a *App) openPanelFileInPane(p *filePanel, path string, line int, syncDir bool) {
	a.fileRequest++
	path = filepath.Clean(path)
	scope := p.directoryScope()
	local := !scope.remote || p.standalone
	if p.opening != nil && p.opening.path == path {
		p.opening.targetLine, p.opening.jumpToLine = line, line > 0
		return
	}
	p.opening = nil
	if p.preview != nil && p.preview.path == path && !p.preview.loading {
		p.preview.targetLine, p.preview.jumpToLine = line, line > 0
		if line > 0 {
			p.format = 1
		}
		if local {
			a.reloadPanelPath(p, p.preview, false)
			if syncDir {
				a.revealPanelFile(p, path)
			}
		}
		return
	}
	item := &panelPath{path: path, loading: true, targetLine: line, jumpToLine: line > 0}
	if !local {
		item.loading = false
		item.message = "文件位于远端机器 " + scope.machine
		p.preview = item
		return
	}
	// A link may name a directory. Keep the current preview and its renderer
	// alive until the read tells us what the user opened.
	p.opening = item
	dir := p.dir
	if p.preview == nil {
		p.preview = item
	}
	a.background(func() {
		result := readPanelContent(path, false)
		a.onMain(func() {
			a.finishPanelOpen(p, item, dir, result, syncDir)
		})
	})
}

func (a *App) finishPanelOpen(p *filePanel, item, dir *panelPath, result panelPath, syncDir bool) {
	if a.filePane != p || (p.opening != item && p.preview != item) {
		return
	}
	latest := p.opening == item
	if latest {
		p.opening = nil
	}
	if result.directory {
		if p.preview == item {
			p.preview = nil
		}
		if latest && dir == p.dir {
			p.mode, p.dir, p.list = workspaceFiles, &result, &ui.ListState{}
			p.listCollapsed = false
			p.revealPath, p.revealPending = "", false
		}
		if p.preview == nil && p.opening != nil {
			p.preview = p.opening
		}
	} else {
		reread := item.reread
		result.targetLine, result.jumpToLine = item.targetLine, item.jumpToLine
		*item = result
		a.setFilePreview(p, item)
		if syncDir && latest && p.dir == dir && !result.unavailable {
			a.revealPanelFile(p, item.path)
		}
		if reread {
			a.reloadPanelPath(p, item, false)
		} else {
			a.checkPreview(p, item)
		}
	}
}

func (a *App) revealPanelFile(p *filePanel, path string) {
	p.revealPath, p.revealPending = path, true
	if !p.listCollapsed && p.mode == workspaceFiles {
		a.syncPanelDirToFile(p, path, false)
	}
}

func (a *App) setFilePreview(p *filePanel, item *panelPath) {
	path := item.path
	p.preview = item
	p.format, p.scroll = 0, ui.ScrollState{}
	if item.targetLine > 0 {
		p.format = 1
	}
	a.configureMarkdownFor(&p.renderer, model.Session{CWD: filepath.Dir(path)})
	p.renderer.ShareSelection = false
	p.renderer.OnLink = func(dest string) {
		if p.preview != item {
			return
		}
		if strings.HasPrefix(dest, "#") {
			p.renderer.Anchor = dest
			p.renderer.AnchorVersion++
			return
		}
		if a.openSessionLink(model.Session{Machine: p.directoryScope().machine}, dest) {
			return
		}
		if u, err := url.Parse(dest); err == nil && (u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "mailto") {
			a.openTarget(dest)
		} else if target, line, ok := fileTargetAtLine(dest, filepath.Dir(path)); ok {
			a.openPanelFile(p, target, line, true)
		}
	}
}

func (a *App) reloadPanelPath(p *filePanel, item *panelPath, directory bool) {
	if item.reading || (!directory && item.loading) {
		item.reread = true
		return
	}
	item.reading = true
	item.check++
	path := item.path
	a.background(func() {
		result := readPanelContent(path, directory)
		a.onMain(func() {
			if a.filePane != p {
				return
			}
			if directory && p.dir != item || !directory && p.preview != item {
				return
			}
			reread := item.reread
			if !directory && item.version != nil && result.version == nil {
				item.reading, item.reread = false, false
				item.change = "文件暂时无法读取，已保留原预览"
				a.invalidate()
				return
			}
			result.check = item.check + 1
			if item.code != nil && result.code != nil {
				if next := result.code.Buffer.String(); next != item.code.Buffer.String() {
					item.code.Buffer.Set(next)
				}
				result.code = item.code
			}
			result.targetLine, result.jumpToLine = item.targetLine, item.jumpToLine
			if item.image != nil && result.image != nil {
				result.view = item.view
				result.view.syncSource(result.image, true)
			}
			*item = result
			if directory && p.revealPending && p.revealPath != "" && filepath.Dir(p.revealPath) == item.path {
				scrollPanelListToPath(p, p.revealPath, true)
				p.revealPending = false
			}
			if !directory && result.directory {
				p.mode, p.dir, p.preview, p.list = workspaceFiles, item, nil, &ui.ListState{}
				p.listCollapsed = false
				p.revealPath, p.revealPending = "", false
			}
			if reread {
				a.reloadPanelPath(p, item, directory || result.directory)
			} else if !directory && !result.directory {
				a.checkPreview(p, item)
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	})
}

func readPanelContent(path string, directory bool) (item panelPath) {
	const textLimit = 256 << 10
	const imageLimit = 16 << 20
	item.path = path
	info, err := os.Stat(path)
	if err != nil {
		item.unavailable = true
		item.message = "无法读取：" + err.Error()
		return
	}
	if !info.IsDir() && (directory || !info.Mode().IsRegular()) {
		item.message = "无法预览此路径"
		return
	}
	// A transcript path can be replaced between stat and open. Opening
	// without blocking keeps a named pipe from stalling a preview reader.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		item.message = "无法读取：" + err.Error()
		return
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		item.message = "无法读取：" + err.Error()
		return
	}
	if info.IsDir() {
		item.directory = true
		item.entries, err = f.ReadDir(-1)
		if err != nil {
			item.message = "无法读取目录：" + err.Error()
		}
		slices.SortFunc(item.entries, func(a, b os.DirEntry) int {
			if a.IsDir() != b.IsDir() {
				if a.IsDir() {
					return -1
				}
				return 1
			}
			return cmp.Compare(a.Name(), b.Name())
		})
		return
	}
	if directory || !info.Mode().IsRegular() {
		item.message = "无法预览此路径"
		return
	}
	svg := strings.EqualFold(filepath.Ext(path), ".svg")
	picture := isImagePath(path) || svg
	limit := textLimit
	if picture {
		limit = imageLimit
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit+1)))
	if err != nil {
		item.message = "无法读取：" + err.Error()
		return
	}
	item.version = info
	if picture {
		if len(data) > limit {
			item.message = "图片超过 16 MiB，无法预览"
			return
		}
		if svg {
			if src, err := ui.ParseSVG(data); err == nil {
				item.image = src
				return
			}
		} else if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
			if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 24_000_000/cfg.Height {
				item.message = "图片分辨率过高，无法预览"
				return
			}
			if src, err := ui.DecodeBitmap(data); err == nil {
				item.image = src
				return
			}
		}
		item.message, item.unsupported = "无法预览此图片格式", true
		return
	}
	if len(data) > textLimit {
		item.truncated = true
		data = data[:textLimit]
		for i := len(data) - 1; i >= len(data)-utf8.UTFMax; i-- {
			if utf8.RuneStart(data[i]) {
				if !utf8.FullRune(data[i:]) {
					data = data[:i]
				}
				break
			}
		}
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 || bytes.HasPrefix(data, []byte("%PDF-")) {
		item.message, item.unsupported = "此文件格式暂不支持内嵌预览", true
		return
	}
	if len(data) == 0 {
		item.message = "空文件"
		return
	}
	content := string(data)
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".markdown":
		item.markdown = content
	}
	buf := editor.NewBuffer(content)
	if lang := editor.LanguageFor(path); lang != nil {
		buf.SetLanguage(lang)
	}
	item.code = &editor.State{Buffer: buf, ReadOnly: true, SoftWrap: true, NoScrollPastEnd: true, Label: "文件内容"}
	return
}

func (a *App) filePanelRoots(p *filePanel, scope fileScope) []string {
	if p.standalone || scope.remote {
		return nil
	}
	cwd := localWorkingDir(scope.cwd)
	wsName := ""
	if p.origin.Key != "" {
		wsName = p.origin.Workspace
	} else if a.detail != nil {
		wsName = a.detail.Session.Workspace
	}
	dirs := a.workspaceDirs(wsName, cwd)
	if len(dirs) <= 1 {
		return nil
	}
	return normalizedFileRoots(cwd, dirs)
}

func (a *App) matchedPanelRoot(p *filePanel, scope fileScope, path string) (string, bool) {
	roots := a.filePanelRoots(p, scope)
	best := ""
	for _, r := range roots {
		if sameOrUnderDir(path, r) && len(r) > len(best) {
			best = r
		}
	}
	if best != "" {
		return best, len(roots) > 1
	}
	cwd := localWorkingDir(scope.cwd)
	if cwd != "" && sameOrUnderDir(path, cwd) {
		return filepath.Clean(cwd), len(roots) > 1
	}
	return "", len(roots) > 1
}

// previewRelativeDir formats the parent directory of filePath relative to its
// matched workspace root (with root name when the workspace has multiple roots)
// or session CWD, falling back to a ~/ shortened path outside the workspace.
func (a *App) previewRelativeDir(p *filePanel, scope fileScope, filePath string) string {
	dir := filepath.Dir(filepath.Clean(filePath))
	if dir == "" || dir == "." {
		return ""
	}
	if root, multiRoot := a.matchedPanelRoot(p, scope, dir); root != "" {
		rel, err := filepath.Rel(root, dir)
		if err == nil {
			rel = filepath.ToSlash(rel)
			if multiRoot {
				if rel == "." {
					return filepath.Base(root)
				}
				return filepath.Base(root) + "/" + rel
			}
			if rel == "." {
				return filepath.Base(root)
			}
			return rel
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && sameOrUnderDir(dir, home) {
		if rel, err := filepath.Rel(home, dir); err == nil {
			if rel == "." {
				return "~"
			}
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(dir)
}

func sameOrUnderDir(path, root string) bool {
	path, root = filepath.Clean(path), filepath.Clean(root)
	if path == root {
		return true
	}
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
