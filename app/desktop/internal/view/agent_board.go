package view

import (
	"fmt"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

var boardMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<g fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round">
<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M9 4v16M15 4v16M5.5 8h1M11.5 8h1M17.5 8h1M5.5 12h1"/></g></svg>`))

const (
	boardAttention = iota
	boardRunning
	boardDone
	boardColumns
)

var boardTitles = [boardColumns]string{"待处理", "运行中", "已完成"}

// Only the selected preview owns a transcript. The columns use list metadata.
type agentBoard struct {
	workspaceKey, workspaceName string
	window                      string
	workspaces                  []pickOption
	preview                     *sideConversation
	column                      int
	recent                      []*model.Session
	branch, branchDir           string
	query, applied              string
	shownKey                    string
	at                          time.Time
	lists                       [boardColumns]ui.ListState
	sessions                    []model.Session
	rows                        [boardColumns][]*model.Session
	parents                     map[string]string
	branches                    sessionBranches
	expanded                    map[string]bool
	matches                     int
	byKey                       map[string]*model.Session
	groups                      map[store.Ref]*reviewGroup
	membership                  map[string]store.Ref
}

func boardColumn(s model.Session, now time.Time) int {
	switch {
	case s.Archived:
		return -1
	case sidebarStatusMatches("待处理", s, now):
		return boardAttention
	case sidebarStatusMatches("运行中", s, now):
		return boardRunning
	case sidebarStatusMatches("已完成", s, now):
		return boardDone
	default:
		return -1
	}
}

func agentStateLabel(s model.Session) string {
	if s.Status == "" && s.Active {
		return "运行中"
	}
	return statusLabel(s.Status, s.IncompleteReason)
}

func (b *agentBoard) singleMatch() string {
	if b.applied == "" || b.matches != 1 {
		return ""
	}
	key := ""
	for _, rows := range b.rows {
		if len(rows) > 1 || len(rows) == 1 && key != "" {
			return ""
		}
		if len(rows) == 1 {
			key = rows[0].Key
		}
	}
	return key
}

func (a *App) openBoardSession(key string) {
	a.closeBoard()
	a.revealHomeSession(key)
	if a.selected != key || a.reviews.overview.NativeID != "" || a.assistant != nil || a.recap != nil || a.detail == nil {
		a.openSession(key)
	}
}

func (b *agentBoard) refresh(a *App) {
	a.sidebarTree()
	q := strings.ToLower(strings.TrimSpace(b.query))
	if b.at == a.treeCache.at && b.applied == q {
		return
	}
	if b.at != a.treeCache.at {
		b.at = a.treeCache.at
		// Resolve workspace membership from the tree before time and status
		// filtering, so an inactive parent still scopes its active children.
		roots := tree.BuildWithWorkspaces(a.sessions, tree.ByWorkspace, a.treeWorkspaces())
		b.workspaces = []pickOption{{label: "全部工作空间", checked: b.workspaceKey == ""}}
		if b.workspaceKey == boardSidebarSelection && len(a.workspaceChoices) == 0 {
			b.workspaceKey = ""
			b.workspaces[0].checked = true
		}
		if len(a.workspaceChoices) > 0 {
			b.workspaces = append(b.workspaces, pickOption{label: "侧栏选择", value: boardSidebarSelection, checked: b.workspaceKey == boardSidebarSelection})
		}
		for _, r := range roots {
			if r.Workspace {
				b.workspaces = append(b.workspaces, pickOption{label: r.Name, value: r.Key, checked: r.Key == b.workspaceKey})
			}
		}
		visible, _ := a.filterSessionRows(sessionRowFilter{cutoff: windowCutoff(b.window, b.at), sidebarWorkspace: b.workspaceKey == boardSidebarSelection})
		if b.scoped() {
			visible = b.workspaceSessions(roots, visible)
		}
		b.sessions = visible
		b.groups, b.membership = a.reviewGroups()
		b.byKey = make(map[string]*model.Session, len(visible))
		b.parents = tree.ParentKeys(visible)
		for i := range visible {
			b.byKey[visible[i].Key] = &visible[i]
		}
	}
	if q != b.applied {
		b.applied = q
		b.resetLists()
	}
	b.rows = [boardColumns][]*model.Session{}
	b.recent = nil
	var selected *model.Session
	var matched []*model.Session
	for i := range b.sessions {
		s := &b.sessions[i]
		col := boardColumn(*s, b.at)
		if col < 0 {
			continue
		}
		if q != "" && !matches(*s, q) && !strings.Contains(strings.ToLower(tree.AgentLabel(*s)), q) && !strings.Contains(agentStateLabel(*s), q) {
			continue
		}
		matched = append(matched, s)
		if b.preview != nil && b.preview.session.Key == s.Key {
			selected = s
		}
	}
	b.matches = len(matched)
	roots, branches := groupSessions(matched, b.parents, b.at)
	b.branches = branches
	for _, s := range roots {
		col := boardColumn(*branches.lead(s), b.at)
		b.rows[col] = append(b.rows[col], s)
		if len(b.recent) < 3 {
			b.recent = append(b.recent, s)
		}
	}
	if len(b.rows[b.column]) == 0 && (q != "" || b.column == boardAttention) {
		for i, rows := range b.rows {
			if len(rows) > 0 {
				b.column = i
				break
			}
		}
	}
	if selected == nil {
		b.stopPreview()
	} else {
		b.preview.session = *selected
	}
}

const boardSidebarSelection = "sidebar"

func (b *agentBoard) scoped() bool {
	return b.workspaceKey != "" && b.workspaceKey != boardSidebarSelection
}

func (b *agentBoard) resetLists() {
	for i := range b.lists {
		b.lists[i].ScrollTo(0, ui.Start)
	}
}

func (a *App) showAgentBoard() {
	if a.board != nil {
		a.backFromBoard()
		return
	}
	b := &agentBoard{window: a.windowChoice}
	if len(a.workspaceChoices) > 0 {
		b.workspaceKey = boardSidebarSelection
	}
	a.startBoard(b)
}

func (a *App) startBoard(b *agentBoard) {
	a.closeBoard()
	if a.newChat != nil {
		a.newChat.cancelWaiting()
	}
	a.assistant = nil
	a.recap = nil
	a.pickOpen = ""
	a.tabs.stopPreview()
	b.expanded = make(map[string]bool)
	a.board = b
	a.invalidate()
}

func (a *App) agentBoardView(c *ui.Context) {
	b := a.board
	if b == nil {
		return
	}
	if a.pickOpen == "" && c.Shortcut(0, ui.KeyEscape) {
		a.backFromBoard()
		return
	}
	b.refresh(a)
	width := a.sessionPanesTotalWidth(c)
	preview := b.preview
	side := preview != nil && width >= 1020
	if side {
		width -= max(372, width*.39)
	}
	ui.Row(c).FillWidth().Grow(1).MinHeight(0).AlignItems(ui.Stretch).Children(func() {
		if preview == nil || side {
			ui.Column(c).Width(width).MinWidth(0).Clip().Background(c.Theme().Surface).Children(func() {
				a.boardToolbar(c, b, width)
				if b.scoped() {
					a.workspaceBoardHeader(c, b, width)
				}
				ui.Divider(c)
				a.boardColumnsView(c, b, width)
			})
		}
		if preview != nil && b.preview == preview && a.board == b {
			if side {
				ui.Box(c).Width(1).Background(c.Theme().Border)
			}
			a.boardPreviewView(c, b, preview)
		}
	})
}

func (a *App) boardToolbar(c *ui.Context, b *agentBoard, width float32) {
	t := c.Theme()
	ui.Column(c).FillWidth().Padding(14, 18).Gap(13).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(9).DragWindow().Children(func() {
			ui.Icon(c, boardMark).Size(20, 20).TextColor(a.colors(c).action)
			ui.Text(c, "看板").Role(ui.RoleHeading).FontSize(18).FontWeight(650)
			scope := a.homeMachineLabel()
			if a.query != "" || len(a.engineChoices)+len(a.statusChoices) > 0 {
				scope += " · 侧栏已筛选"
			}
			if width >= 600 {
				ui.Text(c, scope).FontSize(12).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0).Tooltip(scope)
			}
			ui.Spacer(c)
			key := b.singleMatch()
			if key != "" && width >= 720 {
				ui.Text(c, "Enter 预览").FontSize(11).TextColor(t.TextMuted)
			}
			c.Key("board-search")
			field := ui.SearchField(c, &b.query).Width(min(308, width*.48)).Height(31).FontSize(12).Label("搜索看板").Placeholder("搜索会话、Agent 或状态").AutoFocus()
			if field.Submitted() && key != "" && key == b.shownKey && b.applied == strings.ToLower(strings.TrimSpace(b.query)) {
				a.previewBoardSession(b, *b.byKey[key])
			}
			b.shownKey = key
			if a.headerGlyph(c, xMark, "关闭看板", t.TextMuted, false).Role(ui.RoleButton).Tooltip("返回对话（Esc）").Clicked() {
				a.closeBoard()
			}
		})
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			label := "全部工作空间"
			if b.scoped() {
				label = b.workspaceName
			} else if b.workspaceKey == boardSidebarSelection {
				label = "侧栏选择"
			}
			ws := sidebarControl(c, workspaceMark, label, "筛选工作空间", b.workspaceKey != "", 0).Label("看板工作空间").Width(min(200, width*.41))
			a.pickOpenOn(c, ws, "board-workspace", pickSpec{min: 180, max: 320, search: len(b.workspaces) > 9, placeholder: "搜索工作空间", sections: []pickSection{{options: b.workspaces}}}, func(value string) {
				if value == b.workspaceKey {
					return
				}
				for _, opt := range b.workspaces {
					if opt.value == value {
						a.startBoard(&agentBoard{workspaceKey: value, workspaceName: opt.label, window: b.window, query: b.query})
						a.loadBoardBranch(a.board)
						break
					}
				}
			})
			label = b.window
			if label == "" {
				label = "不限时间"
			} else {
				label = "近 " + label
			}
			timeBtn := sidebarControl(c, activityMark, label, "按最近更新时间筛选", b.window != "", 0).Label("看板时间").Width(122)
			var options []pickOption
			for i, name := range a.windowOptions() {
				value := name
				if i == 0 {
					value = ""
				}
				options = append(options, pickOption{label: name, value: value, checked: value == b.window})
			}
			a.pickOpenOn(c, timeBtn, "board-time", pickSpec{min: 145, max: 192, sections: []pickSection{{title: "最近更新时间", options: options}}}, func(value string) {
				if b.window != value {
					b.window = value
					b.at = time.Time{}
					b.resetLists()
					b.stopPreview()
					a.invalidate()
				}
			})
			ui.Spacer(c)
			if width > 490 {
				total := len(b.rows[0]) + len(b.rows[1]) + len(b.rows[2])
				summary := fmt.Sprintf("%d 个会话", total)
				if b.matches > total {
					summary = fmt.Sprintf("%d 组 · %d 个会话", total, b.matches)
				}
				ui.Text(c, summary).FontSize(12).TextColor(t.TextMuted)
			}
		})
	})
}

func (a *App) boardColumnsView(c *ui.Context, b *agentBoard, width float32) {
	t := c.Theme()
	compact := width < 620
	colors := [boardColumns]ui.Color{t.Warning, a.colors(c).action, t.Success}
	ui.Column(c).FillWidth().Grow(1).MinHeight(0).Background(a.colors(c).sidebar).Padding(13, 14, 0, 14).Gap(10).Children(func() {
		if compact {
			labels := make([]string, boardColumns)
			for i, title := range boardTitles {
				labels[i] = fmt.Sprintf("%s  %d", title, len(b.rows[i]))
			}
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Segmented(c, &b.column, labels...).Grow(1)
				if b.column == boardAttention && len(b.rows[boardAttention]) > 0 {
					a.boardFirst(c, b)
				}
			})
		}
		ui.Row(c).FillWidth().Grow(1).MinHeight(0).Gap(12).AlignItems(ui.Stretch).Children(func() {
			for col, title := range boardTitles {
				if compact && b.column != col {
					continue
				}
				rows := b.rows[col]
				ink := colors[col]
				c.Key(title)
				ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(9).Children(func() {
					if !compact {
						ui.Row(c).Height(26).FillWidth().AlignItems(ui.Center).Gap(7).Padding(0, 3).Children(func() {
							ui.Box(c).Size(8, 8).Radius(4).Background(ink)
							ui.Text(c, title).FontSize(13).FontWeight(600)
							ui.Text(c, fmt.Sprint(len(rows))).FontSize(11.5).FontWeight(600).TextColor(ink).Background(tint(ink, .1)).Padding(2, 6).Radius(6)
							ui.Spacer(c)
							if col == boardAttention && len(rows) > 0 {
								a.boardFirst(c, b)
							}
						})
					}
					if len(rows) == 0 {
						empty := "暂无" + title + "的会话"
						if b.applied != "" {
							empty = "没有匹配的会话"
						} else if a.onlyArchived() {
							empty = "已归档会话不在看板中"
						}
						ui.Text(c, empty).FontSize(12).TextColor(t.TextMuted).Padding(20, 6).AlignSelf(ui.Center)
						return
					}
					list := &b.lists[col]
					list.Key = func(i int) any { return rows[i].Key }
					list.KeepOffset = true
					ui.List(c, list, len(rows), func(i int) { a.boardFamily(c, b, rows[i], 0) }).Grow(1).Basis(0).MinHeight(0).FillWidth()
				})
			}
		})
	})
}

func (a *App) boardFirst(c *ui.Context, b *agentBoard) {
	s := b.branches.lead(b.rows[boardAttention][0])
	c.Key(s.Key)
	if ui.Button(c, "预览首条").FontSize(11).Padding(3, 6).Tooltip(boardTitle(*s)).Clicked() {
		a.previewBoardSession(b, *s)
	}
}

func (a *App) boardFamily(c *ui.Context, b *agentBoard, s *model.Session, depth int) {
	c.Key(s.Key)
	group := b.branches[s.Key]
	ui.Column(c).FillWidth().PaddingStart(float32(min(depth, 3)) * 12).Children(func() {
		a.agentCard(c, b, *s, group, depth)
	})
	if group != nil && b.expanded["board:"+s.Key] {
		for _, child := range group.children {
			a.boardFamily(c, b, child, depth+1)
		}
	}
}

func (a *App) agentCard(c *ui.Context, b *agentBoard, s model.Session, group *sessionBranch, depth int) {
	t := c.Theme()
	ink := a.colors(c).action
	title := boardTitle(s)
	label := "预览会话 · " + title
	if s.IsWorktree {
		label += " · 独立工作树"
	}
	ui.Column(c).FillWidth().Padding(0, 0, 9, 0).Children(func() {
		card := ui.Column(c).FillWidth().Background(t.Surface).Border(1, t.Border).Radius(11)
		if b.preview != nil && b.preview.session.Key == s.Key {
			card.Border(1, ink).Background(tint(ink, .055))
		} else if card.Hovered() {
			card.Border(1, tint(ink, .52)).Shadow(0, 2, 6, 0, ui.RGBA(0, 0, 0, .06))
		}
		card.Children(func() {
			body := ui.Column(c).FillWidth().Padding(12).Gap(10).Role(ui.RoleButton).Label(label).Tooltip("预览 · " + title)
			body.Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
					engineAvatar(c, s.Engine, 16)
					ui.Text(c, engineLabel(s.Engine)).FontSize(12).FontWeight(550).SingleLine().Shrink(1).MinWidth(0)
					if s.IsWorktree {
						ui.Icon(c, branchMark).Size(12, 12).TextColor(t.TextMuted).Label("独立工作树").Tooltip("独立工作树")
					}
					ui.Spacer(c)
					switch boardColumn(s, b.at) {
					case boardAttention:
						color := statusColor(t, s.Status)
						ui.Text(c, agentStateLabel(s)).FontSize(11).FontWeight(600).TextColor(color).Padding(2, 6).Background(tint(color, .10)).Radius(5).SingleLine()
					case boardRunning:
						ui.Spinner(c).Size(11, 11).TextColor(ink)
					case boardDone:
						if showUnread(&s) {
							ui.Text(c, "未读").FontSize(11).TextColor(ink)
						}
					}
				})
				ui.Text(c, title).FontSize(14).FontWeight(600).FillWidth().MaxLines(2)
				if parent := b.byKey[b.parents[s.Key]]; depth == 0 && parent != nil {
					ui.Text(c, "来自 "+tree.AgentLabel(*parent)).FillWidth().SingleLine().FontSize(11.5).TextColor(t.TextMuted)
				}
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(5).Children(func() {
					location := boardLocation(s, b.scoped())
					ui.Icon(c, workspaceMark).Size(12, 12).TextColor(t.TextMuted)
					ui.Text(c, location).FontSize(11.5).TextColor(t.TextMuted).SingleLine().Grow(1).Shrink(1).MinWidth(0).Tooltip(location)
					ui.Text(c, relative(b.branches.updated(&s))).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
				})
			})
			if body.Clicked() {
				a.previewBoardSession(b, s)
			}
			if group != nil {
				ui.Row(c).FillWidth().Padding(0, 12, 12, 12).Wrap().Gap(6).AlignItems(ui.Center).Children(func() {
					key := "board:" + s.Key
					group.toggle(c, key, b.expanded, false)
					if group.waitingButton(c, key) {
						a.previewBoardSession(b, *group.firstWaiting)
					}
					if group.waiting == 0 && boardColumn(*group.lead, b.at) < boardColumn(s, b.at) {
						ui.Text(c, "子会话"+agentStateLabel(*group.lead)).FontSize(11).TextColor(statusColor(t, group.lead.Status)).SingleLine()
					}
				})
			}
		})
	})
}
