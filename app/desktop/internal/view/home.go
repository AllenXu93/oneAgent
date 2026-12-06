package view

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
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
	slices.SortStableFunc(out, func(a, b model.Session) int {
		return b.Updated.Compare(a.Updated)
	})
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
	groups, older := homeGroups(sessions, time.Now())
	if len(groups) == 0 && len(older) == 0 {
		a.homeEmpty(c)
		return
	}
	for _, g := range groups {
		c.Key("home#" + g.label)
		a.homeHeader(c, g.label)
		for _, s := range g.sessions {
			a.homeRow(c, &s)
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
				a.homeRow(c, &s)
			}
		}
	}
}

// homeRow is one session in the home list, shared by both arrangements.
func (a *App) homeRow(c *ui.Context, s *model.Session) {
	t := c.Theme()
	c.Key(s.Key)
	r := ui.Row(c).FillWidth().Clip().Gap(7).AlignItems(ui.Center).
		Padding(7, 8).Radius(8)
	selected := a.sessionRowSelected(s)
	a.styleSessionRow(r, t, selected)
	r.Children(func() {
		a.sessionRowBody(c, s, selected, 0, false)
	})
	if r.Clicked() {
		a.openSession(s.Key)
	}
	r.ContextMenu(func(m *ui.Menu) { a.sessionMenu(m, s) })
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
