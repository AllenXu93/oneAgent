package view

import (
	"fmt"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/egoist/mygo/ui"
)

// The home list is the sidebar's default face, after the reference client:
// a machine picker on top, workspace chips under it, and one flat list of
// sessions grouped by what they want — attention first, then work in
// flight, then days — instead of a tree the eye has to walk.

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

// machinePicker is the sidebar's top row in the home view: which machine's
// conversations the list below belongs to.
func (a *App) machinePicker(c *ui.Context) {
	t := c.Theme()
	btn := ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(5, 8).Radius(7).
		Tooltip("选择要显示的机器")
	if btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		ui.Icon(c, machineMark).Size(13, 13).TextColor(t.TextMuted)
		ui.Text(c, a.homeMachineLabel()).FontSize(12.5).FontWeight(600).TextColor(t.Text).SingleLine()
		ui.Icon(c, chevronDownMark).Size(7, 7).TextColor(t.TextMuted)
	})
	spec := pickSpec{sections: []pickSection{{title: "机器", options: a.homeMachineOptions()}}}
	spec.min, spec.max = 140, 260
	a.pickOpenOn(c, btn, "home-machine", spec, func(v string) {
		if a.homeMachine != v {
			a.homeMachine = v
			a.homeWorkspace = ""
			a.homeOlder = false
		}
	})
}

// homeWorkspaceNames lists the chips: the registry's workspaces for this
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
	for _, s := range a.sessions {
		if !a.homeMachineMatch(s) {
			continue
		}
		add(s.Workspace)
	}
	return names
}

// workspaceChips is the row of filters under the machine picker: 全部 plus
// one chip per workspace, the chosen one raised as a small card.
func (a *App) workspaceChips(c *ui.Context) {
	names := a.homeWorkspaceNames()
	if len(names) == 0 {
		return
	}
	t := c.Theme()
	ui.Column(c).FillWidth().Padding(2, 10, 4, 10).Gap(4).Children(func() {
		ui.Text(c, "工作空间").FontSize(10.5).TextColor(t.TextMuted).Padding(0, 2)
		ui.Row(c).FillWidth().Wrap().Gap(4).Children(func() {
			chip := func(label, value string) {
				el := ui.Text(c, label).FontSize(11.5).Padding(3, 8).Radius(7).SingleLine()
				if a.homeWorkspace == value {
					el.FontWeight(600).TextColor(t.Text).Background(t.Surface).
						Border(1, tint(t.Text, 0.08))
				} else {
					el.TextColor(t.TextMuted)
					if el.Hovered() {
						el.TextColor(t.Text).Background(t.SurfaceHover)
					}
				}
				if el.Clicked() {
					a.homeWorkspace = value
					a.homeOlder = false
				}
			}
			chip("全部", "")
			for _, name := range names {
				chip(name, name)
			}
		})
	})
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

// homeWorkspaceMatch scopes a row to the chosen workspace chip.
func (a *App) homeWorkspaceMatch(s model.Session) bool {
	if a.homeWorkspace == "" {
		return true
	}
	if s.Workspace == a.homeWorkspace {
		return true
	}
	// A registered workspace claims rows by ID even where a row's display
	// name differs from the registry's.
	for _, w := range a.workspaces {
		if w.Name == a.homeWorkspace && w.ID != "" && s.WorkspaceID == w.ID {
			return true
		}
	}
	return false
}

// homeSessions filters the list for the home view: machine, workspace chip,
// the shared search and engine filters, and the archived switch. Unlike the
// old activity window there is no time cutoff — age is the grouping, and
// the older-than-a-month rows fold under their own row instead of vanishing.
func (a *App) homeSessions() []model.Session {
	q := strings.ToLower(strings.TrimSpace(a.query))
	engine := strings.ToLower(strings.TrimSpace(a.engineChoice))
	out := make([]model.Session, 0, len(a.sessions))
	for _, s := range a.sessions {
		if s.Archived && !a.showArchived {
			continue
		}
		if !a.homeMachineMatch(s) || !a.homeWorkspaceMatch(s) {
			continue
		}
		if engine != "" && engine != "全部引擎" && strings.ToLower(s.Engine) != engine {
			continue
		}
		if a.activeOnly && !s.Active {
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

// homeGroup is one headed run of rows in the home list.
type homeGroup struct {
	label    string
	sessions []model.Session
}

// attentionFor bounds how long a stopped-short turn keeps its place at the
// top of the home list. A question waits for its answer however old it is;
// a failure from last week is history, and would otherwise pin the group
// open forever.
const attentionFor = 48 * time.Hour

// wantsAttention says a row belongs to the home list's first group: its
// turn stopped short and the user is still the one who can move it. Unread
// stays in its day group (bold, with the green dot) and in the bottom
// panel; this group is only for rows that wait on the user now.
func wantsAttention(s model.Session, now time.Time) bool {
	if s.Status == "" || quietStatus(s.Status, s.IncompleteReason, s.Updated, now) {
		return false
	}
	return s.IncompleteReason == "input_required" || now.Sub(s.Updated) <= attentionFor
}

// homeGroups partitions the filtered rows the way the reference client
// does: what wants the user first, then work in flight, then settled days.
// Rows older than a month return separately, for the folded 「更早」 row.
func homeGroups(sessions []model.Session, now time.Time) (groups []homeGroup, older []model.Session) {
	y, m, d := now.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	day := 24 * time.Hour
	attention := homeGroup{label: "待处理"}
	running := homeGroup{label: "运行中"}
	buckets := []homeGroup{{label: "今天"}, {label: "昨天"}, {label: "过去 7 天"}, {label: "过去 30 天"}}
	for _, s := range sessions {
		switch {
		case runningStatus(s.Status):
			running.sessions = append(running.sessions, s)
		case wantsAttention(s, now):
			attention.sessions = append(attention.sessions, s)
		default:
			switch age := now.Sub(s.Updated); {
			case s.Updated.After(today):
				buckets[0].sessions = append(buckets[0].sessions, s)
			case s.Updated.After(today.Add(-day)):
				buckets[1].sessions = append(buckets[1].sessions, s)
			case age <= 7*day:
				buckets[2].sessions = append(buckets[2].sessions, s)
			case age <= 30*day:
				buckets[3].sessions = append(buckets[3].sessions, s)
			default:
				older = append(older, s)
			}
		}
	}
	if len(attention.sessions) > 0 {
		groups = append(groups, attention)
	}
	if len(running.sessions) > 0 {
		groups = append(groups, running)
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
	case a.homeWorkspace != "":
		message = "这个工作空间还没有会话"
	case a.homeMachine == homeLocal:
		message = "本机没有匹配的 session"
	}
	ui.Text(c, message).FontSize(12).TextColor(c.Theme().TextMuted).Padding(10)
}

