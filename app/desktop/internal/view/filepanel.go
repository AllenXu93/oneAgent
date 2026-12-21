package view

import (
	"bytes"
	"cmp"
	"fmt"
	"image"
	"io"
	"math"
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

const fileListPercent float32 = 38

type fileScope struct {
	key, cwd, machine string
	remote            bool
}

type filePanel struct {
	scope         fileScope
	origin        model.Session
	standalone    bool
	mode          int
	dir           *panelPath
	preview       *panelPath
	list          *ui.ListState
	sessionList   ui.ListState
	listPercent   float32
	listCollapsed bool
	filesDetail   *model.Detail
	files         []sessionFile
	format        int
	scroll        ui.ScrollState
	renderer      markdown.Options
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
	markdown    string
	reading     bool
	reread      bool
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
	scope := a.fileScope()
	p := a.filePane
	if p == nil || p.scope != scope || p.origin.Key != "" || p.standalone {
		if scope.remote {
			mode = conversationFiles
		}
		p = &filePanel{scope: scope, listPercent: fileListPercent}
		a.filePane = p
	}
	p.mode = mode
	return p
}

func (a *App) showConversationFiles(s model.Session) *filePanel {
	if s.Key == a.selected {
		return a.showFiles(conversationFiles)
	}
	p := &filePanel{scope: a.fileScope(), origin: s, mode: conversationFiles, listPercent: fileListPercent}
	a.filePane = p
	return p
}

// expandWorkingDirectory is also used from the toolbox path row. There
// the path means the session root, even after browsing into a subfolder.
func (a *App) expandWorkingDirectory() {
	a.dismissResultForFile()
	p := a.showFiles(workspaceFiles)
	p.listCollapsed = false
	p.dir = nil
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
	}
}

func (p *filePanel) directoryScope() fileScope {
	if s := p.origin; s.Key != "" {
		return fileScope{key: s.Key, cwd: s.CWD, machine: s.Machine, remote: s.Remote}
	}
	return p.scope
}

func (a *App) browseFolder(path string) {
	p := &filePanel{scope: a.fileScope(), standalone: true, listPercent: fileListPercent}
	a.filePane = p
	a.readPanelPath(p, path, true)
}

func (a *App) readPanelPath(p *filePanel, path string, directory bool) {
	a.readPanelPathAtLine(p, path, directory, 0)
}

func (a *App) readPanelPathAtLine(p *filePanel, path string, directory bool, line int) {
	path = filepath.Clean(path)
	if !directory && (p.standalone || !p.directoryScope().remote) && a.openLocalMedia(path) {
		return
	}
	a.readPathInPane(p, path, directory, line)
}

func (a *App) readPathInPane(p *filePanel, path string, directory bool, line int) {
	if !directory && p.preview != nil && p.preview.path == path {
		p.preview.targetLine, p.preview.jumpToLine = line, line > 0
		if line > 0 {
			p.format = 1
		}
		if scope := p.directoryScope(); !scope.remote || p.standalone {
			a.reloadPanelPath(p, p.preview, false)
		}
		return
	}
	item := &panelPath{path: path, loading: true, targetLine: line, jumpToLine: line > 0}
	if directory {
		p.dir, p.preview, p.list = item, nil, &ui.ListState{}
	} else {
		p.preview = item
		p.format, p.scroll = 0, ui.ScrollState{}
		if line > 0 {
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
			if u, err := url.Parse(dest); err == nil && (u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "mailto") {
				a.openTarget(dest)
			} else if target, line, ok := fileTargetAtLine(dest, filepath.Dir(path)); ok {
				a.readPanelPathAtLine(p, target, false, line)
			}
		}
	}
	if scope := p.directoryScope(); scope.remote && !p.standalone {
		item.loading = false
		item.message = "文件位于远端机器 " + scope.machine
		return
	}
	a.reloadPanelPath(p, item, directory)
}

func (a *App) reloadPanelPath(p *filePanel, item *panelPath, directory bool) {
	if item.reading {
		item.reread = true
		return
	}
	item.reading = true
	path := item.path
	read := func() {
		result := readPanelContent(path, directory)
		a.onMain(func() {
			if a.filePane != p {
				return
			}
			if directory && p.dir != item || !directory && p.preview != item {
				return
			}
			reread := item.reread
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
			if !directory && result.directory {
				p.mode, p.dir, p.preview, p.list = workspaceFiles, item, nil, &ui.ListState{}
				p.listCollapsed = false
			}
			if reread {
				a.reloadPanelPath(p, item, directory || result.directory)
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}
	if a.win == nil {
		read()
	} else {
		go read()
	}
}

func readPanelContent(path string, directory bool) (item panelPath) {
	const textLimit = 256 << 10
	const imageLimit = 16 << 20
	item.path = path
	info, err := os.Stat(path)
	if err != nil {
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

func (a *App) filePanelView(c *ui.Context, p *filePanel) {
	if p.listCollapsed {
		a.filePreview(c, p)
		return
	}
	t := c.Theme()
	list := func() {
		ui.Column(c).Fill().Clip().Background(t.Surface).Children(func() {
			ui.Row(c).FillWidth().Padding(8, 8).Gap(4).AlignItems(ui.Center).Wrap().Children(func() {
				if p.standalone {
					ui.Text(c, "本机目录").FontSize(12).Bold()
				} else {
					ui.Segmented(c, &p.mode, "工作目录", "会话文件").FontSize(11)
				}
				ui.Spacer(c)
				label, tip := "×", "关闭文件面板"
				if p.preview != nil {
					label, tip = "‹", "收起文件栏"
				}
				if fileButton(c, label, tip).Clicked() {
					a.toggleFileList()
				}
			})
			ui.Divider(c)
			if p.mode == conversationFiles {
				a.conversationFileList(c, p)
			} else {
				a.directoryFileList(c, p)
			}
		})
	}
	if p.preview == nil {
		list()
		return
	}
	ui.SplitPercent(c, &p.listPercent, list, func() { a.filePreview(c, p) }).SplitReset(fileListPercent).Fill()
}

func (a *App) directoryFileList(c *ui.Context, p *filePanel) {
	scope := p.directoryScope()
	if p.dir == nil && !scope.remote && filepath.IsAbs(localWorkingDir(scope.cwd)) {
		preview := p.preview
		a.readPanelPath(p, localWorkingDir(scope.cwd), true)
		p.preview = preview
	}
	dir := p.dir
	if dir == nil {
		msg := "这个会话没有本机工作目录"
		if scope.remote {
			msg = "工作目录位于远端机器 " + scope.machine
		}
		filePanelNote(c, msg)
		return
	}
	if roots := a.filePanelRoots(p, scope); len(roots) > 1 {
		t := c.Theme()
		ui.Row(c).FillWidth().Padding(6, 8, 2, 8).Gap(4).Wrap().AlignItems(ui.Center).Children(func() {
			for _, root := range roots {
				active := sameOrUnderDir(dir.path, root)
				btn := ui.ButtonBase(c).Padding(3, 7).Radius(5).Tooltip(root)
				if active {
					btn.Background(t.Selection)
				} else if btn.Hovered() {
					btn.Background(t.SurfaceHover)
				}
				btn.Children(func() {
					ui.Text(c, filepath.Base(root)).FontSize(10.5).FontWeight(600).SingleLine()
				})
				if btn.Clicked() && filepath.Clean(dir.path) != filepath.Clean(root) {
					a.readPanelPath(p, root, true)
				}
			}
		})
	}
	ui.Row(c).FillWidth().Padding(7, 10).Gap(5).AlignItems(ui.Center).Children(func() {
		parent := filepath.Dir(dir.path)
		if fileButton(c, "←", "上一级").Disabled(parent == dir.path).Clicked() {
			a.readPanelPath(p, parent, true)
		}
		a.dirBreadcrumb(c, p, scope, dir.path)
		if fileButton(c, "刷新", "刷新目录").Clicked() {
			a.reloadPanelPath(p, dir, true)
		}
	})
	switch {
	case dir.loading:
		filePanelNote(c, "正在读取目录…")
	case dir.message != "":
		filePanelNote(c, dir.message)
	case len(dir.entries) == 0:
		filePanelNote(c, "空文件夹")
	default:
		c.Key(dir.path)
		ui.List(c, p.list, len(dir.entries), func(i int) {
			e := dir.entries[i]
			a.fileRow(c, p, filepath.Join(dir.path, e.Name()), "", e.IsDir())
		}).Grow(1).FillWidth().Padding(2, 6, 8)
	}
}

// dirBreadcrumb is the directory navigation: the whole path from the
// session's working directory down to the open folder, every step a click
// away, instead of a lone basename.
func (a *App) dirBreadcrumb(c *ui.Context, p *filePanel, scope fileScope, path string) {
	t := c.Theme()
	crumbs := dirCrumbs(localWorkingDir(scope.cwd), path)
	ui.Row(c).Gap(1).AlignItems(ui.Center).Grow(1).MinWidth(0).Wrap().Children(func() {
		for i, crumb := range crumbs {
			if i > 0 && crumbs[i-1] != string(filepath.Separator) {
				ui.Text(c, "/").FontSize(10).TextColor(tint(t.TextMuted, 0.55))
			}
			label := filepath.Base(crumb)
			if crumb == string(filepath.Separator) {
				label = "/"
			}
			if i == len(crumbs)-1 {
				ui.Text(c, label).FontSize(11).FontWeight(600).SingleLine()
				continue
			}
			target := crumb
			seg := ui.Row(c).Padding(1, 3).Radius(4)
			if seg.Hovered() {
				seg.Background(t.SurfaceHover)
			}
			seg.Children(func() {
				ui.Text(c, label).FontSize(10.5).TextColor(t.TextMuted).SingleLine()
			})
			if seg.Clicked() {
				a.readPanelPath(p, target, true)
			}
		}
	})
}

// dirCrumbs is the chain of directories from the session's working directory
// down to path, both inclusive. A path outside the working directory crumbs
// from the filesystem root instead.
func dirCrumbs(cwd, path string) []string {
	root, path := filepath.Clean(cwd), filepath.Clean(path)
	if cwd == "" || !sameOrUnderDir(path, root) {
		root = string(filepath.Separator)
	}
	crumbs := []string{path}
	for cur := path; cur != root; {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		crumbs = append([]string{parent}, crumbs...)
		cur = parent
	}
	return crumbs
}

func (a *App) conversationFileList(c *ui.Context, p *filePanel) {
	if scope := p.directoryScope(); scope.remote {
		filePanelNote(c, "远端 · "+scope.machine)
	}
	d := a.detail
	if p.origin.Key != "" {
		d = nil
		if h := a.reviews.histories[p.origin.Key]; h != nil {
			d = h.detail
		}
	}
	if d == nil {
		return
	}
	if p.filesDetail != d {
		p.files, p.filesDetail = sessionFiles(d), d
	}
	if len(p.files) == 0 {
		filePanelNote(c, "这段对话还没有可识别的文件")
		return
	}
	ui.List(c, &p.sessionList, len(p.files), func(i int) {
		f := p.files[i]
		a.fileRow(c, p, f.Path, f.Origin, false)
	}).Grow(1).FillWidth().Padding(5, 6, 8)
}

func (a *App) fileRow(c *ui.Context, p *filePanel, path, origin string, directory bool) {
	t := c.Theme()
	row := ui.ButtonBase(c).FillWidth().Clip().Padding(6, 8).Radius(5).Gap(7).AlignItems(ui.Center).Tooltip(path)
	if p.preview != nil && p.preview.path == path {
		row.Background(t.Selection)
	} else if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		mark := fileMark
		if directory {
			mark = folderMark
		}
		ui.Icon(c, mark).Size(13, 13).TextColor(t.TextMuted)
		ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
			ui.Text(c, filepath.Base(path)).FontSize(12).SingleLine().TruncateMiddle().FillWidth()
			if origin != "" {
				parent := filepath.Base(filepath.Dir(path))
				ui.Text(c, origin+" · "+parent).FontSize(10).TextColor(t.TextMuted).SingleLine().TruncateMiddle().FillWidth()
			}
		})
		if directory {
			ui.Icon(c, chevronRightMark).Size(11, 11).TextColor(t.TextMuted)
		}
	})
	if row.Clicked() {
		a.readPanelPath(p, path, directory)
	}
	row.ContextMenu(func(m *ui.Menu) {
		if m.Item("复制路径").Chosen() {
			c.WriteClipboard(path)
		}
	})
}

func (a *App) filePreview(c *ui.Context, p *filePanel) {
	item := p.preview
	if item == nil {
		return
	}
	t := c.Theme()
	ui.Column(c).Fill().Clip().Background(t.Background).Children(func() {
		ui.Column(c).FillWidth().Padding(6, 10).Gap(4).Children(func() {
			ui.Row(c).FillWidth().Gap(5).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, fileMark).Size(13, 13).TextColor(t.TextMuted)
				ui.Text(c, filepath.Base(item.path)).FontSize(12).Bold().SingleLine().TruncateMiddle().Grow(1).MinWidth(0).Tooltip(item.path)
				if fileButton(c, "×", "关闭预览").Clicked() {
					p.preview = nil
					if p.listCollapsed {
						a.filePane = nil
					}
				}
			})
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				if p.listCollapsed && fileButton(c, "展开文件栏", "展开文件栏").Clicked() {
					a.toggleFileList()
				}
				if item.markdown != "" {
					ui.Segmented(c, &p.format, "预览", "源码").FontSize(11)
				}
				if item.image != nil {
					if iw, ih := ui.ImageSize(item.image); iw > 0 && ih > 0 {
						ui.Text(c, fmt.Sprintf("%d × %d", int(math.Round(float64(iw))), int(math.Round(float64(ih))))).
							FontSize(10.5).TextColor(t.TextMuted).SingleLine()
					}
				}
				ui.Spacer(c)
				if item.image != nil && fileButton(c, "全窗预览", "全窗放大预览图片").Clicked() {
					a.openFilePanelLightbox(p)
				}
				if fileButton(c, "复制路径", "复制文件路径").Clicked() {
					c.WriteClipboard(item.path)
				}
			})
		})
		ui.Divider(c)
		switch {
		case item.loading:
			filePanelNote(c, "正在读取文件…")
		case item.message != "":
			filePanelNote(c, item.message)
			if item.unsupported {
				ui.Row(c).Padding(0, 10).Children(func() {
					if fileButton(c, "用系统应用打开", "用系统应用打开").Clicked() {
						a.openTarget(item.path)
					}
				})
			}
		case item.code != nil:
			if item.truncated {
				filePanelNote(c, "显示文件前 256 KiB")
			}
			c.Key(item.path)
			if item.markdown != "" && p.format == 0 {
				p.renderer.Theme = a.md.Theme
				ui.Scroll(c).Grow(1).MinHeight(0).FillWidth().TrackScroll(&p.scroll).Children(func() {
					ui.Column(c).FillWidth().Padding(12, 14).Children(func() {
						col := ui.Column(c).FillWidth()
						width := col.LayoutBounds().W
						col.Children(func() {
							cfg := mathInlineConfigFor(&p.renderer, markdownOptionSize(&p.renderer, c), width)
							markdown.View(c, mathSanitizeCachedWidth(item.markdown, cfg).text, &p.renderer).FillWidth()
						})
					})
				})
			} else {
				code := item.code
				line := item.targetLine
				code.NoActiveLine = line > 0
				code.LineBackgrounds = nil
				if line > code.Buffer.LineCount() {
					filePanelNote(c, fmt.Sprintf("第 %d 行不在当前文件预览范围内", line))
				} else if line > 0 {
					if item.jumpToLine && !item.reading {
						code.GoTo(editor.Pos{Line: line - 1})
						item.jumpToLine = false
					}
					if a.theme != paperPalette {
						code.LineBackgrounds = []editor.LineBackground{{
							First: line - 1, Last: line - 1, Color: a.colors(c).chatLink.Alpha(0.17),
						}}
					}
				}
				editor.View(c, code).Grow(1).FillWidth()
			}
		case item.image != nil:
			a.embeddedImageView(c, &item.view, item.image, func() {
				a.openFilePanelLightbox(p)
			})
		}
	})
}

func fileButton(c *ui.Context, label, description string) ui.Element {
	return ui.Button(c, label).Padding(3, 6).FontSize(11).Label(description)
}

func filePanelNote(c *ui.Context, text string) {
	ui.Text(c, text).FontSize(11).TextColor(c.Theme().TextMuted).FillWidth().Padding(8, 10)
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
	var dirs []string
	for _, w := range a.workspaces {
		matched := wsName != "" && w.Name == wsName
		if !matched && cwd != "" {
			for _, d := range w.Directories() {
				if d != "" && sameOrUnderDir(cwd, d) {
					matched = true
					break
				}
			}
		}
		if matched {
			dirs = w.Directories()
			break
		}
	}
	if len(dirs) <= 1 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(path string) {
		path = strings.TrimSpace(path)
		if !filepath.IsAbs(path) {
			return
		}
		clean := filepath.Clean(path)
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	add(cwd)
	for _, d := range dirs {
		add(d)
	}
	return out
}

func sameOrUnderDir(path, root string) bool {
	path, root = filepath.Clean(path), filepath.Clean(root)
	if path == root {
		return true
	}
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
