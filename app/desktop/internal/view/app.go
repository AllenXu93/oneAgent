// Package view builds the desktop's native interface. It reads sessions through
// the source interface; nothing here knows whether a row is managed, collected
// on this machine, or collected on another one.
package view

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
)

// sidebarWidthMin is the sidebar's opening width and its floor. Four view
// tabs, the workspace add button and the filter only share one line from
// here up; narrower, the labels wrap and the buttons squeeze.
const sidebarWidthMin float32 = 300

// App is the window's state.
type App struct {
	reviews     reviewState
	src         source.Source
	win         *mygo.Window
	completions completionState
	results     resultState
	actionForms map[actionKey]*actionForm

	// Sidebar controls and the last list read. theme is the color palette,
	// remembered by the source across launches.
	sidebarCollapsed bool

	theme        string
	mode         int
	engineChoice string
	activeOnly   bool
	windowChoice string
	query        string
	// pickOpen names the select whose panel is open; pickQuery is its search
	// text, and pickIndex the row the keyboard is on. One select opens at a
	// time, so the three live here rather than in each caller.
	pickOpen       string
	pickQuery      string
	pickIndexQuery string
	pickIndex      int
	// pickReveal asks the next frame to scroll the highlighted row into
	// view, so the keyboard can walk a list taller than its panel.
	pickReveal int
	// searching shows the search field in place of its row in the sidebar;
	// an empty sidebar is the calmer list, as in the reference client.
	searching  bool
	sessions   []model.Session
	// treeCache keeps the last filtered rows and their tree. Rebuilding them
	// per frame repeats a grouping and sort that only a new list, workspace
	// registry, filter, or mode can change. The revisions move whenever the
	// list or the registry is replaced.
	treeCache     sidebarTreeCache
	sessionsRev   uint64
	workspacesRev uint64
	workspaces    []source.Workspace
	listErr       string
	// listErrDetail keeps the daemon's raw failure behind the tooltip, so the
	// line in the window can say what happened without the protocol noise.
	listErrDetail string
	refreshing    bool
	started       bool
	status        string
	// showArchived brings back the rows put away from the sidebar.
	showArchived bool
	// edit is the small inline form above the tree: renaming a session or a
	// workspace, or giving a directory a workspace name.
	edit  *inlineEdit
	uiErr string

	// settings is the settings page, shown in place of a session. It owns its
	// data so opening and closing it does not disturb the list.
	settings        *settingsState
	settingsQuotas  map[string]*settingsQuotas
	quotaRefreshCtx context.Context

	// newChat is the new-conversation window shown in place of a session.
	// engines is what this machine's CLIs offer, read once and kept.
	newChat *newChatState
	// shells are the sessions this window is starting. Their rows and first
	// messages show before the source has the session, so a new conversation
	// opens at once; each one is replaced when its real row arrives.
	shells   []*shellSession
	shellSeq int
	engines  []source.EngineInfo
	enginesLoaded  bool
	enginesProbed  bool
	enginesLoading bool
	enginesErr     string

	// The selection and what has been opened this run. A price is known
	// only for a session opened since the app started.
	selected string
	readAt   map[string]time.Time
	detail   *model.Detail
	details  map[string]*model.Detail
	costs    map[string]model.CostSummary
	// liveTurns remembers which turn of each session is running, with a short
	// grace on the way out, so a list row that lags a status change cannot
	// flip the fold between frames.
	liveTurns map[string]*liveTurnState
	expanded  map[string]bool
	terminals map[string]*sessionTerminal
	// showAll is a branch the user explicitly opened past the first few
	// sessions. Missing means the branch still lists only those few.
	showAll   map[string]bool
	detailErr string
	// detailLoading says a transcript is being read off the UI thread, so
	// the pane shows a line instead of the "choose a session" empty state.
	detailLoading    bool
	conversationFeed *conversationFeed
	// reading names the sessions whose transcript is being read outside the
	// window feed, so one push does not start the same read twice.
	reading map[string]bool

	chat ui.ListState
	tree ui.ScrollState
	// scrollToLast asks the next frame to put the last turn's header at the
	// top, rather than the end of a long reply.
	scrollToLast bool

	// Composer. sessionModel and sessionEffort are what the session says; a
	// choice that differs from them is a change to send, not the default.
	// drafts keeps the unsent text of every session this run has visited, so
	// switching away and back does not lose it.
	draft            string
	drafts           map[string]string
	attachments      []string
	attachmentDrafts map[string][]string
	imageSendIDs     map[string]imageSendIdentity
	modelChoice      string
	effortChoice     string
	sessionModel     string
	sessionEffort    string
	sending          map[string]bool
	inflight         map[string]bool
	// pending are the messages queued behind running turns, in the order they
	// were sent. The composer shows each one, and can move it into the running
	// turn, take it back for editing, or delete it.
	pending         []pendingSend
	pendingRevision uint64
	queueReadKey    string
	queueReadID     uint64
	// echo is a message the composer just sent that the transcript has not
	// received yet. It is drawn as the user's own bubble with a sending mark,
	// so a send never looks lost while another process resumes or a remote
	// machine catches up.
	echo map[string]echoMessage
	// steering and pendingBusy name the queued turn an action is working on,
	// so only that row shows 处理中….
	steering    string
	pendingBusy string
	// stopping names the session whose running turn this window is stopping.
	stopping map[string]bool
	// images caches decoded pictures shown in user messages, by path.
	images map[string]ui.ImageSource
	// diagrams caches rendered mermaid blocks, keyed by the source.
	diagrams  map[string]*diagram
	diagramMu sync.Mutex
	// slash is the skill menu behind a command typed at the start of a
	// composer: the highlighted row, the command text it belongs to, and
	// whether Escape hid it. slashCaret is where the next frame puts the
	// caret after an inserted command; 0 means no command was just inserted.
	slash       slashState
	slashCaret  int
	quotes      []draftQuote
	quoteDrafts map[string][]draftQuote
	annotations annotationPanel
	// history is each session's sent prompts and whether its composer is still
	// fresh, for Up and Down in the composer.
	history map[string]*promptHistory
	sendErr string
	receipt string
	// quota is the tip /usage showed for a composer's agent, nil when closed.
	quota *quotaTip
	// watching counts sends whose follow-up poll is still running. It lets
	// tests wait for the goroutine instead of sleeping.
	watching sync.WaitGroup
	// followOnce starts the background reader that keeps the list and the open
	// session current without a manual refresh.
	followOnce sync.Once
	// selMu guards selKey, which the poll goroutine reads while the window
	// thread changes it.
	selMu  sync.RWMutex
	selKey string

	sidebarWidth float32
	md           markdown.Options
	mdKey        string
	filePane     *filePanel
	fileSplit    float32
	fileWatch    *filePanelWatch
	composerGit  *composerGit
	diffs        map[string]*editor.DiffState
}

// New creates the app, reads the session list, and opens the most recent
// session so the first frame shows both the tree and what a session looks like.
// Tests use it; the desktop uses NewDeferred so a slow daemon cannot delay the
// window.
func New(src source.Source) *App {
	a := newApp(src)
	a.loadSync()
	return a
}

// NewDeferred creates the app without reading anything. Start loads the list
// once the window exists.
func NewDeferred(src source.Source) *App { return newApp(src) }

func newApp(src source.Source) *App {
	a := &App{
		src:              src,
		theme:            normalizePalette(src.Theme(context.Background())),
		mode:             int(tree.ByActivity),
		engineChoice:     "全部引擎",
		windowChoice:     "1 天",
		details:          map[string]*model.Detail{},
		liveTurns:        map[string]*liveTurnState{},
		reading:          map[string]bool{},
		readAt:           map[string]time.Time{},
		costs:            map[string]model.CostSummary{},
		expanded:         map[string]bool{},
		showAll:          map[string]bool{},
		drafts:           map[string]string{},
		attachmentDrafts: map[string][]string{},
		imageSendIDs:     map[string]imageSendIdentity{},
		quoteDrafts:      map[string][]draftQuote{},
		sending:          map[string]bool{},
		inflight:         map[string]bool{},
		stopping:         map[string]bool{},
		echo:             map[string]echoMessage{},
		images:           map[string]ui.ImageSource{},
		history:          map[string]*promptHistory{},
		diffs:            map[string]*editor.DiffState{},
		sidebarWidth:     sidebarWidthMin,
		fileSplit:        44,
		effortChoice:     "默认",
	}
	a.completions.seen = make(map[[2]string]bool)
	if prefs, ok := src.(completionPrefs); ok {
		a.completions.unread = prefs.UnreadCompletions()
		for _, e := range a.completions.unread {
			a.completions.seen[[2]string{e.Session, e.TurnID}] = true
		}
	}
	return a
}

// loadSync fills the app on the calling goroutine, for tests and for a caller
// that has no window to show first.
func (a *App) loadSync() {
	a.refreshSync()
	if len(a.sessions) > 0 {
		a.openSession(a.sessions[0].Key)
	}
}

// Attach gives the app its window, for updates from a running turn, and
// starts the reader that follows what other processes write to the store.
func (a *App) Attach(win *mygo.Window) {
	a.win = win
	// The composer's model list is the session's engine's catalog, so it is
	// read once the window exists rather than only for a new conversation.
	a.loadEngines()
	win.OnFileDrop(func(e *mygo.FileDropEvent) {
		a.onMain(func() {
			switch {
			case a.newChat == nil:
				a.addAttachments(e.Paths)
			case a.newChat.canAttach():
				a.addAttachmentsTo(&a.newChat.Attachments, e.Paths)
			}
			win.Invalidate()
		})
	})
	a.startCompletions(win)
	a.startSettingsQuotaRefresh(win)
	win.OnClosed(a.stopConversationFeed)
	win.OnClosed(a.clearTurnResults)
	win.OnClosed(a.closeTerminals)
	win.OnClosed(func() {
		a.syncFileWatch(nil)
		a.syncComposerGit("")
	})
	a.syncConversationFeed()
	a.followOnce.Do(func() {
		go a.follow()
		go a.followQueued()
		go a.followReviews()
	})
}

// View builds the window.
func (a *App) View(c *ui.Context) {
	// The window's own palette, applied on every frame so a change of the
	// appearance or the chosen skin shows at once. Prose gets the theme one
	// size up.
	t := themeFor(a.theme, c.Theme())
	c.SetTheme(t)
	// Menus are the window's own, not the desktop's: every select and context
	// menu carries the same type, spacing and hover as the rest of the app.
	c.SetMenuPresentation(ui.PopoverMenus)
	a.md.Theme = markdownTheme(t)
	width, _ := c.Size()
	// The split's own floor is a sliver; keep the nav wide enough for its
	// tabs here, so dragging the divider cannot squeeze them onto two lines.
	if a.sidebarWidth < sidebarWidthMin {
		a.sidebarWidth = sidebarWidthMin
	}
	narrowFiles := a.filePane != nil && width-a.sidebarWidth < 680
	sidebarHidden := a.settings == nil && (a.sidebarCollapsed || narrowFiles)
	main := func() {
		ui.Column(c).Fill().Background(t.Background).Children(func() {
			if sidebarHidden {
				sidebarTitleBar(c, false, func() {
					a.sidebarCollapsed = false
					if narrowFiles {
						a.filePane = nil
					}
				})
			} else {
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

func (a *App) sessionPanes(c *ui.Context) {
	dir := ""
	if a.settings == nil && a.newChat == nil && a.detail != nil && !a.detail.Session.Remote {
		dir = a.detail.Session.CWD
	}
	a.syncComposerGit(dir)
	p := a.filePane
	if p == nil || a.settings != nil {
		a.syncFileWatch(nil)
		a.main(c)
		return
	}
	if p.scope != a.fileScope() {
		p = a.showFiles(workspaceFiles)
	}
	ui.SplitPercent(c, &a.fileSplit, func() {
		a.main(c)
	}, func() {
		a.filePanelView(c, p)
	}).SplitReset(44).Fill()
	a.syncFileWatch(a.filePane)
}

func (a *App) sidebar(c *ui.Context) {
	if a.settings != nil {
		a.settingsSidebar(c)
		return
	}
	t := c.Theme()
	colors := a.colors(c)
	all := a.sessions
	visible, roots := a.sidebarTree()

	ui.Column(c).Fill().Background(colors.sidebar).BorderEndWidth(1).BorderColor(t.Border).
		Children(func() {
			sidebarTitleBar(c, true, func() { a.sidebarCollapsed = true })
			// The sidebar leads with the two things a conversation list is
			// for, as quiet rows rather than filled controls: start one, or
			// find one. The search field appears in place of its row, so the
			// list keeps the sidebar's width for rows.
			ui.Column(c).Padding(8, 10, 6, 10).Gap(1).Children(func() {
				a.sidebarRow(c, plusMark, "新建对话", func() { a.openNewChat("") })
				if a.searching || strings.TrimSpace(a.query) != "" {
					ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(0, 2).Children(func() {
						field := ui.SearchField(c, &a.query).Placeholder("搜索会话").Grow(1)
						if a.searching {
							field.AutoFocus()
						}
						close := ui.Text(c, "取消").FontSize(11).TextColor(t.TextMuted).
							Padding(4, 6).Radius(6)
						if close.Hovered() {
							close.Background(t.SurfaceHover).TextColor(t.Text)
						}
						if close.Clicked() {
							a.searching, a.query = false, ""
						}
					})
				} else {
					a.sidebarRow(c, searchMark, "搜索", func() { a.searching = true })
				}

				ui.Row(c).FillWidth().Gap(4).AlignItems(ui.Center).Padding(5, 2, 1, 2).Children(func() {
					a.lightTabs(c, &a.mode, "关注", "本地", "远程", "工作空间")
					ui.Spacer(c)
					if a.mode == int(tree.ByWorkspace) {
						add := footerIcon(c, plusMark, "新建工作空间")
						if add.Clicked() {
							a.pickWorkspaceDir()
						}
					}
					a.filterButton(c)
				})
			})

			if a.edit != nil {
				a.editForm(c)
			}

			if a.listErr != "" {
				ui.Text(c, a.listErr).FontSize(10).TextColor(t.Danger).Padding(2, 12).SingleLine().
					Tooltip(a.listErrTip())
			}
			if a.uiErr != "" {
				ui.Text(c, a.uiErr).FontSize(10).TextColor(t.Danger).Padding(2, 12).SingleLine().
					Tooltip(a.uiErr)
			}

			// The rows sit on the sidebar itself, as they do in the client
			// this window answers to: the list is not a second sheet, and a
			// selected row is the only thing raised above the chrome.
			ui.Column(c).Grow(1).FillWidth().Padding(6, 9, 4, 9).Children(func() {
				ui.Scroll(c).TrackScroll(&a.tree).Grow(1).FillWidth().Padding(8, 6).
					Children(func() {
						if len(roots) == 0 {
							message := "没有匹配的 session"
							switch {
							case a.mode == int(tree.ByWorkspace) && len(a.workspaces) == 0:
								message = "还没有工作空间"
							case len(all) == 0 && a.listErr == "":
								message = "还没有收集到 session"
							case len(visible) == 0 && a.mode == int(tree.ByLocal):
								message = "本机没有匹配的 session"
							case len(visible) == 0 && a.mode == int(tree.ByRemote):
								message = "没有其他机器的 session；在设置里查看机器"
							case len(visible) == 0 && a.mode == int(tree.ByActivity):
								message = "近期没有活跃的 session；关注一个会话可以常驻这里"
							}
							ui.Text(c, message).FontSize(12).TextColor(t.TextMuted).Padding(10)
							return
						}
						a.treeView(c, roots)
					})
			})
			if a.mode == int(tree.ByActivity) {
				a.unreadPanel(c)
			}

			ui.Divider(c)
			ui.Row(c).Padding(12, 16, 6, 16).Gap(8).AlignItems(ui.Center).Children(func() {
				// The footer's controls are icons: the bar is narrow enough
				// that words break across lines, and the counts beside them
				// carry the only text worth reading.
				ui.Text(c, fmt.Sprintf("%d / %d", len(visible), len(all))).
					FontSize(10.5).TextColor(t.TextMuted).SingleLine().
					Tooltip(fmt.Sprintf("共 %d 个会话，显示 %d 个", len(all), len(visible)))
				if archived := a.archivedCount(); archived > 0 || a.showArchived {
					tip := fmt.Sprintf("已归档 %d · 点击显示", archived)
					fg := t.TextMuted
					if a.showArchived {
						tip, fg = "隐藏已归档", t.Text
					}
					btn := ui.Row(c).Gap(3).AlignItems(ui.Center).
						Padding(3, 6).Radius(6).Tooltip(tip)
					if btn.Hovered() {
						btn.Background(t.SurfaceHover)
					}
					btn.Children(func() {
						ui.Icon(c, archiveMark).Size(12, 12).TextColor(fg)
						ui.Text(c, strconv.Itoa(archived)).FontSize(10.5).
							TextColor(fg).SingleLine()
					})
					if btn.Clicked() {
						a.showArchived = !a.showArchived
					}
				}
				ui.Spacer(c)
				settings := footerIcon(c, gearMark, "设置")
				if settings.Clicked() {
					a.openSettings()
				}
				// One press switches the two appearances, shown by the one
				// the window is in now.
				icon, next := moonMark, "深色"
				if a.theme == "enconvo-dark" {
					icon, next = sunMark, "浅色"
				}
				appearance := footerIcon(c, icon, appearanceLabel(a.theme)+" · 切换到"+next)
				if appearance.Clicked() {
					if a.theme == "enconvo-dark" {
						a.setTheme("enconvo")
					} else {
						a.setTheme("enconvo-dark")
					}
				}
				tip := "刷新"
				if a.refreshing {
					tip = "正在刷新…"
				}
				refresh := footerIcon(c, refreshMark, tip)
				if refresh.Clicked() && !a.refreshing {
					a.refreshAsync(false)
				}
			})
			ui.Text(c, a.status).FontSize(9).TextColor(t.TextMuted).SingleLine().
				Padding(0, 12, 7, 12).Tooltip(a.status)
		})
}

// footerIcon is a compact icon action in the sidebar's footer, where a word
// would break across lines.
func footerIcon(c *ui.Context, icon *ui.SVG, tip string) ui.Element {
	t := c.Theme()
	btn := ui.Row(c).Size(24, 24).Justify(ui.Center).AlignItems(ui.Center).
		Radius(7).Background(tint(t.TextMuted, 0.08)).Tooltip(tip)
	if btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		ui.Icon(c, icon).Size(12, 12).TextColor(t.TextMuted)
	})
	return btn
}

// sidebarRow is a navigation row: an icon, a label and nothing raised until
// the pointer is on it. The reference client uses this row for every place in
// its sidebar, and its calm is what makes a long list readable.
func (a *App) sidebarRow(c *ui.Context, icon *ui.SVG, label string, run func()) {
	t := c.Theme()
	row := ui.Row(c).FillWidth().Gap(9).AlignItems(ui.Center).Padding(6, 8).Radius(8)
	if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Icon(c, icon).Size(15, 15).TextColor(t.TextMuted)
		ui.Text(c, label).FontSize(13).TextColor(t.Text)
	})
	if row.Clicked() {
		run()
	}
}

// lightTabs is the small in-place switch the reference client uses for two or
// three views: a quiet track, and a white pill on the choice. It replaces the
// filled segmented control so the sidebar and header stay light.
func (a *App) lightTabs(c *ui.Context, selected *int, labels ...string) {
	t := c.Theme()
	ui.Row(c).Gap(1).Padding(2).Radius(8).Background(tint(t.Text, 0.045)).
		Children(func() {
			for i, label := range labels {
				el := ui.Text(c, label).FontSize(11.5).Padding(4, 8).Radius(6)
				if i == *selected {
					el.FontWeight(600).TextColor(t.Text).Background(t.Surface).
						Border(1, tint(t.Text, 0.08))
				} else {
					el.TextColor(t.TextMuted)
					if el.Hovered() {
						el.TextColor(t.Text)
					}
				}
				if el.Clicked() {
					*selected = i
				}
			}
		})
}

// filterButton keeps the list's filters in one panel sized to their labels,
// instead of a chain of submenus that takes the menu system's wide minimum.
func (a *App) filterButton(c *ui.Context) {
	t := c.Theme()
	btn := ui.Row(c).Gap(3).AlignItems(ui.Center).Padding(4, 6).Radius(6).
		Tooltip("筛选会话")
	if btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		ui.Text(c, "筛选").FontSize(11).TextColor(t.TextMuted)
		ui.Icon(c, chevronDownMark).Size(7, 7).TextColor(t.TextMuted)
	})

	var spec pickSpec
	spec.min, spec.max = 110, 240
	if a.mode == int(tree.ByActivity) {
		opts := make([]pickOption, 0, len(a.windowOptions()))
		for _, w := range a.windowOptions() {
			opts = append(opts, pickOption{label: w, value: w, checked: w == a.windowChoice})
		}
		spec.sections = append(spec.sections, pickSection{title: "时间范围", options: opts})
	}
	engines := make([]pickOption, 0, len(a.engineOptions()))
	for _, e := range a.engineOptions() {
		engines = append(engines, pickOption{label: e, value: e, checked: e == a.engineChoice})
	}
	spec.sections = append(spec.sections, pickSection{title: "引擎", options: engines})
	spec.sections = append(spec.sections, pickSection{
		title:   "视图",
		options: []pickOption{{label: "仅活跃", value: "仅活跃", checked: a.activeOnly}},
	})

	a.pickOpenOn(c, btn, "filter", spec, func(v string) {
		switch {
		case v == "仅活跃":
			a.activeOnly = !a.activeOnly
		case contains(a.windowOptions(), v):
			a.windowChoice = v
		default:
			a.engineChoice = v
		}
	})
}

// colors is the palette in use, including the planes that ui.Theme has no
// fields for.
func (a *App) colors(c *ui.Context) themeColors {
	return colorsFor(a.theme, c.Theme().Dark)
}

// setTheme switches the skin at once and saves it for the next launch. The
// frame is repainted before the write finishes, so the choice never waits on
// the disk.
func (a *App) setTheme(name string) {
	name = normalizePalette(name)
	if name == a.theme {
		return
	}
	a.theme = name
	a.uiErr = ""
	go func() {
		err := a.src.SetTheme(context.Background(), name)
		a.onMain(func() {
			if err != nil {
				a.uiErr = "保存外观失败: " + err.Error()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// treeView builds the sidebar's rows with TreeBase, so the keyboard can move
// among them and open branches. A branch the user has not touched follows
// DefaultOpen, which keeps only the newest few conversations' folders open.
// Writing that default back would freeze it, so a folder stays closed even
// after a newer conversation lands in it.
func (a *App) treeView(c *ui.Context, roots []*tree.Node) {
	var groups map[store.Ref]*reviewGroup
	if a.mode == int(tree.ByActivity) || a.mode == int(tree.ByWorkspace) {
		var membership map[string]store.Ref
		groups, membership = a.reviewGroups()
		roots = groupReviewRows(roots, groups, membership)
	}
	defaults := tree.DefaultOpen(roots)
	tr := ui.TreeBase(c)
	tr.Root.Gap(4).Children(func() {
		var build func(n *tree.Node, handoffMember bool)
		build = func(n *tree.Node, handoffMember bool) {
			c.Key(n.Key)
			initial, touched := a.expanded[n.Key]
			if !touched {
				initial = n.DefaultOpen() && defaults[n.Key]
			}
			open := initial
			var branch *bool
			if n.Branch() {
				branch = &open
			}
			item := tr.Item(branch)
			if n.Session != nil {
				a.sessionRow(c, item, n, &open, handoffMember)
			} else if n.Task != nil {
				a.reviewTaskRow(c, item, n, &open, groups)
			} else {
				a.directoryRow(c, item, n, open)
				if item.Row.Clicked() {
					open = !open
				}
			}
			// Right and Left change open through the pointer. A click toggles
			// it here. Either one is the user's choice and has to stick;
			// the default itself is not stored.
			if open != initial {
				if a.expanded == nil {
					a.expanded = map[string]bool{}
				}
				a.expanded[n.Key] = open
			}
			children := item.Group(func() {
				sessions, dirs, hidden := tree.ShownChildren(n, n.Session != nil || a.showAll[n.Key])
				for _, child := range sessions {
					build(child, n.Task != nil)
				}
				if hidden > 0 {
					a.expandRest(c, tr, n, hidden)
				}
				for _, child := range dirs {
					build(child, false)
				}
			})
			if n.Task != nil && open {
				border := c.Theme().Border
				children.Draw(func(p *ui.Painter, r ui.Rect) {
					x := r.X + 15 + 12*float32(n.Depth)
					p.Line(x, r.Y, x, r.Y+r.H-3, 1, border)
				})
			}
		}
		for _, root := range roots {
			build(root, false)
		}
	})
}

// expandRest is the explicit control under the first few sessions of a
// branch. The folders below it stay visible; the remaining sessions appear
// only after this row is chosen.
func (a *App) expandRest(c *ui.Context, tr ui.TreeParts, n *tree.Node, hidden int) {
	t := c.Theme()
	c.Key(n.Key + "#more")
	item := tr.Item(nil)
	row := item.Row.FillWidth().Clip().AlignItems(ui.Center).
		Padding(4, 8).PaddingStart(18 + 12*float32(n.Depth+1)).Radius(7)
	if row.Hovered() {
		row.Background(tint(t.Text, 0.035))
	}
	label := fmt.Sprintf("展开其余 %d 个", hidden)
	row.Children(func() {
		ui.Text(c, label).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
	})
	if row.Clicked() {
		if a.showAll == nil {
			a.showAll = map[string]bool{}
		}
		a.showAll[n.Key] = true
	}
}

func (a *App) directoryRow(c *ui.Context, item ui.TreeItemParts, n *tree.Node, open bool) {
	t := c.Theme()
	label, ws := a.groupLabel(n)
	row := item.Row.FillWidth().Clip().Gap(7).AlignItems(ui.Center).
		Padding(6, 8).PaddingStart(4 + 12*float32(n.Depth)).Radius(7)
	if row.Hovered() {
		row.Background(tint(t.Text, 0.035))
	}
	row.Children(func() {
		if len(n.Children) > 0 {
			arrow := chevronRightMark
			if open {
				arrow = chevronDownMark
			}
			ui.Icon(c, arrow).Size(9, 9).TextColor(t.TextMuted)
		} else {
			// An empty workspace still gets a row, but there is nothing to
			// open; leave the arrow's space so names line up.
			ui.Row(c).Width(9)
		}
		icon, color := folderMark, t.TextMuted
		switch {
		case n.MachineRoot:
			icon = machineMark
		case n.Project || ws != "":
			icon = workspaceMark
		}
		ui.Icon(c, icon).Size(13, 13).TextColor(color)
		tip := n.ActionPath()
		if tip == "" {
			tip = "机器 · " + n.Name
		}
		if n.Project {
			tip = "项目 · " + n.Name + "\n" + n.ProjectPath
		}
		ui.Text(c, label).FontSize(12.5).FontWeight(550).SingleLine().Grow(1).
			Tooltip(tip)
		if n.Workspace && n.Pinned {
			ui.Icon(c, pinMark).Size(10, 10).TextColor(t.TextMuted)
		}
		ui.Text(c, strconv.Itoa(n.Count)).FontSize(10).TextColor(t.TextMuted)
		if n.MachineRoot {
			return
		}
		// The two actions a directory gets most often, next to the row itself:
		// the menu, and a conversation started in this directory.
		keys := archivableKeys(n)
		more := ui.Row(c).Width(20).Height(20).Radius(5).
			Justify(ui.Center).AlignItems(ui.Center).Tooltip("更多").
			Menu(func(m *ui.Menu) { a.directoryMenu(m, n, ws, keys) })
		if more.Hovered() {
			more.Background(t.SurfaceHover)
		}
		more.Children(func() {
			ui.Icon(c, moreMark).Size(13, 13).TextColor(t.TextMuted)
		})
		if n.ActionPath() != "" && (nodeMachine(n) != "" || !nodeRemote(n)) {
			open := func() { a.openGroupChat(n) }
			tip := "新对话"
			if n.Project {
				tip = "在项目目录新对话"
			}
			if machine := nodeMachine(n); machine != "" {
				tip = "在 " + machine + " 新对话"
			}
			add := ui.Row(c).Width(20).Height(20).Radius(5).
				Justify(ui.Center).AlignItems(ui.Center).Tooltip(tip).
				OnClick(open)
			if add.Hovered() {
				add.Background(t.SurfaceHover)
			}
			add.Children(func() {
				ui.Icon(c, plusMark).Size(13, 13).TextColor(t.TextMuted)
			})
		}
	})
	if n.MachineRoot {
		return
	}
	keys := archivableKeys(n)
	row.ContextMenu(func(m *ui.Menu) { a.directoryMenu(m, n, ws, keys) })
}

// directoryMenu fills the actions a directory row offers, from both its
// right-click menu and its "…" button.
func (a *App) directoryMenu(m *ui.Menu, n *tree.Node, ws string, keys []string) {
	if n.Project {
		a.projectMenu(m, n, keys)
		return
	}
	if n.Path != "" {
		if machine := nodeMachine(n); machine != "" && !n.Workspace {
			// A remote directory can start a conversation there, through the
			// same command queue that carries messages.
			if m.Item("在 " + machine + " 新对话").Chosen() {
				a.openNewChatMachine(n.Path, machine)
			}
			if m.Item("复制路径").Chosen() {
				copyText(n.Path)
			}
			if len(keys) > 0 {
				m.Separator()
			}
		} else if nodeRemote(n) && !n.Workspace {
			// Remote rows from more than one machine share this path; there is
			// no single machine a new conversation could run on.
			if m.Item("复制路径").Chosen() {
				copyText(n.Path)
			}
			if len(keys) > 0 {
				m.Separator()
			}
		} else {
			// A workspace belongs to one machine's registry, so only a local
			// directory is registered or found in the Finder.
			if m.Item("新对话").Chosen() {
				a.openNewChat(n.Path)
			}
			m.Separator()
			if ws == "" {
				if m.Item("设为 workspace…").Chosen() {
					a.beginWorkspaceCreate(n.Path)
				}
			} else {
				if a.workspacePinned(ws) {
					if m.Item("取消置顶工作空间").Chosen() {
						a.setWorkspacePinned(ws, false)
					}
				} else if m.Item("置顶工作空间").Chosen() {
					a.setWorkspacePinned(ws, true)
				}
				if m.Item("重命名 workspace…").Chosen() {
					a.beginWorkspaceRename(ws)
				}
				m.Separator()
				if m.Item("取消 workspace").Chosen() {
					a.removeWorkspace(ws)
				}
			}
			m.Separator()
			if m.Item("复制路径").Chosen() {
				copyText(n.Path)
			}
			if nodeMachine(n) == "" && m.Item("浏览文件").Chosen() {
				a.browseFolder(n.Path)
			}
			if m.Item("在 Finder 中显示").Chosen() {
				revealPath(n.Path)
			}
			if len(keys) > 0 {
				m.Separator()
			}
		}
	}
	// A finished project's whole folder is often ready to put away at once.
	if len(keys) > 0 && m.Item(fmt.Sprintf("归档此目录的 %d 个会话", len(keys))).Chosen() {
		a.archiveSessions(keys)
	}
}

// archivableKeys lists the sessions a directory row covers: its own session
// rows and everything under its child directories, skipping what is already
// archived. The folder's count and the menu's number come from the same rows.
func archivableKeys(n *tree.Node) []string {
	var keys []string
	var walk func(*tree.Node)
	walk = func(node *tree.Node) {
		if node.Session != nil {
			if !node.Session.Archived {
				keys = append(keys, node.Session.Key)
			}
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	walk(n)
	return keys
}

func (a *App) sessionRow(c *ui.Context, item ui.TreeItemParts, n *tree.Node, open *bool, handoffMember bool) {
	t := c.Theme()
	s := n.Session
	row := item.Row.FillWidth().Clip().Gap(7).AlignItems(ui.Center).
		Padding(6, 8).PaddingStart(4 + 12*float32(n.Depth)).Radius(7)
	// Starting a new conversation means the list has no current row: the
	// window is no longer showing the session it was on.
	selected := a.selected == s.Key && a.newChat == nil && a.reviews.overview.NativeID == ""
	switch {
	case selected:
		row.Background(tint(t.Text, 0.055))
	case row.Hovered():
		row.Background(tint(t.Text, 0.035))
	}
	// One line per conversation: mark, title, time. Status and cost stay in
	// the tooltip, where they are available without competing with the title.
	tip := s.Title
	if s.ParentThreadID != "" {
		tip = tree.AgentLabel(*s) + "\n" + tip
	}
	if s.Status != "" {
		tip += "\n" + statusLabel(s.Status, s.IncompleteReason)
	}
	if s.Remote && s.Machine != "" {
		tip += "\n远端 · " + s.Machine
	}
	if cs, ok := a.costs[s.Key]; ok && costShort(cs) != "" {
		tip += "\n" + costShort(cs)
	}
	row.Children(func() {
		if n.Branch() {
			arrow := chevronRightMark
			if *open {
				arrow = chevronDownMark
			}
			toggle := ui.Row(c).Width(12).Height(18).AlignItems(ui.Center).
				Tooltip(fmt.Sprintf("子 Agent %d · 点击展开或折叠", n.Count-1))
			toggle.Children(func() { ui.Icon(c, arrow).Size(9, 9).TextColor(t.TextMuted) })
			if toggle.Clicked() {
				*open = !*open
			}
		} else {
			// Sessions sit one level below their directory. The directory name
			// starts after 9+7+13+7; eight points here plus 7+14+7 puts the
			// session title at the same x, instead of a few points right of it.
			ui.Row(c).Width(8)
		}
		engineAvatar(c, s.Engine, 14)
		title := ui.Text(c, tree.AgentLabel(*s)).FontSize(12.5).SingleLine().Grow(1).Tooltip(tip)
		if n.Branch() {
			ui.Text(c, fmt.Sprintf("子 Agent %d", n.Count-1)).FontSize(10).TextColor(t.TextMuted).SingleLine()
		}
		if selected {
			title.FontWeight(600)
		}
		if s.Followed {
			ui.Icon(c, starMark).Size(10, 10).TextColor(t.Accent)
		}
		if s.Pinned {
			ui.Icon(c, pinMark).Size(10, 10).TextColor(t.TextMuted)
		}
		completed := s.Status == "completed" || s.Status == "done"
		now := time.Now()
		switch {
		case runningStatus(s.Status):
			// Work in flight is yellow and moving; a dot reads as an outcome.
			ui.Spinner(c).Size(8, 8).TextColor(t.Warning).
				Tooltip(statusLabel(s.Status, s.IncompleteReason))
		case s.Unread && (completed || s.Status == ""):
			// A finished answer stays green even as an unread mark; the accent
			// is nearly black in this palette and reads as a hole, not a state.
			dot := t.Accent
			if completed {
				dot = t.Success
			}
			ui.Row(c).Width(6).Height(6).Radius(3).Background(dot).Tooltip("未读")
		case s.Status != "" && !quietStatus(s.Status, s.IncompleteReason, s.Updated, now):
			ui.Row(c).Width(6).Height(6).Radius(3).
				Background(statusColor(t, s.Status)).
				Tooltip(statusLabel(s.Status, s.IncompleteReason))
		}
		when := t.TextMuted
		if s.Unread {
			when = t.Text
			title.FontWeight(600)
		}
		at := s.Updated
		if handoffMember {
			at = reviewSessionTime(*s)
		}
		ui.Text(c, relative(at)).FontSize(10.5).TextColor(when).SingleLine()
	})
	if row.Clicked() {
		a.openSession(s.Key)
	}
	row.ContextMenu(func(m *ui.Menu) {
		if m.Item("重命名…").Chosen() {
			a.beginSessionRename(s)
		}
		if sessionID := sessionCopyID(*s); sessionID != "" && m.Item("复制会话 ID").Chosen() {
			copyText(sessionID)
		}
		if s.Followed {
			if m.Item("取消关注").Chosen() {
				a.setFollowed(s.Key, false)
			}
		} else if m.Item("关注").Chosen() {
			a.setFollowed(s.Key, true)
		}
		if s.Pinned {
			if m.Item("取消置顶").Chosen() {
				a.setPinned(s.Key, false)
			}
		} else if m.Item("置顶").Chosen() {
			a.setPinned(s.Key, true)
		}
		if !s.Remote && len(a.workspaces) > 0 {
			m.Separator()
			for _, w := range a.workspaces {
				if w.ID != "" && w.ID == s.WorkspaceID {
					continue
				}
				if m.Item("移入工作空间 · " + w.Name).Chosen() {
					a.setSessionWorkspaceOverride(s.Key, w.ID)
				}
			}
			if s.Workspace != "" || s.WorkspaceID != "" {
				if m.Item("移出工作空间").Chosen() {
					a.setSessionWorkspaceOverride(s.Key, "none")
				}
			}
			if s.WorkspaceOverride != "" {
				if m.Item("恢复自动归属").Chosen() {
					a.setSessionWorkspaceOverride(s.Key, "")
				}
			}
		}
		if !completionOnly(*s) {
			if s.Archived {
				if m.Item("取消归档").Chosen() {
					a.setArchived(s.Key, false)
				}
			} else if m.Item("归档").Chosen() {
				a.setArchived(s.Key, true)
			}
		}
	})
}

func (a *App) main(c *ui.Context) {
	a.syncConversationFeed()
	a.syncTurnResults()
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
		if a.reviews.overview.NativeID != "" {
			a.reviewOverviewHeader(c)
		} else {
			a.header(c)
		}
		ui.Divider(c)
		a.sessionActions(c)
		ui.Divider(c)
		if a.reviews.overview.NativeID != "" {
			a.reviewOverview(c)
		} else {
			a.conversationWithResults(c)
		}
		if !completionOnly(a.detail.Session) {
			a.composer(c)
		}
		a.terminalPanel(c)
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

// refreshSync reads the list on the calling goroutine. It is used at startup
// and right after a send, when the selection may have moved to a new key.
func (a *App) refreshSync() {
	sessions, err := a.src.List(context.Background())
	a.status = a.src.Status()
	if err != nil {
		a.setListErr("读取 session 列表失败，稍后会自动重试", err.Error())
		return
	}
	a.setListErr("", "")
	a.setSessions(sessions)
	if list, err := a.src.Workspaces(context.Background()); err == nil {
		a.setWorkspaces(list)
	}
}

// Start reads the list after the window is on screen and opens the most recent
// session, so a daemon that is slow or restarting delays the rows instead of
// keeping the window closed. It is a no-op after the first call.
func (a *App) Start() {
	if a.started {
		return
	}
	a.started = true
	a.refreshAsync(true)
}

// refreshAsync rereads the list without blocking the UI thread. The footer's
// refresh button and the first look at the data use this path. openFirst opens
// the newest session once the rows arrive, for a window that started empty.
func (a *App) refreshAsync(openFirst bool) {
	if a.refreshing {
		return
	}
	a.refreshing = true
	go func() {
		ctx := context.Background()
		// A manual refresh should see a session another process just wrote,
		// not just what the last daemon upload left in the store.
		a.src.Refresh(ctx)
		sessions, err := a.src.List(ctx)
		status := a.src.Status()
		workspaces, wsErr := a.src.Workspaces(ctx)
		a.onMain(func() {
			a.refreshing = false
			a.status = status
			if wsErr == nil {
				a.setWorkspaces(workspaces)
			}
			if err != nil {
				a.setListErr("读取 session 列表失败，稍后会自动重试", err.Error())
			} else {
				a.setListErr("", "")
				a.setSessions(sessions)
				if openFirst && a.selected == "" && len(a.sessions) > 0 {
					a.openSession(a.sessions[0].Key)
				}
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// openSession loads a session's structured detail, prices it once, and keeps
// the result for the sidebar row and for returning to it.
func (a *App) openSession(key string) {
	a.completions.target = source.TurnCompletion{}
	a.openSessionRoute(key)
}

func (a *App) openSessionRoute(key string) {
	if key == "" {
		return
	}
	// Opening a session leaves the new-conversation window, even when the
	// clicked row is the one that was open before it.
	a.newChat = nil
	a.settings = nil
	s, ok := a.session(key)
	if !ok {
		return
	}
	// A session this window is still starting has no transcript to read; its
	// pane is the first message waiting for the source.
	if sh := a.shellAt(key); sh != nil {
		a.selectShell(sh)
		return
	}
	a.reviews.overview = store.Ref{}
	a.reviews.histories = nil
	a.reviews.create = nil
	a.slash = slashState{}
	a.quota = nil
	if a.pickOpen == "watch" {
		a.pickOpen = ""
	}
	if a.filePane != nil && a.filePane.origin.Key != "" {
		a.filePane = nil
	}
	// Text typed but not sent belongs to the session it was typed in; it comes
	// back when that session is opened again. Clicking the open session is not
	// a switch, so it leaves the draft alone.
	if a.selected != "" && a.selected != key {
		a.clearTurnResults()
		a.drafts[a.selected] = a.draft
		a.attachmentDrafts[a.selected] = a.attachments
		a.quoteDrafts[a.selected] = a.quotes
		a.draft = a.drafts[key]
		a.attachments = append([]string(nil), a.attachmentDrafts[key]...)
		a.quotes = slices.Clone(a.quoteDrafts[key])
		a.annotations = annotationPanel{}
	}
	// A saved draft is already edited text: Up moves inside it instead of
	// replacing it. An empty composer is fresh, so Up may walk the history.
	if strings.TrimSpace(a.draft) != "" || len(a.attachments) > 0 {
		a.markEditing(key)
	} else {
		a.resetComposer(key)
	}
	a.completions.rendered = nil
	a.selected = key
	a.setSelected(key)
	a.refreshQueued(key)
	a.detailErr = ""
	a.detailLoading = false
	a.sendErr = ""
	a.receipt = ""
	a.chat.FollowEnd = false
	a.scrollToLast = true

	d, cached := a.details[key]
	if cached {
		d.Session = s
		a.observeLiveTurn(d)
	}
	a.detail = d
	_, windowStream := a.src.(windowFollower)
	if windowStream {
		a.stopConversationFeed()
		a.detailLoading = !cached
		a.syncConversationFeed()
	} else if a.completions.target.Session == key || !cached || s.Unread || s.Updated.After(d.LoadedThrough) {
		if a.win == nil {
			a.readSessionNow(s)
		} else {
			a.detailLoading = true
			go a.readSession(s)
		}
	}

	a.modelChoice = s.Model
	a.sessionModel = s.Model
	if a.modelChoice == "" {
		a.modelChoice = "默认"
	}
	a.effortChoice = s.Effort
	a.sessionEffort = s.Effort
	if a.effortChoice == "" {
		a.effortChoice = "默认"
	}
}

// readSessionNow reads a transcript on the calling thread. Startup and tests
// use it, before a frame could be blocked.
func (a *App) readSessionNow(s model.Session) {
	events, err := a.src.Events(context.Background(), s.Key)
	if err != nil {
		a.detail = nil
		a.detailErr = err.Error()
	} else {
		a.applyEvents(s, events)
		a.markRead(s.Key, readThrough(s, events))
	}
}

// readSession reads one in the background and shows it only if it is still
// the session on screen when the read returns.
func (a *App) readSession(s model.Session) {
	events, err := a.src.Events(context.Background(), s.Key)
	a.onMain(func() {
		if a.selected != s.Key {
			return
		}
		a.detailLoading = false
		if err != nil {
			a.detail = nil
			a.detailErr = err.Error()
		} else if row, ok := a.session(s.Key); ok {
			a.applyEvents(row, events)
			a.detail.LoadedThrough = readThrough(s, events)
			a.markRead(s.Key, a.detail.LoadedThrough)
		}
		if a.win != nil {
			a.win.Invalidate()
		}
	})
}

// readThrough is how far opening a session read it: the row's update time,
// or the last event when it is newer.
func readThrough(s model.Session, events []engine.Event) time.Time {
	at := s.Updated
	if len(events) > 0 && events[len(events)-1].Time.After(at) {
		at = events[len(events)-1].Time
	}
	return at
}

// applyEvents rebuilds one session's detail. It preserves the open tool cards
// and thinking blocks across a live refresh, so a running turn does not close
// what the user opened.
func (a *App) applyEvents(s model.Session, events []engine.Event) {
	a.dropStartedPending(events)
	// The message the composer echoed has reached the transcript; the real
	// event takes over from here. The echo is kept only while the collected
	// events cannot show the message itself.
	if echo, ok := a.echo[s.Key]; ok && echoLanded(echo, events) {
		delete(a.echo, s.Key)
	}
	d := present.Detail(s, events)
	d.LoadedThrough = readThrough(s, events)
	preserveOpen(a.details[s.Key], d)
	a.details[s.Key] = d
	a.costs[s.Key] = d.Cost
	a.observeLiveTurn(d)
	if a.selected == s.Key {
		a.detail = d
		a.detailErr = ""
	}
}

// preserveOpen copies the expanded state of matching blocks by position and
// tool identity. Positions are stable in an append-only transcript.
func preserveOpen(old, next *model.Detail) {
	if old == nil || next == nil || old.Session.Key != next.Session.Key {
		return
	}
	tools := map[string]bool{}
	var thinking []bool
	for _, turn := range old.Turns {
		for _, block := range turn.Blocks {
			switch {
			case block.Kind == model.BlockTool && block.Tool != nil:
				if block.Open {
					tools[block.Tool.CallID+"|"+block.Tool.Name+"|"+block.Tool.Summary] = true
				}
			case block.Kind == model.BlockThinking:
				thinking = append(thinking, block.Open)
			}
		}
	}
	// Transcripts are append-only, so a turn keeps its position; that is
	// enough to carry whether the user folded it open.
	for i := range next.Turns {
		if i < len(old.Turns) {
			next.Turns[i].Open = old.Turns[i].Open
		}
	}
	n := 0
	for _, turn := range next.Turns {
		for _, block := range turn.Blocks {
			switch {
			case block.Kind == model.BlockTool && block.Tool != nil:
				block.Open = tools[block.Tool.CallID+"|"+block.Tool.Name+"|"+block.Tool.Summary]
			case block.Kind == model.BlockThinking:
				if n < len(thinking) {
					block.Open = thinking[n]
				}
				n++
			}
		}
	}
}

func (a *App) session(key string) (model.Session, bool) {
	for _, s := range a.sessions {
		if s.Key == key {
			return s, true
		}
	}
	if d, ok := a.details[key]; ok {
		return d.Session, true
	}
	if e := a.completions.target; e.Session != "" && e.Session == key {
		return model.Session{
			Key: key, Title: e.Title, Machine: e.Machine, Updated: e.FinishedAt,
			Remote: strings.HasPrefix(key, "r:"),
		}, true
	}
	return model.Session{}, false
}

func (a *App) filteredSessions() []model.Session {
	q := strings.ToLower(strings.TrimSpace(a.query))
	engine := strings.ToLower(strings.TrimSpace(a.engineChoice))
	byActivity := a.mode == int(tree.ByActivity)
	cutoff := a.windowCutoff()
	out := make([]model.Session, 0, len(a.sessions))
	eligible := make([]model.Session, 0, len(a.sessions))
	for _, s := range a.sessions {
		if s.Archived && !a.showArchived {
			continue
		}
		switch tree.Mode(a.mode) {
		case tree.ByLocal:
			if s.Remote {
				continue
			}
		case tree.ByRemote:
			if !s.Remote {
				continue
			}
		}
		if engine != "" && engine != "全部引擎" && strings.ToLower(s.Engine) != engine {
			continue
		}
		eligible = append(eligible, s)
		// A recent window means "was active at any point", not "is active
		// now", so the active-only switch belongs to the other modes. A
		// followed session stays past the window until the user lets it go.
		if byActivity {
			if s.Updated.Before(cutoff) && !s.Followed {
				continue
			}
		} else if a.activeOnly && !s.Active {
			continue
		}
		if q != "" && !matches(s, q) {
			continue
		}
		out = append(out, s)
	}
	out = tree.WithAncestors(out, eligible)
	present.SortSessions(out)
	return out
}

// sidebarCacheFor bounds how long the filtered rows may outlive a change only
// the clock makes: the activity window moves as time passes.
const sidebarCacheFor = 30 * time.Second

// sidebarTreeCache is the last filtered list and its tree, with the inputs
// that produced them.
type sidebarTreeCache struct {
	valid                    bool
	at                       time.Time
	query, engine, window    string
	mode                     int
	activeOnly, showArchived bool
	sessions, workspaces     uint64
	visible                  []model.Session
	roots                    []*tree.Node
}

// sidebarTree returns the rows the sidebar shows and their tree, rebuilding
// them only when one of their inputs changed.
func (a *App) sidebarTree() ([]model.Session, []*tree.Node) {
	c := &a.treeCache
	if c.valid && time.Since(c.at) < sidebarCacheFor &&
		c.query == a.query && c.engine == a.engineChoice && c.window == a.windowChoice &&
		c.mode == a.mode && c.activeOnly == a.activeOnly && c.showArchived == a.showArchived &&
		c.sessions == a.sessionsRev && c.workspaces == a.workspacesRev {
		return c.visible, c.roots
	}
	c.valid, c.at = true, time.Now()
	c.query, c.engine, c.window = a.query, a.engineChoice, a.windowChoice
	c.mode, c.activeOnly, c.showArchived = a.mode, a.activeOnly, a.showArchived
	c.sessions, c.workspaces = a.sessionsRev, a.workspacesRev
	c.visible = a.filteredSessions()
	c.roots = tree.BuildWithWorkspaces(c.visible, tree.Mode(a.mode), a.treeWorkspaces())
	return c.visible, c.roots
}

func (a *App) windowOptions() []string {
	return []string{"1 小时", "3 小时", "1 天", "1 周", "1 个月"}
}

// windowCutoff is the oldest update time the activity view keeps. A month and
// a week go by the calendar so "1 个月" means the same date last month.
func (a *App) windowCutoff() time.Time {
	now := time.Now()
	switch a.windowChoice {
	case "1 小时":
		return now.Add(-time.Hour)
	case "3 小时":
		return now.Add(-3 * time.Hour)
	case "1 周":
		return now.AddDate(0, 0, -7)
	case "1 个月":
		return now.AddDate(0, -1, 0)
	default:
		return now.AddDate(0, 0, -1)
	}
}

func matches(s model.Session, q string) bool {
	fields := []string{s.Title, s.CWD, s.Workspace, s.Engine, s.Machine, s.Model, s.Status, s.Key, s.AgentPath, s.ProjectID, s.ProjectName, s.ProjectPath}
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
}

func (a *App) engineOptions() []string {
	set := map[string]bool{"全部引擎": true}
	for _, s := range a.sessions {
		if s.Engine != "" {
			set[strings.ToLower(s.Engine)] = true
		}
	}
	opts := make([]string, 0, len(set))
	for e := range set {
		opts = append(opts, e)
	}
	sort.Slice(opts, func(i, j int) bool {
		if opts[i] == "全部引擎" {
			return true
		}
		if opts[j] == "全部引擎" {
			return false
		}
		return opts[i] < opts[j]
	})
	return opts
}
