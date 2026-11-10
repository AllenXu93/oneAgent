// Package view builds the desktop's native interface. It reads sessions through
// the source interface; nothing here knows whether a row is managed, collected
// on this machine, or collected on another one.
package view

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/AllenXu93/oneAgent/app/desktop/resources"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
)

// App is the window's state.
type App struct {
	src source.Source
	win *mygo.Window

	// Sidebar controls and the last list read. theme is the color palette,
	// remembered by the source across launches.
	theme        string
	mode         int
	engineChoice string
	activeOnly   bool
	windowChoice string
	query        string
	sessions     []model.Session
	workspaces   []source.Workspace
	listErr      string
	refreshing   bool
	status       string
	// showArchived brings back the rows put away from the sidebar.
	showArchived bool
	// edit is the small inline form above the tree: renaming a session or a
	// workspace, or giving a directory a workspace name.
	edit  *inlineEdit
	uiErr string

	// newChat is the new-conversation window shown in place of a session.
	// engines is what this machine's CLIs offer, read once and kept.
	newChat        *newChatState
	engines        []source.EngineInfo
	enginesLoaded  bool
	enginesLoading bool
	enginesErr     string

	// The selection and what has been opened this run. A price is known
	// only for a session opened since the app started.
	selected  string
	detail    *model.Detail
	details   map[string]*model.Detail
	costs     map[string]model.CostSummary
	expanded  map[string]bool
	detailErr string

	tab      int
	chat     ui.ListState
	activity ui.ScrollState
	tree     ui.ScrollState
	rawText  string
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
	modelChoice      string
	effortChoice     string
	sessionModel     string
	sessionEffort    string
	sending          map[string]bool
	inflight         map[string]bool
	// pending are the messages queued behind running turns, in the order they
	// were sent. The composer shows each one, and can move it into the running
	// turn, take it back for editing, or delete it.
	pending []pendingSend
	// steering and pendingBusy name the queued turn an action is working on,
	// so only that row shows 处理中….
	steering    string
	pendingBusy string
	// stopping names the session whose running turn this window is stopping.
	stopping map[string]bool
	// images caches decoded pictures shown in user messages, by path.
	images map[string]ui.ImageSource
	// history is each session's sent prompts and whether its composer is still
	// fresh, for Up and Down in the composer.
	history map[string]*promptHistory
	sendErr string
	receipt string
	// watching counts sends whose follow-up poll is still running. It lets
	// tests wait for the goroutine instead of sleeping.
	watching sync.WaitGroup
	// pollOnce starts the background reader that keeps the list and the open
	// session current without a manual refresh.
	pollOnce sync.Once
	// selMu guards selKey, which the poll goroutine reads while the window
	// thread changes it.
	selMu  sync.RWMutex
	selKey string

	sidebarWidth float32
	md           markdown.Options
	mdKey        string
	fileScroll   ui.ScrollState
	filesDetail  *model.Detail
	files        []sessionFile
	diffs        map[string]*editor.DiffState
}

// New creates the app, reads the session list, and opens the most recent
// session so the first frame shows both the tree and what a session looks like.
func New(src source.Source) *App {
	a := &App{
		src:              src,
		theme:            normalizePalette(src.Theme(context.Background())),
		mode:             int(tree.ByActivity),
		engineChoice:     "全部引擎",
		windowChoice:     "1 天",
		details:          map[string]*model.Detail{},
		costs:            map[string]model.CostSummary{},
		expanded:         map[string]bool{},
		drafts:           map[string]string{},
		attachmentDrafts: map[string][]string{},
		sending:          map[string]bool{},
		inflight:         map[string]bool{},
		stopping:         map[string]bool{},
		images:           map[string]ui.ImageSource{},
		history:          map[string]*promptHistory{},
		diffs:            map[string]*editor.DiffState{},
		sidebarWidth:     320,
		effortChoice:     "默认",
	}
	a.refreshSync()
	if len(a.sessions) > 0 {
		a.openSession(a.sessions[0].Key)
	}
	return a
}

// Attach gives the app its window, for updates from a running turn, and
// starts the reader that follows what other processes write to the store.
func (a *App) Attach(win *mygo.Window) {
	a.win = win
	win.OnFileDrop(func(e *mygo.FileDropEvent) {
		a.onMain(func() {
			a.addAttachments(e.Paths)
			win.Invalidate()
		})
	})
	a.pollOnce.Do(func() { go a.poll() })
}

// View builds the window.
func (a *App) View(c *ui.Context) {
	// The window's own palette, applied on every frame so a change of the
	// appearance or the chosen skin shows at once. Prose gets the theme one
	// size up.
	t := themeFor(a.theme, c.Theme())
	c.SetTheme(t)
	a.md.Theme = markdownTheme(t)
	ui.Split(c, &a.sidebarWidth, func() {
		a.sidebar(c)
	}, func() {
		a.main(c)
	}).SplitReset(320).Fill()
}

func (a *App) sidebar(c *ui.Context) {
	t := c.Theme()
	colors := a.colors(c)
	all := a.sessions
	visible := a.filteredSessions()
	roots := tree.BuildWithWorkspaces(visible, tree.Mode(a.mode), a.treeWorkspaces())

	ui.Column(c).Fill().Background(colors.sidebar).BorderEndWidth(1).BorderColor(t.Border).
		Children(func() {
			ui.Row(c).Padding(22, 18, 20, 18).Gap(12).AlignItems(ui.Center).Children(func() {
				ui.Image(c, resources.AppIcon).Size(34, 34)
				ui.Column(c).Gap(2).Children(func() {
					ui.Text(c, "oneAgent").FontSize(16.5).FontWeight(650).LetterSpacing(-0.2)
					ui.Text(c, "本机会话").FontSize(10).TextColor(t.TextMuted)
				})
				ui.Spacer(c)
				badge(c, fmt.Sprintf("%d", len(all)), t.TextMuted, tint(t.TextMuted, 0.10))
			})

			ui.Column(c).Padding(0, 16).Gap(10).Children(func() {
				ui.Segmented(c, &a.mode, "活跃对话", "目录", "工作空间").FillWidth()
				ui.SearchField(c, &a.query).Placeholder("搜索标题、目录、工作空间").FillWidth()
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					if a.mode == int(tree.ByActivity) {
						// The widget's own minimum is a multiple of the theme's
						// spacing; here the two controls share one row, so the
						// explicit width decides.
						ui.Select(c, &a.windowChoice, a.windowOptions()).
							MinWidth(0).Width(112)
					} else {
						ui.Checkbox(c, &a.activeOnly, "仅活跃")
					}
					ui.Spacer(c)
					ui.Select(c, &a.engineChoice, a.engineOptions()).
						MinWidth(0).Width(148)
				})
			})

			if a.edit != nil {
				a.editForm(c)
			}

			if a.listErr != "" {
				ui.Text(c, a.listErr).FontSize(10).TextColor(t.Danger).Padding(2, 12).SingleLine().
					Tooltip(a.listErr)
			}
			if a.uiErr != "" {
				ui.Text(c, a.uiErr).FontSize(10).TextColor(t.Danger).Padding(2, 12).SingleLine().
					Tooltip(a.uiErr)
			}

			// The session list is a sheet of its own inside the sidebar:
			// rounded, a shade apart from the chrome, and outlined by it, so
			// the list separates from the controls above without a rule.
			ui.Column(c).Grow(1).FillWidth().Padding(6, 9, 4, 9).Children(func() {
				ui.Scroll(c).TrackScroll(&a.tree).Grow(1).FillWidth().Padding(8, 6).
					Radius(12).Background(colors.list).Children(func() {
					if len(roots) == 0 {
						message := "没有匹配的 session"
						switch {
						case len(all) == 0 && a.listErr == "":
							message = "还没有收集到 session"
						case a.mode == int(tree.ByWorkspace) && len(a.workspaces) == 0:
							message = "还没有工作空间；右键一个目录设为 workspace"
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
				ui.Text(c, fmt.Sprintf("%d / %d sessions", len(visible), len(all))).FontSize(10.5).TextColor(t.TextMuted)
				if archived := a.archivedCount(); archived > 0 || a.showArchived {
					label := fmt.Sprintf("已归档 %d", archived)
					if a.showArchived {
						label = "隐藏已归档"
					}
					action := ui.Text(c, label).FontSize(10.5).TextColor(t.TextMuted).
						Padding(3, 7).Radius(6)
					if action.Hovered() {
						action.Background(t.SurfaceHover).TextColor(t.Text)
					}
					if action.Clicked() {
						a.showArchived = !a.showArchived
					}
				}
				ui.Spacer(c)
				// The color skin lives with the other window-wide choices, and
				// its dot shows the accent in use before the menu is opened.
				appearance := ui.Row(c).Gap(5).AlignItems(ui.Center).
					Padding(4, 8).Radius(7).Background(tint(t.TextMuted, 0.08)).
					Tooltip("换肤")
				if appearance.Hovered() {
					appearance.Background(t.SurfaceHover)
				}
				appearance.Children(func() {
					ui.Row(c).Width(7).Height(7).Radius(3.5).Background(t.Accent)
					ui.Text(c, "外观").FontSize(10.5).TextColor(t.TextMuted)
				})
				appearance.Menu(func(m *ui.Menu) {
					for _, name := range paletteOrder {
						if m.Item(paletteLabel(name)).Radio(name == a.theme).Chosen() {
							a.setTheme(name)
						}
					}
				})
				label := "刷新"
				if a.refreshing {
					label = "刷新中…"
				}
				refresh := ui.Text(c, label).FontSize(10.5).TextColor(t.TextMuted).
					Padding(4, 9).Radius(7).Background(tint(t.TextMuted, 0.08))
				if refresh.Hovered() {
					refresh.Background(t.SurfaceHover).TextColor(t.Text)
				}
				if refresh.Clicked() && !a.refreshing {
					a.refreshAsync()
				}
			})
			ui.Text(c, a.status).FontSize(9).TextColor(t.TextMuted).SingleLine().
				Padding(0, 12, 7, 12).Tooltip(a.status)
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
// among them and open branches.
func (a *App) treeView(c *ui.Context, roots []*tree.Node) {
	tr := ui.TreeBase(c)
	tr.Root.Gap(4).Children(func() {
		var build func(n *tree.Node)
		build = func(n *tree.Node) {
			c.Key(n.Key)
			if n.Session != nil {
				a.sessionRow(c, tr, n)
				return
			}
			open, ok := a.expanded[n.Key]
			if !ok {
				// Show the sessions on the first frame; the user can
				// collapse a directory and that choice sticks.
				open = true
			}
			item := tr.Item(&open)
			a.directoryRow(c, item, n, open)
			if item.Row.Clicked() {
				open = !open
			}
			item.Group(func() {
				for _, child := range n.Children {
					build(child)
				}
			})
			a.expanded[n.Key] = open
		}
		for _, root := range roots {
			build(root)
		}
	})
}

func (a *App) directoryRow(c *ui.Context, item ui.TreeItemParts, n *tree.Node, open bool) {
	t := c.Theme()
	ws := ""
	label := n.Name
	if n.Workspace {
		ws = n.Name
	} else if name := a.workspaceAt(n.Path); name != "" {
		ws, label = name, name
	}
	row := item.Row.FillWidth().Clip().Gap(9).AlignItems(ui.Center).
		Padding(8, 10).PaddingStart(6 + 14*float32(n.Depth)).Radius(9)
	if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		if len(n.Children) > 0 {
			arrow := chevronRightMark
			if open {
				arrow = chevronDownMark
			}
			ui.Icon(c, arrow).Size(10, 10).TextColor(t.TextMuted)
		} else {
			// An empty workspace still gets a row, but there is nothing to
			// open; leave the arrow's space so names line up.
			ui.Row(c).Width(10)
		}
		icon, color := folderMark, t.TextMuted
		if ws != "" {
			icon, color = workspaceMark, t.Accent
		}
		ui.Icon(c, icon).Size(15, 15).TextColor(color)
		ui.Text(c, label).FontSize(14).FontWeight(600).SingleLine().Grow(1).
			Tooltip(n.Path)
		ui.Text(c, strconv.Itoa(n.Count)).FontSize(10).TextColor(t.TextMuted).
			Padding(1, 6).Radius(6).Background(tint(t.TextMuted, 0.08))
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
		if n.Path != "" && !nodeRemote(n) {
			add := ui.Row(c).Width(20).Height(20).Radius(5).
				Justify(ui.Center).AlignItems(ui.Center).Tooltip("新对话").
				OnClick(func() { a.openNewChat(n.Path) })
			if add.Hovered() {
				add.Background(t.SurfaceHover)
			}
			add.Children(func() {
				ui.Icon(c, plusMark).Size(13, 13).TextColor(t.TextMuted)
			})
		}
	})
	keys := archivableKeys(n)
	row.ContextMenu(func(m *ui.Menu) { a.directoryMenu(m, n, ws, keys) })
}

// directoryMenu fills the actions a directory row offers, from both its
// right-click menu and its "…" button.
func (a *App) directoryMenu(m *ui.Menu, n *tree.Node, ws string, keys []string) {
	// A workspace belongs to one machine's registry, so a directory that only
	// holds another machine's sessions cannot be registered here, nor start a
	// conversation in this window.
	if n.Path != "" && !nodeRemote(n) {
		if m.Item("新对话").Chosen() {
			a.openNewChat(n.Path)
		}
		m.Separator()
		if ws == "" {
			if m.Item("设为 workspace…").Chosen() {
				a.beginWorkspaceCreate(n.Path)
			}
		} else {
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
		if m.Item("在 Finder 中显示").Chosen() {
			revealPath(n.Path)
		}
		if len(keys) > 0 {
			m.Separator()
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
			return
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	walk(n)
	return keys
}

func (a *App) sessionRow(c *ui.Context, tr ui.TreeParts, n *tree.Node) {
	t := c.Theme()
	s := n.Session
	item := tr.Item(nil)
	row := item.Row.FillWidth().Clip().Gap(10).AlignItems(ui.Center).
		Padding(8, 10).PaddingStart(20 + 14*float32(n.Depth)).Radius(10)
	selected := a.selected == s.Key
	switch {
	case selected:
		// The list sheet is bright, so selection carries more of the accent
		// than it did on the darker sidebar fill.
		row.Background(tint(t.Accent, 0.20))
	case row.Hovered():
		row.Background(tint(t.Text, 0.05))
	}
	row.Children(func() {
		engineAvatar(c, s.Engine, 24)
		ui.Column(c).Grow(1).Clip().Gap(3).Children(func() {
			ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
				if s.Unread {
					ui.Row(c).Width(6).Height(6).Radius(3).Background(t.Accent).
						Tooltip("未读")
				}
				title := ui.Text(c, s.Title).FontSize(13.5).SingleLine().Grow(1).Tooltip(s.Title)
				if selected {
					title.FontWeight(600)
				}
				if cs, ok := a.costs[s.Key]; ok {
					ui.Text(c, costShort(cs)).FontSize(10.5).TextColor(t.TextMuted)
				}
			})
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				if s.Pinned {
					ui.Icon(c, pinMark).Size(10, 10).TextColor(t.Accent)
				}
				if s.Status != "" {
					color := statusColor(t, s.Status)
					badge(c, statusLabel(s.Status), color, tint(color, 0.12))
				}
				if s.Remote && s.Machine != "" {
					ui.Text(c, s.Machine).FontSize(10).TextColor(t.TextMuted).SingleLine()
				} else if a.mode == int(tree.ByWorkspace) {
					if dir := filepath.Base(s.CWD); dir != "" && dir != s.Workspace {
						ui.Text(c, dir).FontSize(10).TextColor(t.TextMuted).SingleLine()
					}
				}
				ui.Spacer(c)
				ui.Text(c, relative(s.Updated)).FontSize(10).TextColor(t.TextMuted)
			})
		})
	})
	if row.Clicked() {
		a.openSession(s.Key)
	}
	row.ContextMenu(func(m *ui.Menu) {
		if m.Item("重命名…").Chosen() {
			a.beginSessionRename(s)
		}
		if s.Pinned {
			if m.Item("取消置顶").Chosen() {
				a.setPinned(s.Key, false)
			}
		} else if m.Item("置顶").Chosen() {
			a.setPinned(s.Key, true)
		}
		if s.Archived {
			if m.Item("取消归档").Chosen() {
				a.setArchived(s.Key, false)
			}
		} else if m.Item("归档").Chosen() {
			a.setArchived(s.Key, true)
		}
	})
}

func (a *App) main(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Fill().Background(t.Background).Children(func() {
		if a.newChat != nil {
			a.newChatView(c)
			return
		}
		if a.detail == nil {
			ui.Column(c).Fill().Center().Gap(12).Padding(36).Children(func() {
				switch {
				case a.detailErr != "":
					ui.Text(c, "打不开这个 session").FontSize(16).Bold().TextColor(t.Danger)
					ui.Text(c, a.detailErr).FontSize(12).TextColor(t.TextMuted).TextAlign(ui.Center)
					if ui.PrimaryButton(c, "重试").Clicked() {
						a.openSession(a.selected)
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
		a.header(c)
		ui.Divider(c)
		a.tabBar(c)
		ui.Divider(c)
		switch a.tab {
		case 0:
			a.conversation(c)
		case 1:
			a.activityView(c)
		case 2:
			a.filesView(c)
		default:
			a.rawView(c)
		}
		a.composer(c)
	})
}

// refreshSync reads the list on the calling goroutine. It is used at startup
// and right after a send, when the selection may have moved to a new key.
func (a *App) refreshSync() {
	sessions, err := a.src.List(context.Background())
	a.status = a.src.Status()
	if err != nil {
		a.listErr = "读取 session 列表失败: " + err.Error()
		return
	}
	a.listErr = ""
	a.sessions = sessions
	present.SortSessions(a.sessions)
	if list, err := a.src.Workspaces(context.Background()); err == nil {
		a.workspaces = list
	}
}

// refreshAsync rereads the list without blocking the UI thread. The footer's
// refresh button and the first look at the data use this path.
func (a *App) refreshAsync() {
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
				a.workspaces = workspaces
			}
			if err != nil {
				a.listErr = "读取 session 列表失败: " + err.Error()
			} else {
				a.listErr = ""
				a.sessions = sessions
				present.SortSessions(a.sessions)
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
	if key == "" {
		return
	}
	// Opening a session leaves the new-conversation window, even when the
	// clicked row is the one that was open before it.
	a.newChat = nil
	s, ok := a.session(key)
	if !ok {
		return
	}
	// Text typed but not sent belongs to the session it was typed in; it comes
	// back when that session is opened again. Clicking the open session is not
	// a switch, so it leaves the draft alone.
	if a.selected != "" && a.selected != key {
		a.drafts[a.selected] = a.draft
		a.attachmentDrafts[a.selected] = a.attachments
		a.draft = a.drafts[key]
		a.attachments = append([]string(nil), a.attachmentDrafts[key]...)
	}
	// A saved draft is already edited text: Up moves inside it instead of
	// replacing it. An empty composer is fresh, so Up may walk the history.
	if strings.TrimSpace(a.draft) != "" || len(a.attachments) > 0 {
		a.markEditing(key)
	} else {
		a.resetComposer(key)
	}
	a.selected = key
	a.setSelected(key)
	a.detailErr = ""
	a.sendErr = ""
	a.receipt = ""
	a.chat.FollowEnd = false
	a.scrollToLast = true

	events, err := a.src.Events(context.Background(), key)
	if err != nil {
		a.detail = nil
		a.rawText = ""
		a.detailErr = err.Error()
	} else {
		a.applyEvents(s, events)
	}
	// Opening a session is reading it, up to whatever the list last saw.
	at := s.Updated
	if err == nil && len(events) > 0 && events[len(events)-1].Time.After(at) {
		at = events[len(events)-1].Time
	}
	a.markRead(key, at)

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

// applyEvents rebuilds one session's detail. It preserves the open tool cards
// and thinking blocks across a live refresh, so a running turn does not close
// what the user opened.
func (a *App) applyEvents(s model.Session, events []engine.Event) {
	a.dropStartedPending(events)
	d := present.Detail(s, events)
	preserveOpen(a.details[s.Key], d)
	a.details[s.Key] = d
	a.costs[s.Key] = d.Cost
	if a.selected == s.Key {
		a.detail = d
		a.rawText = d.Raw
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
	return model.Session{}, false
}

func (a *App) filteredSessions() []model.Session {
	q := strings.ToLower(strings.TrimSpace(a.query))
	engine := strings.ToLower(strings.TrimSpace(a.engineChoice))
	byActivity := a.mode == int(tree.ByActivity)
	cutoff := a.windowCutoff()
	out := make([]model.Session, 0, len(a.sessions))
	for _, s := range a.sessions {
		if s.Archived && !a.showArchived {
			continue
		}
		// A recent window means "was active at any point", not "is active
		// now", so the active-only switch belongs to the other two modes.
		if byActivity {
			if s.Updated.Before(cutoff) {
				continue
			}
		} else if a.activeOnly && !s.Active {
			continue
		}
		if engine != "" && engine != "全部引擎" && strings.ToLower(s.Engine) != engine {
			continue
		}
		if q != "" && !matches(s, q) {
			continue
		}
		out = append(out, s)
	}
	present.SortSessions(out)
	return out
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
	fields := []string{s.Title, s.CWD, s.Workspace, s.Engine, s.Machine, s.Model, s.Status, s.Key}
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
