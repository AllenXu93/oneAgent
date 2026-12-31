package view

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

// The home list is the sidebar's flat activity timeline.

// homeLocal is the picker's value for this machine; "" is every machine and
// anything else is a remote machine's name.
const homeLocal = "\x00local"

// homeMachineLabel names the picker's current choice.
func (a *App) homeMachineLabel() string {
	switch a.homeMachine {
	case "":
		return "全部机器"
	case homeLocal:
		return "本机"
	}
	return a.homeMachine
}

// homeMachineOptions lists what the picker offers: every machine, this one,
// and each remote machine the fleet reported or the rows mention, with an
// offline mark where the gateway says so.
func (a *App) homeMachineOptions() []pickOption {
	online := map[string]bool{}
	names := []string{}
	for _, m := range a.machines {
		if m.Local {
			continue
		}
		if _, seen := online[m.Name]; !seen {
			names = append(names, m.Name)
		}
		online[m.Name] = m.Online
	}
	for _, s := range a.sessions {
		if s.Remote && s.Machine != "" {
			if _, seen := online[s.Machine]; !seen {
				online[s.Machine] = true
				names = append(names, s.Machine)
			}
		}
	}
	opts := []pickOption{
		{label: "全部机器", value: "", checked: a.homeMachine == ""},
		{label: "本机", value: homeLocal, checked: a.homeMachine == homeLocal},
	}
	for _, name := range names {
		label := name
		if !online[name] {
			label += "（离线）"
		}
		opts = append(opts, pickOption{label: label, value: name, checked: a.homeMachine == name})
	}
	return opts
}

// machinePicker scopes both sidebar views to the same machine.
func (a *App) machinePicker(c *ui.Context) {
	btn := sidebarControl(c, machineMark, a.homeMachineLabel(), "机器 · "+a.homeMachineLabel(),
		a.homeMachine != "" || a.pickOpen == "home-machine", 0).Label("机器").Grow(1).Shrink(1).MinWidth(0)
	spec := pickSpec{sections: []pickSection{{title: "机器", options: a.homeMachineOptions()}}}
	spec.min, spec.max = 140, 260
	a.pickOpenOn(c, btn, "home-machine", spec, func(v string) {
		if a.homeMachine != v {
			a.homeMachine = v
			a.workspaceChoices = nil
			a.homeOlder = false
		}
	})
}

// homeWorkspaceNames lists the filter options: the registry's workspaces for this
// machine, plus the names the shown machine's rows carry, so a remote
// machine's own workspaces filter too.
func (a *App) homeWorkspaceNames() []string {
	seen := map[string]bool{}
	var names []string
	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	if a.homeMachine == "" || a.homeMachine == homeLocal {
		for _, w := range a.workspaces {
			add(w.Name)
		}
	}
	for _, group := range a.workspaceGroups {
		if a.homeMachine == "" {
			add(group.Name)
		} else if a.homeMachine == homeLocal {
			for _, workspace := range a.workspaces {
				if workspace.GroupID == group.ID {
					add(group.Name)
					break
				}
			}
		} else {
			for _, member := range group.Members {
				if member.Machine == a.homeMachine {
					add(group.Name)
					add(member.Name)
				}
			}
		}
	}
	for _, s := range a.sessions {
		if !a.homeMachineMatch(s) {
			continue
		}
		add(s.Workspace)
		add(s.WorkspaceGroup)
	}
	slices.Sort(names)
	return names
}

// homeMachineMatch scopes a row to the picker's machine.
func (a *App) homeMachineMatch(s model.Session) bool {
	switch a.homeMachine {
	case "":
		return true
	case homeLocal:
		return !s.Remote
	}
	return s.Remote && s.Machine == a.homeMachine
}

// homeWorkspaceMatch scopes a row to the chosen workspace filter.
func (a *App) homeWorkspaceMatch(s model.Session) bool {
	if len(a.workspaceChoices) == 0 {
		return true
	}
	if s.WorkspaceOverride == "none" {
		return false
	}
	if slices.Contains(a.workspaceChoices, s.Workspace) || slices.Contains(a.workspaceChoices, s.WorkspaceGroup) {
		return true
	}
	// A registered workspace claims rows by ID even where a row's display
	// name differs from the registry's.
	for _, w := range a.workspaces {
		if slices.Contains(a.workspaceChoices, w.Name) && !s.Remote && w.ID != "" && s.WorkspaceID == w.ID {
			return true
		}
	}
	for _, group := range a.workspaceGroups {
		if slices.Contains(a.workspaceChoices, group.Name) && group.ID != "" && s.WorkspaceGroupID == group.ID {
			return true
		}
		for _, member := range group.Members {
			if member.Key != "" && member.Key == s.WorkspaceID && member.Machine == s.Machine &&
				(slices.Contains(a.workspaceChoices, group.Name) || slices.Contains(a.workspaceChoices, member.Name)) {
				return true
			}
		}
		if !s.Remote && slices.Contains(a.workspaceChoices, group.Name) {
			for _, w := range a.workspaces {
				if w.GroupID == group.ID && w.ID != "" && w.ID == s.WorkspaceID {
					return true
				}
			}
		}
	}
	return false
}

// homeSessions uses the same filters as the tree and orders rows by last activity.
func (a *App) homeSessions() []model.Session {
	out, _ := a.filterSidebar(false)
	return out
}

// homeGroup is one headed run of rows in the home list.
type homeGroup struct {
	label    string
	sessions []*model.Session
}

// attentionFor limits recent stops in the attention filter. A question
// still needs its answer regardless of age.
const attentionFor = 48 * time.Hour

// wantsAttention marks stopped-short turns the user can still move forward.
func wantsAttention(s model.Session, now time.Time) bool {
	if s.Status == "" || quietStatus(s.Status, s.IncompleteReason, s.Updated, now) {
		return false
	}
	return s.Status == "waiting" || s.IncompleteReason == "input_required" || now.Sub(s.Updated) <= attentionFor
}

// homeGroups partitions the timeline by date and folds rows older than a month.
func homeGroups(sessions []*model.Session, now time.Time, branches sessionBranches) (groups []homeGroup, older []*model.Session) {
	y, m, d := now.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	yesterday := today.AddDate(0, 0, -1)
	day := 24 * time.Hour
	buckets := []homeGroup{{label: "今天"}, {label: "昨天"}, {label: "过去 7 天"}, {label: "过去 30 天"}}
	for _, s := range sessions {
		at := branches.updated(s)
		switch age := now.Sub(at); {
		case !at.Before(today):
			buckets[0].sessions = append(buckets[0].sessions, s)
		case !at.Before(yesterday):
			buckets[1].sessions = append(buckets[1].sessions, s)
		case age <= 7*day:
			buckets[2].sessions = append(buckets[2].sessions, s)
		case age <= 30*day:
			buckets[3].sessions = append(buckets[3].sessions, s)
		default:
			older = append(older, s)
		}
	}
	for _, b := range buckets {
		if len(b.sessions) > 0 {
			groups = append(groups, b)
		}
	}
	return groups, older
}

// The first and last sections can be folded without rebuilding the timeline.
type homeTimeline struct {
	rows     []homeItem
	older    int
	followed int
	metas    map[string]homeRowMeta
	branches sessionBranches
	parents  map[string]string
}

type homeItem struct {
	key     string
	header  string
	session *model.Session
}

func (a *App) buildHomeTimeline(sessions []model.Session) homeTimeline {
	timeline := homeTimeline{metas: a.homeRowMetas(sessions)}
	parents := tree.ParentKeys(sessions)
	rows := make([]*model.Session, len(sessions))
	for i := range sessions {
		s := &sessions[i]
		rows[i] = s
		if s.Followed && !s.Archived {
			delete(parents, s.Key)
		}
	}
	now := time.Now()
	all, branches := groupSessions(rows, parents, now)
	timeline.branches, timeline.parents = branches, parents
	var followed []*model.Session
	roots := all[:0]
	for _, s := range all {
		if s.Followed && !s.Archived {
			followed = append(followed, s)
		} else {
			roots = append(roots, s)
		}
	}
	groups, older := homeGroups(roots, now, branches)
	timeline.rows = make([]homeItem, 0, len(roots)+len(followed)+len(groups)+2)
	add := func(header string, group []*model.Session) {
		timeline.rows = append(timeline.rows, homeItem{key: "header:" + header, header: header})
		for _, s := range group {
			timeline.rows = append(timeline.rows, homeItem{key: "session:" + s.Key, session: s})
		}
	}
	if len(followed) > 0 {
		timeline.followed = len(followed)
		add("已关注", followed)
	}
	for _, g := range groups {
		add(g.label, g.sessions)
	}
	if len(older) > 0 {
		add("", older)
		timeline.older = len(older)
	}
	return timeline
}

func (a *App) homeView(c *ui.Context, timeline homeTimeline) {
	rows := timeline.rows
	if len(rows) == 0 {
		a.homeEmpty(c)
		return
	}
	if !a.homeOlder {
		rows = rows[:len(rows)-timeline.older]
	}
	// Keep the top of the activity feed at the top as fresh updates reorder it.
	c.Key("activity-list")
	a.homeList.KeepOffset = true
	hidden := 0
	if a.homeFollowedCollapsed {
		hidden = timeline.followed
	}
	at := func(i int) homeItem {
		if i > 0 {
			i += hidden
		}
		return rows[i]
	}
	a.homeList.Key = func(i int) any { return at(i).key }
	ui.List(c, &a.homeList, len(rows)-hidden, func(i int) {
		item := at(i)
		switch {
		case i == 0 && timeline.followed > 0:
			a.followedHeader(c, timeline.followed, hidden == 0)
		case item.session != nil:
			ui.Column(c).FillWidth().Children(func() { a.homeFamily(c, item.session, timeline, 0) })
		case item.header != "":
			a.homeHeader(c, item.header)
		default:
			a.olderToggle(c, timeline.older)
		}
	}).TrackScroll(a.sidebarScroll()).Grow(1).FillWidth().Padding(0, 11)
}

func (a *App) followedHeader(c *ui.Context, count int, open bool) {
	t := c.Theme()
	ink := a.colors(c).action
	row := ui.ButtonBase(c).FillWidth().Height(27).Padding(0, 8).AlignItems(ui.Center).Gap(5).Radius(6).
		Label(fmt.Sprintf("已关注 %d", count)).Expanded(open).Tooltip("已关注的会话不受活跃时间限制")
	if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Icon(c, starMark).Size(13, 13).TextColor(ink)
		ui.Text(c, "已关注").FontSize(12).FontWeight(600)
		ui.Text(c, strconv.Itoa(count)).FontSize(11).TextColor(t.TextMuted)
		ui.Spacer(c)
		mark := chevronRightMark
		if open {
			mark = chevronDownMark
		}
		ui.Icon(c, mark).Size(12, 12).TextColor(t.TextMuted)
	})
	if row.Clicked() {
		a.homeFollowedCollapsed = open
		a.invalidate()
	}
}

func (a *App) olderToggle(c *ui.Context, count int) {
	t := c.Theme()
	r := ui.Row(c).FillWidth().Clip().Gap(7).AlignItems(ui.Center).
		Padding(7, 8).Radius(8).Tooltip("超过 30 天没有更新的会话")
	if r.Hovered() {
		r.Background(tint(t.Text, 0.035))
	}
	r.Children(func() {
		ui.Icon(c, archiveMark).Size(13, 13).TextColor(t.TextMuted)
		label := "更早的会话"
		if a.homeOlder {
			label = "收起更早的会话"
		}
		ui.Text(c, label).FontSize(12.5).TextColor(t.TextMuted).SingleLine().Grow(1)
		ui.Text(c, fmt.Sprintf("%d", count)).FontSize(10.5).TextColor(t.TextMuted).SingleLine()
	})
	if r.Clicked() {
		a.homeOlder = !a.homeOlder
	}
}

func (a *App) homeFamily(c *ui.Context, s *model.Session, timeline homeTimeline, depth int) {
	group := timeline.branches[s.Key]
	a.homeRow(c, s, timeline.metas[s.Key], depth, group)
	if group != nil && a.expanded["session:"+s.Key] {
		for _, child := range group.children {
			a.homeFamily(c, child, timeline, depth+1)
		}
	}
}

// Reveal the full path to a nested session without opening unrelated groups.
func (a *App) revealHomeSession(key string) {
	parents := a.treeCache.timeline.parents
	for parent := parents[key]; parent != ""; parent = parents[parent] {
		if a.expanded == nil {
			a.expanded = map[string]bool{}
		}
		a.expanded["session:"+parent] = true
	}
}

// homeRow shows the
// conversation itself, and where it lives. The entire row — title, location
// line and the blank space beside them — opens the conversation and keeps
// the active list as it is. Locating a conversation in the workspace tree is
// an explicit action in the session menu and the session header, never an
// implicit click on the second line.
func (a *App) homeRow(c *ui.Context, s *model.Session, meta homeRowMeta, depth int, group *sessionBranch) {
	t := c.Theme()
	c.Key(s.Key)
	selected := a.sessionRowSelected(s)
	r := ui.Row(c).FillWidth().Clip().Gap(7).AlignItems(ui.Start).
		Padding(4, 8).PaddingStart(8 + float32(min(depth, 3))*12).MinHeight(47).Radius(8).
		Role(ui.RoleListItem).Label(tree.AgentLabel(*s))
	a.styleSessionRow(r, t, selected)
	r.Children(func() {
		if selected {
			ui.Box(c).Absolute().Left(1).Top(6).Bottom(6).Width(3).Radius(2).
				Background(a.colors(c).action).IgnoreInput(true)
		}
		ui.Row(c).Size(27, 27).Margin(3, 1, 0, 0).Center().Radius(8).Background(t.Surface).Border(1, t.Border).Children(func() {
			engineAvatar(c, s.Engine, 18)
		})
		ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
			ui.Row(c).FillWidth().MinHeight(18).Gap(4).AlignItems(ui.Center).Children(func() {
				title := ui.Text(c, tree.AgentLabel(*s)).FontSize(13).SingleLine().
					Grow(1).Shrink(1).MinWidth(0).Tooltip(a.sessionTip(s))
				if showUnread(s) || selected {
					title.FontWeight(600)
				}
				if s.Followed {
					ui.Icon(c, starMark).Size(11, 11).TextColor(a.colors(c).action).Tooltip("已关注")
				}
				if s.Pinned {
					ui.Icon(c, pinMark).Size(10, 10).TextColor(t.TextMuted)
				}
				a.sessionStateMark(c, s)
			})
			// Keep family controls on the location line. The title and both
			// row heights stay fixed as children start, wait, or finish.
			line := ui.Row(c).FillWidth().Height(20).MinWidth(0).Gap(6).AlignItems(ui.Center).
				Tooltip(meta.tip)
			line.Children(func() {
				ui.Text(c, meta.label).FontSize(11.5).TextColor(t.TextMuted).
					SingleLine().Grow(1).Shrink(1).MinWidth(0).Tooltip(meta.tip)
				if group != nil {
					if a.expanded == nil {
						a.expanded = map[string]bool{}
					}
					key := "session:" + s.Key
					group.toggle(c, key, a.expanded, true)
					if group.waitingButton(c, key) {
						a.revealHomeSession(group.firstWaiting.Key)
						a.openSession(group.firstWaiting.Key)
					}
				}
				ui.Row(c).Width(54).Height(20).Shrink(0).Justify(ui.End).AlignItems(ui.Center).Gap(2).Children(func() {
					// Keep the menu anchor alive while the pointer moves into the menu.
					menuOpen := a.homeMenuState(s.Key)
					if r.Hovered() || *menuOpen {
						if canOpenSameDirChat(*s) {
							action := ui.Row(c).Size(20, 20).Shrink(0).Radius(5).
								Justify(ui.Center).AlignItems(ui.Center).
								Role(ui.RoleButton).Label("在同目录新建对话").
								Tooltip("在同目录新建对话").
								OnClick(func() { a.openSameDirChat(*s) })
							if action.Hovered() {
								action.Background(t.SurfaceHover)
							}
							action.Children(func() {
								ui.Icon(c, plusMark).Size(12, 12).TextColor(t.TextMuted)
							})
						}
						more := ui.Row(c).Size(20, 20).Shrink(0).Radius(5).
							Justify(ui.Center).AlignItems(ui.Center).
							Tooltip("更多操作").
							PopoverMenuButton(func(m *ui.Menu) { a.sessionMenu(m, s) },
								ui.PopoverMenuButtonOptions{Open: menuOpen})
						if more.Hovered() {
							more.Background(t.SurfaceHover)
						}
						more.Children(func() {
							ui.Icon(c, moreMark).Size(13, 13).TextColor(t.TextMuted)
						})
					} else {
						at := s.Updated
						if group != nil {
							at = group.latest
						}
						ui.Text(c, relative(at)).FontSize(11).TextColor(t.TextMuted).SingleLine().Shrink(0)
					}
				})
			})
		})
	})
	if r.Clicked() {
		a.openSession(s.Key)
	}
	r.ContextMenu(func(m *ui.Menu) { a.sessionMenu(m, s) })
}

// homeMenuState is the persistent open state of one active-list row's
// menu. A menu button writes it through PopoverMenuButtonOptions; the row
// reads it next frame to keep its anchor built while the pointer is in the
// menu rather than over the row.
func (a *App) homeMenuState(key string) *bool {
	if a.homeMenus == nil {
		a.homeMenus = map[string]*bool{}
	}
	open := a.homeMenus[key]
	if open == nil {
		open = new(bool)
		a.homeMenus[key] = open
	}
	return open
}

// homeHeader is the small muted label above a run of rows.
func (a *App) homeHeader(c *ui.Context, label string) {
	ui.Text(c, label).FontSize(10.5).TextColor(c.Theme().TextMuted).Padding(6, 8, 2, 8)
}

// homeEmpty says why the list is empty, naming the filter that emptied it.
func (a *App) homeEmpty(c *ui.Context) {
	message := "还没有会话"
	switch {
	case len(a.statusChoices) > 0:
		message = "当前筛选下没有匹配的会话"
	case strings.TrimSpace(a.query) != "":
		message = "没有匹配的 session"
	case a.homeMachine != "" && a.homeMachine != homeLocal:
		message = a.homeMachine + " 上没有匹配的 session"
	case len(a.workspaceChoices) > 0:
		message = "这个工作空间还没有会话"
	case a.homeMachine == homeLocal:
		message = "本机没有匹配的 session"
	}
	a.emptySessionList(c, message)
}

func (a *App) emptySessionList(c *ui.Context, message string) {
	filters := len(a.workspaceChoices)+len(a.engineChoices)+len(a.statusChoices) > 0 || a.windowChoice != "" || a.homeMachine != ""
	if filters && strings.TrimSpace(a.query) != "" {
		message = "当前筛选下没有匹配的会话"
	}
	ui.Column(c).FillWidth().Padding(10).Gap(8).Children(func() {
		ui.Text(c, message).FontSize(12).TextColor(c.Theme().TextMuted)
		if filters && ui.Button(c, "清除筛选").FontSize(12).AlignSelf(ui.Start).Tooltip("显示全部机器，保留搜索关键词").Clicked() {
			a.workspaceChoices, a.engineChoices, a.statusChoices = nil, nil, nil
			a.homeMachine, a.windowChoice = "", ""
			a.homeOlder = false
			a.invalidate()
		}
	})
}
