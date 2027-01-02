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
	defer a.flushFileStats()
	if a.win == nil {
		// Without a window the caller owns the state. Apply what work started
		// with go posted since the last frame, so this one reads it.
		a.drainMain()
	}
	if a.tracePane != nil && !a.traceCurrent(a.tracePane) {
		a.closeTrace()
	}
	if p := a.suggestion; p != nil && !a.suggestionEligible(p.key) {
		a.dismissSuggestion()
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
	applyAppearance(a.md.Theme, a.display.Appearance)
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
		shortcuts := a.board == nil && !a.isReadingPaper() && a.pickOpen == "" && a.lightbox == nil && a.results.preview == nil && !a.toolbox.dialog
		if shortcuts {
			c.OnShortcut(ui.Cmd, ui.KeyN, a.sidebarNewChat)
			if a.newChat == nil && a.assistant == nil && a.recap == nil && a.canReturnToRecap() {
				c.OnShortcut(ui.Cmd, ui.KeyBracketLeft, a.openRecap)
			}
			c.OnShortcut(ui.Cmd, ui.KeyK, a.startSessionSwitch)
			c.OnShortcut(ui.Cmd|ui.Shift, ui.KeyF, func() {
				a.startSessionSwitch()
				a.includeMessages = true
			})
			c.OnShortcut(ui.Cmd, ui.KeyJ, a.showAgentBoard)
			if pane := a.terminals[a.selected]; a.tabsAvailable() && (pane == nil || pane.hidden) {
				c.OnShortcut(ui.Cmd, ui.KeyT, func() { a.chooseSessionFor(switchNewTab) })
				c.OnShortcut(ui.Cmd, ui.KeyD, func() { a.chooseSessionFor(switchBeside) })
				if len(a.tabs.keys) > 1 {
					c.OnShortcut(ui.Ctrl, ui.KeyTab, func() { a.cycleTab(1) })
					c.OnShortcut(ui.Ctrl|ui.Shift, ui.KeyTab, func() { a.cycleTab(-1) })
				}
			}
		}
		if a.board != nil && a.pickOpen == "" {
			c.OnShortcut(ui.Cmd, ui.KeyJ, a.backFromBoard)
		}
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
	sidebarHidden := !a.sidebarShownFor(width) || a.settings == nil && a.isReadingPaper()
	main := func() {
		ui.Column(c).Fill().Background(t.Background).Children(func() {
			if sidebarHidden && !a.isReadingPaper() {
				a.sidebarTitleBar(c, false, a.expandSidebar)
			} else if !a.headerShown() {
				// Pages with their own title strip sit at the top of the pane.
				dragBand(c)
			}
			if a.board != nil {
				a.agentBoardView(c)
				return
			}
			if len(a.tabs.keys) > 1 && a.tabsAvailable() {
				a.sessionTabBar(c)
			}
			ui.Column(c).FillWidth().Grow(1).Children(func() { a.sessionPanes(c) })
		})
	}
	content := func() {
		if a.settings != nil {
			// Keep the conversation split intact when entering preferences.
			ui.Row(c).Fill().Children(func() {
				nav := clampFloat32(width*.19, 156, 224)
				ui.Column(c).Width(nav).Shrink(0).FillHeight().Children(func() { a.settingsSidebar(c) })
				ui.Column(c).Basis(0).Grow(1).MinWidth(0).FillHeight().Children(main)
			})
		} else if sidebarHidden {
			main()
		} else {
			ui.Split(c, &a.sidebarWidth, func() { a.sidebar(c) }, main).SplitReset(sidebarWidthMin).Fill()
		}
	}
	if _, ok := a.src.(quotaSource); ok && !a.isReadingPaper() {
		ui.Column(c).Fill().Children(func() {
			ui.Column(c).FillWidth().Grow(1).MinHeight(0).Children(content)
			a.quotaBar(c)
		})
	} else {
		a.quotaOpen = false
		content()
	}
	a.sessionSwitcher(c)
	if a.island.draftBlocked {
		c.Toast("新对话有未发送的内容，已保留当前草稿")
		a.island.draftBlocked = false
	}
	a.completionCard(c)
	a.resultPreviewView(c)
	a.imageLightboxView(c)
	a.syncImageWatch(a.activeImageSnapshot())
}

// headerShown says the main pane supplies its own drag strip.
func (a *App) headerShown() bool {
	if a.settings != nil || a.newChat != nil {
		return false
	}
	return a.board != nil || a.assistant != nil || a.recap != nil || (a.detail != nil && !a.isReadingPaper() &&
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

func (a *App) sidebarTitleBar(c *ui.Context, expanded bool, toggle func()) {
	bar := c.TitleBar()
	t := c.Theme()
	label := "展开侧边栏"
	if expanded {
		label = "收起侧边栏"
	}
	ui.Row(c).FillWidth().Height(max(34, bar.Height)).Padding(0, 0, 0, bar.Left+8).
		AlignItems(ui.Center).DragWindow().Children(func() {
		if expanded {
			ui.Spacer(c)
		}
		btn := ui.ButtonBase(c).Margin(0, 10, 0, 0).Role(ui.RoleButton).Label(label).Tooltip(label).Size(28, 26).
			Radius(7)
		if btn.Hovered() {
			btn.Background(t.SurfaceHover)
		}
		btn.Children(func() {
			ui.Icon(c, sidebarMark).Size(17, 17).TextColor(t.TextMuted)
		})
		if !expanded && a.tabsAvailable() {
			ui.Spacer(c)
			if a.headerGlyph(c, searchMark, "搜索会话和消息", t.TextMuted, false).Clicked() {
				a.startSessionSwitch()
			}
			ui.Box(c).Width(9)
		}
		if btn.Clicked() {
			toggle()
		}
	})
}

func (a *App) hasSidePane() bool {
	return a.newChat == nil && (a.filePane != nil || a.results.panel != nil)
}

func (a *App) directoryDrawerOnly() bool {
	return a.results.panel == nil && a.filePane != nil && a.filePane.preview == nil && !a.filePane.listCollapsed
}

func (a *App) sessionPanesTotalWidth(c *ui.Context) float32 {
	width, _ := c.Size()
	if a.sidebarShownFor(width) {
		width -= a.sidebarWidth
	}
	return max(width, 0)
}

func directoryDrawerCap(total float32) float32 {
	if total <= 0 {
		return fileDrawerWidthMax
	}
	return min(fileDrawerWidthMax, max(fileDrawerWidthMin, total*0.40))
}

func clampFloat32(v, lo, hi float32) float32 {
	if hi < lo {
		hi = lo
	}
	return min(max(v, lo), hi)
}

func (a *App) effectiveDrawerWidth(total float32) float32 {
	w := a.fileDrawerWidth
	if w <= 0 {
		w = fileDrawerWidthDefault
	}
	capW := directoryDrawerCap(total)
	w = clampFloat32(w, fileDrawerWidthMin, capW)
	if total > 0 {
		w = min(w, max(total*0.48, 80))
	}
	return w
}

func inspectorExpandButton(c *ui.Context, expanded *bool) {
	mark, label := expandMark, "放大面板"
	if *expanded {
		mark, label = sidebarMark, "返回分屏"
	}
	if iconAction(c, mark, label, label).Clicked() {
		*expanded = !*expanded
	}
}

func (a *App) previewSplit(total float32) float32 {
	return min(a.fileSplit, a.maxPreviewSplit(total))
}

func (a *App) maxPreviewSplit(total float32) float32 {
	p := a.filePane
	if total <= 1 {
		return 100
	}
	// Preserve the saved split when resizing, while leaving enough space for
	// the file name and navigation buttons beside a readable patch.
	var minWidth float32
	switch {
	case a.resultReviewOpen():
		minWidth = diffListMin + diffPatchMin + 1
	case a.results.panel != nil || p == nil || p.preview == nil:
		return 100
	default:
		minWidth = 240
		if !p.listCollapsed {
			minWidth += fileListWidthMin + 1
		}
	}
	return max(30, 100*(1-minWidth/(total-1)))
}

func (a *App) sessionPanes(c *ui.Context) {
	dir := ""
	if a.settings == nil && a.newChat == nil && a.assistant == nil && a.recap == nil && a.detail != nil && !a.detail.Session.Remote {
		dir = a.detail.Session.CWD
	}
	a.syncComposerGit(dir)
	p := a.filePane
	if p != nil && p.assistantThread != "" && (a.assistant == nil || a.assistant.data.ThreadID != p.assistantThread) {
		a.filePane, p = nil, nil
	}
	hideAssistantFiles := a.assistant != nil && (p == nil || p.assistantThread == "")
	if p != nil && p.scope != a.fileScope() && p.listCollapsed {
		// A preview belongs to its session. Do not turn it into an open
		// directory when the user selects another conversation.
		a.filePane, p = nil, nil
	}
	result := a.results.panel
	totalWidth := a.sessionPanesTotalWidth(c)
	if a.btwVisible() && totalWidth >= minSessionPair {
		aside := a.btw
		a.tabs.stopPreview()
		a.syncFileWatch(nil)
		left := clampFloat32((totalWidth-1)*aside.ratio, 410, totalWidth-321)
		a.tabs.mainWidth = left
		c.Key("btw-pair")
		ui.Split(c, &left, func() { a.main(c) }, func() {
			if a.btw == aside && a.btwVisible() {
				a.btwPane(c, aside)
			}
		}).SplitReset((totalWidth - 1) * .57).Fill()
		if left != a.tabs.mainWidth {
			aside.ratio = clampFloat32(left, 410, totalWidth-321) / (totalWidth - 1)
		}
		return
	}
	a.prepareSessionPair(totalWidth)
	if peer := a.tabs.preview; peer != nil {
		a.syncFileWatch(nil)
		left := a.tabs.mainWidth
		c.Key("session-pair")
		ui.Split(c, &left, func() { a.main(c) }, func() {
			if a.tabs.preview == peer {
				a.sideConversationView(c, peer)
			}
		}).SplitReset((totalWidth - 1) * .55).Fill()
		if left != a.tabs.mainWidth {
			a.tabs.ratio = clampFloat32(left, 410, totalWidth-321) / (totalWidth - 1)
		}
		return
	}
	if !a.hasSidePane() || a.settings != nil || hideAssistantFiles || a.recap != nil || a.isReadingPaper() {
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
	// Expanding the inspector keeps the reading position and both split
	// preferences. The normal conversation resumes with the same draft.
	expandReview := result != nil && result.expanded && a.resultReviewOpen()
	expandFile := result == nil && p != nil && p.preview != nil && p.expanded
	if expandReview || expandFile {
		a.syncConversationFeed()
		a.syncTurnResults()
		if result != nil {
			a.resultReviewWorkspace(c, result)
		} else {
			a.filePanelView(c, p)
		}
		a.syncFileWatch(a.filePane)
		return
	}
	if result == nil && a.directoryDrawerOnly() {
		total := a.sessionPanesTotalWidth(c)
		capW := directoryDrawerCap(total)
		if a.fileDrawerTotal > 0 && a.fileDrawerLastMain > 0 && a.fileDrawerMain != a.fileDrawerLastMain {
			a.fileDrawerWidth = clampFloat32(a.fileDrawerTotal-1-a.fileDrawerMain, fileDrawerWidthMin, capW)
		}
		drawerW := a.effectiveDrawerWidth(total)
		mainW := max(total-1-drawerW, 120)
		if total <= 1 {
			mainW = 480
		}
		a.fileDrawerMain = mainW
		a.fileDrawerLastMain = mainW
		a.fileDrawerTotal = total
		resetMain := max(total-1-min(fileDrawerWidthDefault, capW), 120)
		c.Key("file-drawer-split")
		ui.Split(c, &a.fileDrawerMain, func() { a.main(c) }, func() {
			if a.filePane == p {
				a.filePanelView(c, p)
			}
		}).SplitReset(resetMain).Fill()
		a.syncFileWatch(a.filePane)
		return
	}
	c.Key("file-preview-split")
	limit := a.maxPreviewSplit(a.sessionPanesTotalWidth(c))
	split := min(a.fileSplit, limit)
	before := split
	ui.SplitPercent(c, &split, func() { a.main(c) }, func() {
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
	if split != before && (before < limit || split < limit || split == fileSplitDefault) {
		a.fileSplit = split
	}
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
		if a.assistant != nil {
			a.assistantView(c)
			return
		}
		if a.recap != nil {
			a.recapView(c)
			return
		}
		if a.canReturnToRecap() {
			bar := ui.Row(c).FillWidth().Padding(4, 12).AlignItems(ui.Center).DragWindow()
			back := false
			bar.Children(func() {
				back = ui.Button(c, "返回时间轴").KeyShortcuts(ui.Cmd, ui.KeyBracketLeft).FontSize(12).Padding(4, 9).Tooltip("回到刚才查看的轮次").Clicked()
			})
			if back {
				a.openRecap()
				return
			}
		}
		if a.detail == nil {
			if a.reviews.overview.NativeID != "" {
				a.reviewOverview(c)
				return
			}
			ui.Column(c).Fill().Center().Gap(12).Padding(36).Children(func() {
				switch {
				case a.detailLoading:
					ui.Text(c, "正在读取会话…").FontSize(12).TextColor(t.TextMuted)
				case a.detailErr != "":
					ui.Text(c, "无法打开这段会话").FontSize(16).Bold().TextColor(t.Danger)
					ui.Text(c, a.detailErr).FontSize(12).TextColor(t.TextMuted).TextAlign(ui.Center)
					if ui.PrimaryButton(c, "重试").Clicked() {
						a.openSessionRoute(a.selected)
					}
				case len(a.sessions) == 0 && a.loadingList:
					ui.Spinner(c)
					ui.Text(c, "正在加载会话…").TextColor(t.TextMuted)
				case len(a.sessions) == 0 && a.listErr != "":
					a.mark(c)
					ui.Text(c, a.listErr).TextColor(t.Danger).TextAlign(ui.Center).Tooltip(a.listErrTip())
					if ui.Button(c, "重试").Disabled(a.refreshing).Clicked() {
						a.refreshAsync(true)
					}
				case len(a.sessions) == 0:
					launchMark(c, 0.62, false)
					ui.Text(c, "欢迎使用 oneAgent").FontSize(22).Bold()
					ui.Text(c, "选择项目目录和 Agent，发送第一条消息。").TextColor(t.TextMuted).TextAlign(ui.Center)
					if _, notice := sidebarSource(a.status); notice != "" {
						ui.Text(c, notice).FontSize(11).TextColor(t.TextMuted)
					}
				default:
					a.mark(c)
					ui.Text(c, "oneAgent").FontSize(22).Bold()
					ui.Text(c, "从侧栏选择一段对话，或开始新的任务").TextColor(t.TextMuted)
				}
				if !a.detailLoading && a.detailErr == "" {
					ui.Row(c).Gap(9).Children(func() {
						if ui.PrimaryButton(c, "新建对话").Clicked() {
							a.sidebarNewChat()
						}
						if ui.Button(c, "创建工作空间").Clicked() {
							a.openSettings()
							a.settings.tab = 1
							a.settings.wsCreateOpen = true
						}
					})
					mod := "⌘"
					if ui.Cmd != ui.Super {
						mod = "Ctrl+"
					}
					ui.Text(c, mod+"1  会话      "+mod+"2  工作空间      "+mod+"K  搜索").FontSize(11.5).TextColor(t.TextMuted).Margin(8, 0, 0, 0)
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
		} else if a.tracePane != nil {
			a.traceView(c, a.tracePane)
		} else {
			a.conversation(c)
			// Prefetch after the transcript has consumed this frame's result
			// updates, regardless of the toolbox position.
			a.prepareToolbox(c, false)
			b := &a.toolbox
			b.wasOpen = b.open
			b.openedBefore = b.openedBefore || b.open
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
