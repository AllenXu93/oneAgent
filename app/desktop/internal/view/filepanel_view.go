package view

import (
	"fmt"
	"math"
	"path/filepath"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
)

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
	col := ui.Column(c).Fill()
	panelW := col.LayoutBounds().W
	col.Children(func() {
		maxList := fileListWidthMax
		if panelW > 0 {
			maxList = min(fileListWidthMax, max(fileListWidthMin, min(panelW*0.45, panelW-241)))
		}
		if p.listWidth <= 0 {
			p.listWidth = fileListWidthDefault
		}
		if p.listLastWidth > 0 && p.listSplitWidth != p.listLastWidth {
			p.listWidth = clampFloat32(p.listSplitWidth, fileListWidthMin, maxList)
		}
		p.listSplitWidth = clampFloat32(p.listWidth, fileListWidthMin, maxList)
		p.listLastWidth = p.listSplitWidth
		ui.Split(c, &p.listSplitWidth, list, func() { a.filePreview(c, p) }).
			SplitReset(min(fileListWidthDefault, maxList)).Fill()
	})
}

func (a *App) directoryFileList(c *ui.Context, p *filePanel) {
	scope := p.directoryScope()
	if !scope.remote || p.standalone {
		if p.revealPending && p.revealPath != "" {
			a.syncPanelDirToFile(p, p.revealPath, true)
		} else if p.dir == nil {
			targetDir, reveal := "", ""
			if p.preview != nil && !p.preview.unavailable && filepath.IsAbs(p.preview.path) {
				targetDir, reveal = filepath.Dir(p.preview.path), p.preview.path
			}
			if targetDir == "" && filepath.IsAbs(localWorkingDir(scope.cwd)) {
				targetDir = localWorkingDir(scope.cwd)
			}
			if targetDir != "" {
				a.openPanelDirectory(p, targetDir, reveal)
			}
		}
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
		if iconAction(c, backMark, "上一级", "上一级").Disabled(parent == dir.path).Clicked() {
			a.readPanelPath(p, parent, true)
		}
		a.dirBreadcrumb(c, p, scope, dir.path)
		if iconAction(c, refreshMark, "刷新目录", "刷新目录").Clicked() {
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
			a.fileRow(c, p, filepath.Join(dir.path, e.Name()), "", e.IsDir(), true)
		}).Grow(1).FillWidth().Padding(2, 6, 8)
	}
}

// dirBreadcrumb is the directory navigation: the whole path from the matched
// workspace root or session's working directory down to the open folder.
func (a *App) dirBreadcrumb(c *ui.Context, p *filePanel, scope fileScope, path string) {
	t := c.Theme()
	root, _ := a.matchedPanelRoot(p, scope, path)
	crumbs := dirCrumbs(root, path)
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
	if p.filesDetail != d && !p.filesLoading {
		p.filesDetail, p.filesLoading = d, true
		a.loadSessionFiles(d, func(files []sessionFile) {
			p.filesLoading = false
			if a.filePane == p {
				p.files = files
			}
		})
	}
	if p.files == nil {
		filePanelNote(c, "正在读取会话文件…")
		return
	}
	if len(p.files) == 0 {
		filePanelNote(c, "这段对话还没有可识别的文件")
		return
	}
	ui.List(c, &p.sessionList, len(p.files), func(i int) {
		f := p.files[i]
		a.fileRow(c, p, f.Path, f.Origin, false, false)
	}).Grow(1).FillWidth().Padding(5, 6, 8)
}

func (a *App) fileRow(c *ui.Context, p *filePanel, path, origin string, directory, fromDirList bool) {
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
		if directory {
			a.openPanelDirectory(p, path, "")
		} else {
			a.openPanelFile(p, path, 0, !fromDirList)
		}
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
	scope := p.directoryScope()
	local := (!scope.remote || p.standalone) && !item.unavailable
	relDir := a.previewRelativeDir(p, scope, item.path)
	dirOffTarget := !p.listCollapsed && local && (p.mode != workspaceFiles || p.dir == nil || p.dir.path != filepath.Dir(item.path))
	ui.Column(c).Fill().Clip().Background(t.Background).Children(func() {
		ui.Column(c).FillWidth().Padding(6, 10).Gap(3).Children(func() {
			ui.Row(c).FillWidth().Gap(5).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, fileMark).Size(13, 13).TextColor(t.TextMuted)
				ui.Text(c, filepath.Base(item.path)).FontSize(12).Bold().SingleLine().TruncateMiddle().Grow(1).MinWidth(0).Tooltip(item.path)
				inspectorExpandButton(c, &p.expanded)
				if iconAction(c, xMark, "关闭预览", "关闭预览").Clicked() {
					p.expanded = false
					p.preview, p.opening = nil, nil
					if p.listCollapsed {
						a.filePane = nil
					}
				}
			})
			if relDir != "" {
				tip := item.path
				if local {
					tip = "点击在左侧目录中定位 · " + item.path
				}
				pathBtn := ui.ButtonBase(c).FillWidth().Clip().Padding(1, 4).Radius(4).AlignItems(ui.Center).
					Label("文件目录 · " + relDir).Tooltip(tip)
				if local && pathBtn.Hovered() {
					pathBtn.Background(t.SurfaceHover)
				}
				pathBtn.Children(func() {
					ui.Text(c, relDir).FontSize(10.5).TextColor(t.TextMuted).SingleLine().TruncateMiddle().FillWidth()
				})
				if local && pathBtn.Clicked() {
					a.locateFileInDirectory(p, item.path)
				}
			}
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Wrap().Children(func() {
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
				if dirOffTarget && fileButton(c, "定位", "在左侧目录中定位当前文件").Clicked() {
					a.locateFileInDirectory(p, item.path)
				}
				if item.image != nil && fileButton(c, "全窗预览", "全窗放大预览图片").Clicked() {
					a.openFilePanelLightbox(p)
				}
				if fileButton(c, "复制路径", "复制文件路径").Clicked() {
					c.WriteClipboard(item.path)
				}
			})
		})
		ui.Divider(c)
		if item.change != "" {
			ui.Row(c).FillWidth().Padding(6, 10).Gap(8).Wrap().AlignItems(ui.Center).Background(t.SurfaceHover).Children(func() {
				ui.Text(c, item.change).FontSize(12).TextColor(t.Text)
				ui.Spacer(c)
				if item.reading {
					ui.Text(c, "正在加载…").FontSize(12).TextColor(t.TextMuted)
				} else if fileButton(c, "加载最新版", "加载最新版").Clicked() {
					a.reloadPanelPath(p, item, false)
				}
			})
		}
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
