package view

import (
	"fmt"
	"slices"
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
	btn := sidebarControl(c, machineMark, "机器", "机器 · "+a.homeMachineLabel(),
		a.homeMachine != "" || a.pickOpen == "home-machine", 0)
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
	out := a.filteredSessions()
	slices.SortStableFunc(out, model.CompareSessionActivity)
	return out
}

// homeGroup is one headed run of rows in the home list.
type homeGroup struct {
	label    string
	sessions []model.Session
}

// attentionFor limits recent stops in the attention filter. A question
// still needs its answer regardless of age.
const attentionFor = 48 * time.Hour

// wantsAttention marks stopped-short turns the user can still move forward.
func wantsAttention(s model.Session, now time.Time) bool {
	if s.Status == "" || quietStatus(s.Status, s.IncompleteReason, s.Updated, now) {
		return false
	}
	return s.IncompleteReason == "input_required" || now.Sub(s.Updated) <= attentionFor
}

// homeGroups partitions the timeline by date and folds rows older than a month.
func homeGroups(sessions []model.Session, now time.Time) (groups []homeGroup, older []model.Session) {
	y, m, d := now.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	yesterday := today.AddDate(0, 0, -1)
	day := 24 * time.Hour
	buckets := []homeGroup{{label: "今天"}, {label: "昨天"}, {label: "过去 7 天"}, {label: "过去 30 天"}}
	for _, s := range sessions {
		switch age := now.Sub(s.Updated); {
		case !s.Updated.Before(today):
			buckets[0].sessions = append(buckets[0].sessions, s)
		case !s.Updated.Before(yesterday):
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

// homeView renders the flat grouped list. Rows older than a month fold
// under one 「更早的会话」 row, as the reference client's Past chats does:
// the list ends somewhere visible instead of scrolling forever.
func (a *App) homeView(c *ui.Context, sessions []model.Session) {
	t := c.Theme()
	// Keep an orphan visible if its parent was filtered out. Only BTW
	// branches fold here, leaving ordinary forks and agents in the timeline.
	parents := tree.ParentKeys(sessions)
	children := make(map[string][]model.Session)
	var roots []model.Session
	for _, s := range sessions {
		if parent := parents[s.Key]; s.BTW && parent != "" {
			children[parent] = append(children[parent], s)
		} else {
			roots = append(roots, s)
		}
	}
	groups, older := homeGroups(roots, time.Now())
	if len(groups) == 0 && len(older) == 0 {
		a.homeEmpty(c)
		return
	}
	// Resolve every row's workspace and directory once, before drawing.
	// Labelling each row as it draws would rescan the registry per row.
	metas := a.homeRowMetas(sessions)
	for _, g := range groups {
		c.Key("home#" + g.label)
		a.homeHeader(c, g.label)
		for _, s := range g.sessions {
			a.homeFamily(c, s, metas, children, 0)
		}
	}
	if len(older) > 0 {
		c.Key("home#older")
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
			ui.Text(c, fmt.Sprintf("%d", len(older))).FontSize(10.5).TextColor(t.TextMuted).SingleLine()
		})
		if r.Clicked() {
			a.homeOlder = !a.homeOlder
		}
		if a.homeOlder {
			for _, s := range older {
				c.Key("home#old#" + s.Key)
				a.homeFamily(c, s, metas, children, 0)
			}
		}
	}
}

func (a *App) homeFamily(c *ui.Context, s model.Session, metas map[string]homeRowMeta, children map[string][]model.Session, depth int) {
	key := "session:" + s.Key
	a.homeRow(c, &s, metas[s.Key], depth, len(children[s.Key]))
	if a.expanded[key] {
		for _, child := range children[s.Key] {
			a.homeFamily(c, child, metas, children, depth+1)
		}
	}
}

// homeRow is one session in the active list. It carries two lines: the
// conversation itself, and where it lives. The entire row — title, location
// line and the blank space beside them — opens the conversation and keeps
// the active list as it is. Locating a conversation in the workspace tree is
// an explicit action in the session menu and the session header, never an
// implicit click on the second line.
func (a *App) homeRow(c *ui.Context, s *model.Session, meta homeRowMeta, depth, btw int) {
	t := c.Theme()
	c.Key(s.Key)
	selected := a.sessionRowSelected(s)
	r := ui.Row(c).FillWidth().Clip().Gap(7).AlignItems(ui.Start).
		Padding(4, 8).PaddingStart(8 + float32(min(depth, 3))*12).MinHeight(43).Radius(8).
		Role(ui.RoleListItem).Label(tree.AgentLabel(*s))
	a.styleSessionRow(r, t, selected)
	r.Children(func() {
		if selected && a.theme == paperPalette {
			ui.Box(c).Absolute().Left(1).Top(6).Bottom(6).Width(3).Radius(2).
				Background(paperLight.fileInk).IgnoreInput(true)
		}
		ui.Row(c).Height(18).AlignItems(ui.Center).Children(func() {
			engineAvatar(c, s.Engine, 14)
		})
		ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
			ui.Row(c).FillWidth().Gap(5).AlignItems(ui.Center).Children(func() {
				title := ui.Text(c, tree.AgentLabel(*s)).FontSize(12.5).SingleLine().
					Grow(1).Shrink(1).MinWidth(0).Tooltip(a.sessionTip(s))
				if selected {
					title.FontWeight(600)
				}
				if btw > 0 {
					key := "session:" + s.Key
					mark := chevronRightMark
					if a.expanded[key] {
						mark = chevronDownMark
					}
					fold := ui.ButtonBase(c).Label("展开或收起 BTW · "+s.Key).Gap(3).AlignItems(ui.Center).Padding(2, 4).Radius(5).Background(tint(t.TextMuted, .08))
					fold.Children(func() {
						ui.Icon(c, mark).Size(9, 9).TextColor(t.TextMuted)
						ui.Text(c, fmt.Sprintf("BTW %d", btw)).FontSize(10.5).TextColor(t.TextMuted)
					})
					if fold.Clicked() {
						if a.expanded == nil {
							a.expanded = map[string]bool{}
						}
						a.expanded[key] = !a.expanded[key]
					}
				}
				running := runningStatus(s.Status)
				if running && !s.Unread {
					title.TextColor(t.TextMuted)
				}
				if s.Unread {
					title.FontWeight(600)
				}
				if s.Followed {
					ui.Icon(c, starMark).Size(10, 10).TextColor(t.Accent)
				}
				if s.Pinned {
					ui.Icon(c, pinMark).Size(10, 10).TextColor(t.TextMuted)
				}
				a.sessionStateMark(c, s)
				// The right slot keeps its width whether it shows the time
				// or the hover actions, so a row never rewraps under the
				// pointer. While a menu is open its anchor stays built, so
				// moving the pointer into the menu does not remove it.
				menuOpen := a.homeMenuState(s.Key)
				ui.Row(c).Width(54).Height(20).Shrink(0).Justify(ui.End).AlignItems(ui.Center).
					Gap(2).Children(func() {
					if !r.Hovered() && !*menuOpen {
						when := t.TextMuted
						if s.Unread {
							when = t.Text
						}
						ui.Text(c, relative(s.Updated)).FontSize(10.5).TextColor(when).SingleLine()
						return
					}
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
				})
			})
			// The location line only names where the conversation lives and
			// explains it on hover; it has no click action of its own, so a
			// click anywhere on the row opens the conversation.
			line := ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).
				Tooltip(meta.tip)
			line.Children(func() {
				ui.Text(c, meta.label).FontSize(10.5).TextColor(t.TextMuted).
					SingleLine().Grow(1).Shrink(1).MinWidth(0).Tooltip(meta.tip)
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
	message := "还没有收集到 session"
	switch {
	case strings.TrimSpace(a.query) != "":
		message = "没有匹配的 session"
	case a.homeMachine != "" && a.homeMachine != homeLocal:
		message = a.homeMachine + " 上没有匹配的 session"
	case len(a.workspaceChoices) > 0:
		message = "这个工作空间还没有会话"
	case a.homeMachine == homeLocal:
		message = "本机没有匹配的 session"
	}
	ui.Text(c, message).FontSize(12).TextColor(c.Theme().TextMuted).Padding(10)
}
