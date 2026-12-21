package view

import (
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

// View builds the window.
func (a *App) View(c *ui.Context) {
	a.imageFrame++
	a.imageInFrame = true
	defer func() {
		a.imageInFrame = false
		a.trimImageCache("", a.imageFrame)
	}()
	if a.win == nil {
		// Without a window the caller owns the state. Apply what work started
		// with go posted since the last frame, so this one reads it.
		a.drainMain()
	}
	// The window's own palette, applied on every frame so a change of the
	// appearance or the chosen skin shows at once. Prose gets the theme one
	// size up.
	t := themeFor(a.theme, c.Theme())
	c.SetTheme(t)
	// Menus are the window's own, not the desktop's: every select and context
	// menu carries the same type, spacing and hover as the rest of the app.
	c.SetMenuPresentation(ui.PopoverMenus)
	a.md.Theme = markdownTheme(t)
	if a.theme == paperPalette {
		for i := range a.md.Theme.Headings {
			if i > 0 {
				a.md.Theme.Headings[i].Size = 16.0 / 14
			}
		}
		a.md.Theme.Link = paperLight.fileInk
		a.md.Theme.LinkWeight = 650
		a.md.Theme.Mark = ui.Hex("#FFDD9C")
	} else {
		colors := a.colors(c)
		a.md.Theme.BlockSpacing = 1
		a.md.Theme.Link = colors.chatLink
		a.md.Theme.LinkWeight = 600
		for i := range a.md.Theme.Headings {
			a.md.Theme.Headings[i].Color = colors.chatHeading
		}
	}
	if a.isReadingPaper() && c.Shortcut(0, ui.KeyEscape) {
		a.readingSession = ""
	}
	// The sidebar's view switch also works with Command-1 and Command-2.
	if a.settings == nil {
		c.OnShortcut(ui.Cmd, ui.KeyR, func() {
			if !a.refreshing {
				a.refreshAsync(false)
			}
		})
		for i, key := range []ui.Key{ui.Key1, ui.Key2} {
			mode := []int{modeHome, int(tree.ByWorkspace)}[i]
			c.OnShortcut(ui.Cmd, key, func() {
				a.switchSidebarMode(mode)
			})
		}
	}
	width, _ := c.Size()
	a.layoutWidth = width
	// The split's own floor is a sliver; keep session rows readable.
	if a.sidebarWidth < sidebarWidthMin {
		a.sidebarWidth = sidebarWidthMin
	}
	narrowFiles := a.hasSidePane() && width-a.sidebarWidth < 680
	narrowPaper := a.theme == paperPalette && width < 880
	sidebarHidden := a.settings == nil && (a.sidebarCollapsed || narrowFiles ||
		a.isReadingPaper() || narrowPaper && !a.paperSidebarOpen)
	main := func() {
		ui.Column(c).Fill().Background(t.Background).Children(func() {
			if sidebarHidden && !a.isReadingPaper() {
				sidebarTitleBar(c, false, a.expandSidebar)
			} else if !a.headerShown() {
				// Pages with their own title strip sit at the top of the pane.
				dragBand(c)
			}
			ui.Column(c).FillWidth().Grow(1).Children(func() { a.sessionPanes(c) })
		})
	}
	if sidebarHidden {
		main()
	} else {
		ui.Split(c, &a.sidebarWidth, func() { a.sidebar(c) }, main).SplitReset(sidebarWidthMin).Fill()
	}
	a.completionCard(c)
	a.resultPreviewView(c)
	a.imageLightboxView(c)
}

// headerShown says the main pane supplies its own drag strip.
func (a *App) headerShown() bool {
	if a.settings != nil || a.newChat != nil {
		return false
	}
	return a.recap != nil || (a.detail != nil && !a.isReadingPaper() &&
		a.reviews.overview.NativeID == "")
}

// dragBand is the window's title bar area. The window hides its own bar and
// floats the controls over the sidebar, so every pane starts with a strip of
// its own that moves the window.
func dragBand(c *ui.Context) {
	if bar := c.TitleBar(); bar.Height > 0 {
		ui.Row(c).FillWidth().Height(bar.Height).DragWindow()
	}
}

func sidebarTitleBar(c *ui.Context, expanded bool, toggle func()) {
	bar := c.TitleBar()
	t := c.Theme()
	label := "展开侧边栏"
	if expanded {
		label = "收起侧边栏"
	}
	ui.Row(c).FillWidth().Height(max(34, bar.Height)).Padding(0, 0, 0, bar.Left+8).
		AlignItems(ui.Center).DragWindow().Children(func() {
		btn := ui.ButtonBase(c).Role(ui.RoleButton).Label(label).Tooltip(label).Size(28, 26).
			Radius(7).Background(tint(t.TextMuted, 0.08))
		if btn.Hovered() {
			btn.Background(t.SurfaceHover)
		}
		btn.Children(func() {
			ui.Icon(c, sidebarMark).Size(17, 17).TextColor(t.TextMuted)
		})
		if btn.Clicked() {
			toggle()
		}
	})
}

func (a *App) hasSidePane() bool {
	return a.filePane != nil || a.results.panel != nil
}

func (a *App) sessionPanes(c *ui.Context) {
	dir := ""
	if a.settings == nil && a.newChat == nil && a.recap == nil && a.detail != nil && !a.detail.Session.Remote {
		dir = a.detail.Session.CWD
	}
	a.syncComposerGit(dir)
	p := a.filePane
	if p != nil && p.scope != a.fileScope() && p.listCollapsed {
		// A preview belongs to its session. Do not turn it into an open
		// directory when the user selects another conversation.
		a.filePane, p = nil, nil
	}
	result := a.results.panel
	if !a.hasSidePane() || a.settings != nil || a.recap != nil || a.isReadingPaper() {
		a.syncFileWatch(nil)
		a.main(c)
		return
	}
	if result != nil && a.resultReviewOpen() && !result.chatAligned {
		a.scrollToResultTurn(result.turn)
		result.chatAligned = true
	}
	if result == nil && p.scope != a.fileScope() {
		p = a.showFiles(workspaceFiles)
	}
	ui.SplitPercent(c, &a.fileSplit, func() { a.main(c) }, func() {
		if result != nil {
			if a.results.panel == result {
				ui.Column(c).Fill().MinWidth(0).Clip().Background(c.Theme().Surface).Children(func() {
					if a.resultReviewOpen() {
						a.resultReviewWorkspace(c, result)
					} else {
						a.turnResultView(c, result)
					}
				})
			}
		} else if a.filePane == p {
			a.filePanelView(c, p)
		}
	}).SplitReset(fileSplitDefault).Fill()
	a.syncFileWatch(a.filePane)
}

func (a *App) main(c *ui.Context) {
	a.syncConversationFeed()
	a.syncTurnResults()
	if a.btw != nil && (a.btw.key != a.selected || a.newChat != nil) {
		a.closeBTW()
	}
	a.syncToolbox()
	t := c.Theme()
	ui.Column(c).Fill().Background(t.Background).Children(func() {
		if a.settings != nil {
			a.settingsView(c)
			return
		}
		if a.newChat != nil {
			a.newChatView(c)
			return
		}
		if a.recap != nil {
			a.recapView(c)
			return
		}
		if a.detail == nil {
			if a.reviews.overview.NativeID != "" {
				a.reviewOverview(c)
				return
			}
			ui.Column(c).Fill().Center().Gap(12).Padding(36).Children(func() {
				switch {
				case a.detailLoading:
					ui.Text(c, "正在读取 session…").FontSize(12).TextColor(t.TextMuted)
				case a.detailErr != "":
					ui.Text(c, "打不开这个 session").FontSize(16).Bold().TextColor(t.Danger)
					ui.Text(c, a.detailErr).FontSize(12).TextColor(t.TextMuted).TextAlign(ui.Center)
					if ui.PrimaryButton(c, "重试").Clicked() {
						a.openSessionRoute(a.selected)
					}
				case len(a.sessions) == 0:
					a.mark(c)
					ui.Text(c, "oneAgent").FontSize(22).Bold()
					ui.Text(c, "还没有收集到 session").TextColor(t.TextMuted)
					if a.listErr != "" {
						ui.Text(c, a.listErr).FontSize(11).TextColor(t.Danger).TextAlign(ui.Center)
					}
					ui.Text(c, a.status).FontSize(11).TextColor(t.TextMuted)
				default:
					a.mark(c)
					ui.Text(c, "oneAgent").FontSize(22).Bold()
					ui.Text(c, "从左侧选择一个 session").TextColor(t.TextMuted)
					ui.Text(c, "目录、工作空间与活跃对话三种视图；打开后才计算价格").FontSize(11).TextColor(t.TextMuted)
				}
			})
			return
		}
		a.configureMarkdown()
		if a.isReadingPaper() {
			a.readingBar(c)
			if a.reviews.overview.NativeID != "" {
				a.reviewOverview(c)
			} else {
				a.conversation(c)
			}
			return
		}
		if a.reviews.overview.NativeID != "" {
			a.reviewOverviewHeader(c)
		} else {
			a.header(c)
		}
		if a.reviews.overview.NativeID != "" {
			a.reviewOverview(c)
		} else {
			a.conversation(c)
		}
		if !completionOnly(a.detail.Session) {
			a.composer(c)
		}
		a.terminalPanel(c)
	})
}

func (a *App) isReadingPaper() bool {
	return a.theme == paperPalette && a.readingSession != "" && a.readingSession == a.selected &&
		a.settings == nil && a.newChat == nil && a.detail != nil && !a.resultReviewOpen()
}

func (a *App) readingBar(c *ui.Context) {
	ui.Row(c).FillWidth().Padding(10, 22).Gap(10).AlignItems(ui.Center).Children(func() {
		ui.Text(c, a.detail.Session.Title).FontSize(13).Bold().SingleLine().Grow(1)
		a.paperBookmarkButton(c)
		if ui.Button(c, "退出专注").FontSize(12).Tooltip("退出专注阅读（Esc）").Clicked() {
			a.readingSession = ""
		}
	})
}

// setListErr shows a short line in the sidebar and keeps the daemon's raw
// error for the tooltip, where it helps without crowding the window.
func (a *App) setListErr(text, detail string) {
	a.listErr, a.listErrDetail = text, detail
}

func (a *App) listErrTip() string {
	if a.listErrDetail != "" {
		return a.listErrDetail
	}
	return a.listErr
}
