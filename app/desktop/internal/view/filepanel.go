package view

import (
	"bytes"
	"cmp"
	"image"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

const (
	workspaceFiles = iota
	conversationFiles
)

type fileScope struct {
	key, cwd, machine string
	remote            bool
}

type filePanel struct {
	scope       fileScope
	origin      model.Session
	standalone  bool
	mode        int
	dir         *panelPath
	preview     *panelPath
	list        *ui.ListState
	sessionList ui.ListState
	split       float32
	filesDetail *model.Detail
	files       []sessionFile
}

type panelPath struct {
	path        string
	loading     bool
	directory   bool
	entries     []os.DirEntry
	code        *editor.State
	image       ui.ImageSource
	message     string
	truncated   bool
	unsupported bool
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
		p = &filePanel{scope: scope, split: 38}
		a.filePane = p
	}
	p.mode = mode
	return p
}

func (a *App) showConversationFiles(s model.Session) *filePanel {
	if s.Key == a.selected {
		return a.showFiles(conversationFiles)
	}
	p := &filePanel{scope: a.fileScope(), origin: s, mode: conversationFiles, split: 38}
	a.filePane = p
	return p
}

func (p *filePanel) directoryScope() fileScope {
	if s := p.origin; s.Key != "" {
		return fileScope{key: s.Key, cwd: s.CWD, machine: s.Machine, remote: s.Remote}
	}
	return p.scope
}

func (a *App) browseFolder(path string) {
	p := &filePanel{scope: a.fileScope(), standalone: true, split: 38}
	a.filePane = p
	a.readPanelPath(p, path, true)
}

func (a *App) readPanelPath(p *filePanel, path string, directory bool) {
	item := &panelPath{path: path, loading: true}
	if directory {
		p.dir, p.preview, p.list = item, nil, &ui.ListState{}
	} else {
		p.preview = item
	}
	if scope := p.directoryScope(); scope.remote && !p.standalone {
		item.loading = false
		item.message = "文件位于远端机器 " + scope.machine
		return
	}
	read := func() {
		result := readPanelContent(path, directory)
		a.onMain(func() {
			if a.filePane != p || p.scope != a.fileScope() {
				return
			}
			if directory && p.dir != item || !directory && p.preview != item {
				return
			}
			*item = result
			if !directory && result.directory {
				p.mode, p.dir, p.preview, p.list = workspaceFiles, item, nil, &ui.ListState{}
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
	buf := editor.NewBuffer(string(data))
	if lang := editor.LanguageFor(path); lang != nil {
		buf.SetLanguage(lang)
	}
	item.code = &editor.State{Buffer: buf, ReadOnly: true, SoftWrap: true, NoScrollPastEnd: true, Label: "文件内容"}
	return
}

func (a *App) filePanelView(c *ui.Context, p *filePanel) {
	t := c.Theme()
	ui.Column(c).Fill().Clip().Background(t.Surface).Children(func() {
		ui.Row(c).FillWidth().Padding(8, 10).Gap(6).AlignItems(ui.Center).Children(func() {
			if p.standalone {
				ui.Text(c, "本机目录").FontSize(12).Bold()
			} else {
				ui.Segmented(c, &p.mode, "工作目录", "会话文件").FontSize(11)
			}
			ui.Spacer(c)
			if fileButton(c, "关闭", "关闭文件面板").Clicked() {
				a.filePane = nil
			}
		})
		ui.Divider(c)
		list := func() {
			if p.mode == conversationFiles {
				a.conversationFileList(c, p)
			} else {
				a.directoryFileList(c, p)
			}
		}
		if p.preview == nil {
			list()
			return
		}
		ui.SplitVerticalPercent(c, &p.split, list, func() {
			a.filePreview(c, p)
		}).SplitReset(38).Grow(1).FillWidth()
	})
}

func (a *App) directoryFileList(c *ui.Context, p *filePanel) {
	scope := p.directoryScope()
	if p.dir == nil && !scope.remote && filepath.IsAbs(scope.cwd) {
		preview := p.preview
		a.readPanelPath(p, scope.cwd, true)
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
	ui.Row(c).FillWidth().Padding(7, 10).Gap(5).AlignItems(ui.Center).Children(func() {
		parent := filepath.Dir(dir.path)
		if fileButton(c, "↑", "上一级").Disabled(parent == dir.path).Clicked() {
			a.readPanelPath(p, parent, true)
		}
		ui.Text(c, filepath.Base(dir.path)).FontSize(11).FontWeight(600).SingleLine().Grow(1).Tooltip(dir.path)
		if fileButton(c, "刷新", "刷新目录").Clicked() {
			a.readPanelPath(p, dir.path, true)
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
		ui.Text(c, filepath.Base(path)).FontSize(12).Grow(1).SingleLine()
		if directory {
			ui.Icon(c, chevronRightMark).Size(11, 11).TextColor(t.TextMuted)
		} else if origin != "" {
			ui.Text(c, origin).FontSize(10).TextColor(t.TextMuted)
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
		ui.Row(c).FillWidth().Padding(6, 10).Gap(5).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, fileMark).Size(13, 13).TextColor(t.TextMuted)
			ui.Text(c, filepath.Base(item.path)).FontSize(12).Bold().SingleLine().Grow(1).Tooltip(item.path)
			if fileButton(c, "复制路径", "复制文件路径").Clicked() {
				c.WriteClipboard(item.path)
			}
			if fileButton(c, "×", "关闭预览").Clicked() {
				p.preview = nil
			}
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
			editor.View(c, item.code).Grow(1).FillWidth()
		case item.image != nil:
			ui.Row(c).Grow(1).FillWidth().Padding(10).Children(func() {
				ui.Image(c, item.image).Fill().Fit(ui.Contain)
			})
		}
	})
}

func fileButton(c *ui.Context, label, description string) ui.Element {
	return ui.Button(c, label).Padding(3, 6).FontSize(11).Label(description).Tooltip(description)
}

func filePanelNote(c *ui.Context, text string) {
	ui.Text(c, text).FontSize(11).TextColor(c.Theme().TextMuted).FillWidth().Padding(8, 10)
}
