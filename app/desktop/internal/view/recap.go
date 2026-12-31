package view

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// The review page reads one page of sessions at a time: the sessions are
// already in the app's list, and each one's folded turns are read only when
// the timeline reaches it. Scrolling to the top asks for the page above, so
// the line keeps going back as far as the stores do.
const (
	recapPage     = 12
	recapWorkers  = 4
	recapLoadRows = 2
)

var recapMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<g fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
<path d="M3.5 12a8.5 8.5 0 1 0 2.6-6.1"/>
<path d="M3.2 4.2v4.2h4.2"/>
<path d="M12 7.5V12l3 1.8"/>
</g></svg>`))

var calendarMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<g fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
<rect x="3.5" y="5" width="17" height="15.5" rx="2.5"/>
<path d="M3.5 9.5h17"/>
<path d="M8 3v4M16 3v4"/>
</g></svg>`))

// recapState is the session review page: the sessions to walk newest first,
// the turns read so far, and where the reader is.
type recapState struct {
	list ui.ListState

	sessions  []model.Session
	next      int
	earlier   []recapPageRead
	cursor    time.Time
	loading   bool
	exhausted bool
	err       string
	gen       int
	frames    int

	// entries is oldest first, so the line reads top to bottom and the
	// newest is at the end the reader opens on.
	entries   []*recapEntry
	byKey     map[string]*recapEntry
	enter     *recapEntry
	returnKey string

	expanded    map[string]bool
	full        map[string]*model.Turn
	loadingTurn map[string]bool
	turnErr     map[string]string

	// filters narrow the line. Workspace and directory are the two levels a
	// session is found by, and together with the engine they drop sessions
	// before their turns are read; the model one drops turns as they are
	// read, since a session can switch models between turns. dirs follows the
	// workspace choice.
	workspace, dir, engine, model string
	workspaces, dirs              []string
	engines, models               []string

	// jumpPreset highlights the quick jump last taken: "today", "yesterday"
	// or "custom". customOpen shows the date and time fields, calOpen the
	// calendar under the date, which browses calMonth.
	jumpPreset  string
	customOpen  bool
	calOpen     bool
	calMonth    time.Time
	jumpDate    time.Time
	jumpTime    time.Time
	jumpTarget  time.Time
	jumpPending bool
}

type recapPageRead struct {
	session model.Session
	before  int64
	through time.Time
}

// recapEntry is one user message on the timeline: the prompt, the reply the
// summary kept, its price, and the session it belongs to.
type recapEntry struct {
	key      string
	session  model.Session
	turnKey  string
	turnID   string
	user     string
	reply    string
	notices  []string
	model    string
	started  time.Time
	status   string
	cost     model.CostSummary
	tools    int
	thinking int
}

// recapRow is one row of the list: a day header or an entry. A header carries
// how many entries its day holds, so a long review is legible before it is
// read.
type recapRow struct {
	key    string
	header string
	count  int
	entry  *recapEntry
}

// recapMaxWidth keeps the line a readable column on a wide window: the rail
// stays near the eye instead of drifting to the pane's edge.
const recapMaxWidth = 860

// The filters' first choice: it shows in the control and matches everything.
const (
	recapAllWorkspaces = "全部工作空间"
	recapAllDirs       = "全部目录"
	recapAllEngines    = "全部 Agent"
	recapAllModels     = "全部模型"
	recapNoWorkspace   = "未归属工作空间"
	recapNoDir         = "未知目录"
)

// openRecap shows the review page and reads its first page of sessions.
func (a *App) openRecap() {
	a.closeBoard()
	a.settings = nil
	a.leaveNewChat()
	a.pickOpen = ""
	a.stopConversationFeed()
	a.completions.target = source.TurnCompletion{}
	// Resume the same snapshot by session + turn identity. Indices can
	// change when an earlier page finishes while the conversation is open.
	if a.canReturnToRecap() {
		st := a.recapReturn
		a.assistant, a.recap, a.recapReturn = nil, st, nil
		st.list.FollowEnd = false
		for i, row := range recapRows(st.entries, time.Now()) {
			if row.key == st.returnKey {
				st.list.ScrollTo(i, ui.Start)
				break
			}
		}
		st.returnKey = ""
		a.invalidate()
		return
	}
	a.recapReturn = nil
	st := &recapState{
		list:        ui.ListState{FollowEnd: true},
		byKey:       map[string]*recapEntry{},
		expanded:    map[string]bool{},
		full:        map[string]*model.Turn{},
		loadingTurn: map[string]bool{},
		turnErr:     map[string]string{},
		workspace:   recapAllWorkspaces,
		dir:         recapAllDirs,
		engine:      recapAllEngines,
		model:       recapAllModels,
		jumpDate:    time.Now(),
		jumpTime:    time.Now(),
		gen:         1,
	}
	a.assistant = nil
	a.recap = st
	a.recapSetOptions()
	st.sessions = a.recapCandidates()
	a.loadRecapPage()
	if a.win != nil {
		a.win.Invalidate()
	}
}

// recapSetOptions fills the workspace, agent and model choices from the list
// the page was opened on, so a filter never offers something the line cannot
// show. The directory choices follow the workspace choice.
func (a *App) recapSetOptions() {
	st := a.recap
	if st == nil {
		return
	}
	workspaces := map[string]bool{}
	engines := map[string]bool{}
	models := map[string]bool{}
	for _, s := range a.sessions {
		if s.Archived {
			continue
		}
		workspaces[recapWorkspace(s)] = true
		if s.Engine != "" {
			engines[engineLabel(s.Engine)] = true
		}
		if s.Model != "" {
			models[s.Model] = true
		}
	}
	st.workspaces = append([]string{recapAllWorkspaces}, sortedKeys(workspaces)...)
	st.engines = append([]string{recapAllEngines}, sortedKeys(engines)...)
	st.models = append([]string{recapAllModels}, sortedKeys(models)...)
	a.recapRefreshDirs()
}

// recapRefreshDirs rebuilds the directory choices for the chosen workspace.
// A directory it no longer holds falls back to every directory, so the menu
// never shows a choice that is not in its list.
func (a *App) recapRefreshDirs() {
	st := a.recap
	if st == nil {
		return
	}
	dirs := map[string]bool{}
	for _, s := range a.sessions {
		if s.Archived || recapWorkspace(s) != st.workspace {
			continue
		}
		dirs[recapDir(s)] = true
	}
	st.dirs = append([]string{recapAllDirs}, sortedKeys(dirs)...)
	for _, dir := range st.dirs {
		if dir == st.dir {
			return
		}
	}
	st.dir = recapAllDirs
}

// recapWorkspace is the workspace a session belongs to, under its own name;
// sessions outside every workspace share one bucket.
func recapWorkspace(s model.Session) string {
	if name := strings.TrimSpace(s.Workspace); name != "" {
		return name
	}
	return recapNoWorkspace
}

// recapDir uses the full path so directories with the same name stay distinct.
func recapDir(s model.Session) string {
	switch {
	case strings.TrimSpace(s.CWD) != "":
		return filepath.Clean(s.CWD)
	case strings.TrimSpace(s.ProjectName) != "":
		return s.ProjectName
	}
	return recapNoDir
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

// recapCandidates is every session the page may show, newest update first. It
// is a snapshot: the source's list may refresh underneath without reshuffling
// a timeline the reader is already walking. The workspace, directory and agent
// filters are applied here, before any transcript is read.
func (a *App) recapCandidates() []model.Session {
	st := a.recap
	out := make([]model.Session, 0, len(a.sessions))
	for _, s := range a.sessions {
		if s.Archived {
			continue
		}
		if st != nil {
			if st.workspace != recapAllWorkspaces && recapWorkspace(s) != st.workspace {
				continue
			}
			if st.dir != recapAllDirs && recapDir(s) != st.dir {
				continue
			}
			if st.engine != recapAllEngines && engineLabel(s.Engine) != st.engine {
				continue
			}
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[j].Updated.Before(out[i].Updated)
	})
	return out
}

// loadRecapPage reads the next page of sessions. A session's own turns are
// read in a worker pool, since a page is one call per session and the daemon
// answers them independently.
func (a *App) loadRecapPage() {
	st := a.recap
	if st == nil || st.loading || st.exhausted {
		return
	}
	if st.next >= len(st.sessions) && len(st.earlier) == 0 {
		st.exhausted = true
		return
	}
	sort.SliceStable(st.earlier, func(i, j int) bool { return st.earlier[i].through.After(st.earlier[j].through) })
	var batch []recapPageRead
	for len(batch) < recapPage && (st.next < len(st.sessions) || len(st.earlier) != 0) {
		if len(st.earlier) != 0 && (st.next == len(st.sessions) || !st.earlier[0].through.Before(st.sessions[st.next].Updated)) {
			batch, st.earlier = append(batch, st.earlier[0]), st.earlier[1:]
			continue
		}
		s := st.sessions[st.next]
		batch = append(batch, recapPageRead{session: s, through: s.Updated})
		st.next++
	}
	st.loading, st.err = true, ""
	gen, modelFilter := st.gen, st.model
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		var mu sync.Mutex
		var got []*recapEntry
		var earlier []recapPageRead
		failed := 0
		var wg sync.WaitGroup
		sem := make(chan struct{}, recapWorkers)
		for _, page := range batch {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				entries, previous, err := a.recapReadSession(ctx, page, modelFilter)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					failed++
					return
				}
				got = append(got, entries...)
				if previous.before != 0 {
					earlier = append(earlier, previous)
				}
			}()
		}
		wg.Wait()
		a.onMain(func() {
			if (a.recap != st && a.recapReturn != st) || st.gen != gen {
				return
			}
			st.loading = false
			st.earlier = append(st.earlier, earlier...)
			st.cursor = time.Time{}
			if st.next < len(st.sessions) {
				st.cursor = st.sessions[st.next].Updated
			}
			for _, page := range st.earlier {
				if page.through.After(st.cursor) {
					st.cursor = page.through
				}
			}
			st.exhausted = st.next == len(st.sessions) && len(st.earlier) == 0
			if failed == len(batch) && len(got) == 0 {
				st.err = "读取时间轴失败"
				st.exhausted = true
			}
			st.addEntries(got)
			if a.win != nil {
				a.win.Invalidate()
			}
			if a.recap == st {
				a.recapContinue()
			}
		})
	}()
}

// recapReadSession folds one session into timeline entries. The daemon's
// summary view is used when it exists; otherwise the transcript is folded
// here, which is what a store without the summary view needs. modelFilter is
// the model menu's choice at the time the page was asked for.
func (a *App) recapReadSession(ctx context.Context, page recapPageRead, modelFilter string) ([]*recapEntry, recapPageRead, error) {
	s := page.session
	var views []turnview.TurnView
	var previous recapPageRead
	loaded := false
	if summary, ok := a.src.(summarySource); ok {
		if window, err := summary.ReadSummary(ctx, s.Key, page.before, summaryPage, false); err == nil {
			views, loaded = window.Turns, true
			if window.HasEarlier && window.Previous > 0 && (page.before == 0 || window.Previous < page.before) {
				previous = recapPageRead{session: s, before: window.Previous, through: page.through}
				for _, view := range views {
					at := view.Started
					if at.IsZero() {
						at = view.Finished
					}
					if !at.IsZero() && (previous.through.IsZero() || at.Before(previous.through)) {
						previous.through = at
					}
				}
			}
		} else if page.before != 0 {
			return nil, previous, err
		}
	}
	if !loaded {
		events, err := a.src.Events(ctx, s.Key)
		if err != nil {
			return nil, previous, err
		}
		views = turnview.Summarize(turnview.Build(events, s.Model, s.Effort))
	}
	out := make([]*recapEntry, 0, len(views))
	for _, v := range views {
		if strings.TrimSpace(v.User) == "" {
			// A turn the agent continued on its own is not something the
			// reader said, so it has no place in a review of their messages.
			continue
		}
		started := v.Started
		if started.IsZero() {
			started = v.Finished
		}
		if started.IsZero() {
			started = s.Updated
		}
		// The turn's own usage names the model that actually answered; the
		// session's model is only the value it was started with.
		name := ""
		for _, usage := range v.Cost.ByModel {
			if usage.Model != "" {
				name = usage.Model
				break
			}
		}
		if name == "" {
			name = s.Model
		}
		if modelFilter != recapAllModels && name != modelFilter {
			continue
		}
		out = append(out, &recapEntry{
			key:      recapEntryKey(s.Key, v),
			session:  s,
			turnKey:  v.Key,
			turnID:   v.ID,
			user:     v.User,
			reply:    v.Reply,
			notices:  append([]string(nil), v.Notices...),
			model:    name,
			started:  started,
			status:   v.Status,
			cost:     v.Cost,
			tools:    v.Tools,
			thinking: v.Thinking,
		})
	}
	return out, previous, nil
}

func recapEntryKey(session string, v turnview.TurnView) string {
	turn := v.Key
	if turn == "" {
		turn = v.ID
	}
	if turn == "" {
		turn = fmt.Sprintf("%d", v.Index)
	}
	return session + "\x00" + turn
}

// addEntries merges a page's entries into the timeline in time order. A page
// can bring turns older than ones already read, since a long session may hold
// old messages while a newer session was read first.
func (st *recapState) addEntries(entries []*recapEntry) {
	if st == nil || len(entries) == 0 {
		return
	}
	for _, e := range entries {
		if e == nil || st.byKey[e.key] != nil {
			continue
		}
		st.byKey[e.key] = e
		st.entries = append(st.entries, e)
	}
	sort.SliceStable(st.entries, func(i, j int) bool {
		x, y := st.entries[i], st.entries[j]
		if !x.started.Equal(y.started) {
			return x.started.Before(y.started)
		}
		if x.session.Key != y.session.Key {
			return x.session.Key < y.session.Key
		}
		return x.key < y.key
	})
}

// recapContinue finishes a jump once the pages have reached its time, and
// keeps a short timeline reading pages until it fills the pane.
func (a *App) recapContinue() {
	st := a.recap
	if st == nil || st.loading {
		return
	}
	if st.jumpPending {
		if st.exhausted || (!st.cursor.IsZero() && st.jumpTarget.After(st.cursor)) {
			st.jumpPending = false
			if row := a.recapJumpRow(st.jumpTarget); row >= 0 {
				st.list.FollowEnd = false
				st.list.ScrollTo(row, ui.Start)
			} else if len(st.entries) > 0 {
				st.list.FollowEnd = false
				st.list.ScrollTo(0, ui.Start)
			}
			if a.win != nil {
				a.win.Invalidate()
			}
			return
		}
		a.loadRecapPage()
		return
	}
	if !st.exhausted && len(st.entries) < recapPage {
		a.loadRecapPage()
	}
}

// recapAutoload asks for the page above when the reader reaches the top of
// the line. The list keeps the reader's row in place as the page lands, so a
// load does not jump away from what they were reading.
func (a *App) recapAutoload() {
	st := a.recap
	if st == nil || st.frames < 2 || st.loading || st.exhausted {
		return
	}
	first, last := st.list.Visible()
	if last < first {
		// The list has not laid out its rows yet, so "at the top" would be
		// the zero value rather than where the reader is.
		return
	}
	if first <= recapLoadRows {
		a.loadRecapPage()
	}
}

// recapJump scrolls the line to a moment, reading older pages first when the
// moment is above what has been read.
func (a *App) recapJump(date, clock time.Time) {
	st := a.recap
	if st == nil {
		return
	}
	y, m, d := date.Date()
	hh, mm, _ := clock.Clock()
	st.jumpTarget = time.Date(y, m, d, hh, mm, 0, 0, time.Local)
	st.jumpPending = true
	st.customOpen = false
	st.calOpen = false
	st.list.FollowEnd = false
	if a.win != nil {
		a.win.Invalidate()
	}
	a.recapContinue()
}

// recapJumpRow is the row a jump shows at the top of the pane: the first
// entry at or after the target, or the newest when the target is later.
func (a *App) recapJumpRow(target time.Time) int {
	st := a.recap
	if len(st.entries) == 0 {
		return -1
	}
	idx := sort.Search(len(st.entries), func(i int) bool {
		return !st.entries[i].started.Before(target)
	})
	if idx >= len(st.entries) {
		idx = len(st.entries) - 1
	}
	key := st.entries[idx].key
	for i, row := range recapRows(st.entries, time.Now()) {
		if row.entry != nil && row.entry.key == key {
			return i
		}
	}
	return -1
}

func (a *App) recapRetry() {
	st := a.recap
	if st == nil || st.loading {
		return
	}
	st.gen++
	st.next, st.cursor, st.earlier = 0, time.Time{}, nil
	st.entries, st.byKey = nil, map[string]*recapEntry{}
	st.exhausted, st.err = false, ""
	a.loadRecapPage()
}

// recapView draws the review page: a heading with its jump control, then one
// continuous line of entries under their day.
func (a *App) recapView(c *ui.Context) {
	st := a.recap
	t := c.Theme()
	st.frames++
	ui.Column(c).Fill().Background(t.Background).Children(func() {
		a.recapHeader(c)
		ui.Divider(c)
		rows := recapRows(st.entries, time.Now())
		if len(rows) == 0 {
			a.recapEmpty(c)
			return
		}
		st.list.Key = func(i int) any { return rows[i].key }
		st.list.Header = func(i int) bool { return rows[i].header != "" }
		ui.List(c, &st.list, len(rows), func(i int) {
			a.recapLine(c, rows[i])
		}).Grow(1).FillWidth().Padding(0, 0, 12, 0)
		if st.enter == nil {
			a.recapAutoload()
		}
	})
	// The list can still build sibling cards after handling the click.
	if st.enter != nil {
		a.enterRecapEntry(st.enter)
	}
}

// recapLine places one row in the reading column. Day headers and entries
// share the width so their rail and time gutter line up, and the line starts
// at the pane's left edge rather than floating in its center.
func (a *App) recapLine(c *ui.Context, row recapRow) {
	ui.Row(c).FillWidth().Children(func() {
		ui.Row(c).FillWidth().MaxWidth(recapMaxWidth).Children(func() {
			if row.header != "" {
				a.recapDayHeader(c, row)
				return
			}
			a.recapCard(c, row.entry)
		})
	})
}

func (a *App) recapHeader(c *ui.Context) {
	t := c.Theme()
	st := a.recap
	paneHeader(c).Children(func() {
		ui.Row(c).FillWidth().MinHeight(26).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, recapMark).Size(22, 22).TextColor(t.TextMuted)
			paneTitle(c, "时间轴")
			ui.Text(c, "全部机器").FontSize(11).TextColor(t.TextMuted).SingleLine()
			ui.Text(c, "按时间看你说过的每一句话").FontSize(10).TextColor(t.TextMuted).SingleLine().Shrink(1)
			ui.Spacer(c)
			switch {
			case st.loading:
				ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
					ui.Spinner(c).Label("正在读取时间轴")
					ui.Text(c, "正在向上读取…").FontSize(10.5).TextColor(t.TextMuted)
				})
			case st.exhausted && len(st.entries) > 0:
				ui.Text(c, "已到最早").FontSize(10.5).TextColor(t.TextMuted)
			}
			if len(st.entries) > 0 {
				ui.Text(c, fmt.Sprintf("%d 轮", len(st.entries))).FontSize(10.5).
					TextColor(t.TextMuted)
			}
		})
	})
	ui.Column(c).FillWidth().Padding(0, 12, 10, paneHeaderLeft).Gap(8).Children(func() {
		a.recapFilters(c)
		if st.customOpen {
			a.recapCustomPanel(c)
		}
	})
}

// recapFilters is the second row: the time jumps are always visible, and the
// menus narrow what the line holds. A jump moves the view without
// dropping anything, so it can also be taken back to the newest.
func (a *App) recapFilters(c *ui.Context) {
	t := c.Theme()
	st := a.recap
	ui.Row(c).FillWidth().Wrap().Gap(6).AlignItems(ui.Center).Children(func() {
		if a.recapChip(c, "今天", st.jumpPreset == "today") {
			a.recapJumpDay(time.Now(), "today")
		}
		if a.recapChip(c, "昨天", st.jumpPreset == "yesterday") {
			a.recapJumpDay(time.Now().AddDate(0, 0, -1), "yesterday")
		}
		if a.recapChip(c, "自定义…", st.jumpPreset == "custom" || st.customOpen) {
			st.customOpen = !st.customOpen
			if a.win != nil {
				a.win.Invalidate()
			}
		}
		ui.Box(c).Width(1).Height(16).Background(tint(t.TextMuted, 0.18))
		a.recapSelect(c, "recap-workspace", &st.workspace, st.workspaces, nil, func() {
			st.dir = recapAllDirs
			a.recapRefreshDirs()
		})
		if st.workspace != recapAllWorkspaces {
			a.recapSelect(c, "recap-directory", &st.dir, st.dirs, recapDirLabel, nil)
		}
		a.recapSelect(c, "recap-engine", &st.engine, st.engines, nil, nil)
		a.recapSelect(c, "recap-model", &st.model, st.models, nil, nil)
		ui.Spacer(c)
		if st.jumpPreset != "" {
			if a.recapChip(c, "回到最新", false) {
				a.recapBackToLatest()
			}
		}
	})
}

func recapDirLabel(dir string) string {
	if !filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Base(dir) + " · " + filepath.Dir(dir)
}

// recapSelect uses the same compact, searchable menu as the usage page.
func (a *App) recapSelect(c *ui.Context, id string, choice *string, options []string, label func(string) string, changed func()) {
	if label == nil {
		label = func(value string) string { return value }
	}
	items := make([]pickOption, 0, len(options))
	for _, opt := range options {
		items = append(items, pickOption{label: label(opt), value: opt, checked: opt == *choice, tip: opt})
	}
	a.pickChip(c, id, label(*choice), *choice, pickSpec{
		search: len(items) > 10, min: 120, max: 280, sections: []pickSection{{options: items}},
	}, func(value string) {
		if value == *choice {
			return
		}
		*choice = value
		if changed != nil {
			changed()
		}
		a.recapApplyFilters()
	})
}

// recapChip is one of the time jumps: a quiet pill that marks itself when it
// is the one the line is showing.
func (a *App) recapChip(c *ui.Context, label string, active bool) bool {
	t := c.Theme()
	el := ui.Text(c, label).FontSize(11.5).Padding(4, 10).Radius(8).SingleLine()
	if active {
		el.FontWeight(600).TextColor(t.Text).Background(t.Surface).
			Border(1, tint(t.Text, 0.10))
	} else {
		el.TextColor(t.TextMuted)
		if el.Hovered() {
			el.TextColor(t.Text).Background(t.SurfaceHover)
		}
	}
	return el.Clicked()
}

// recapCustomPanel is the date and time behind 自定义…. The date opens a
// calendar of the page's own scale rather than the theme's much larger one.
func (a *App) recapCustomPanel(c *ui.Context) {
	t := c.Theme()
	st := a.recap
	ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Padding(8, 10).Radius(9).
		Background(tint(t.Text, 0.03)).Children(func() {
		ui.Text(c, "跳到").FontSize(11.5).TextColor(t.TextMuted)
		a.recapDateField(c)
		ui.TimeInput(c, &st.jumpTime).Width(74).Height(24).FontSize(11.5).
			PaddingY(1).PaddingX(3)
		if ui.PrimaryButton(c, "跳转").FontSize(11.5).PaddingY(4).PaddingX(12).
			Radius(8).Clicked() {
			st.jumpPreset = "custom"
			a.recapJump(st.jumpDate, st.jumpTime)
		}
	})
}

// recapDateField is the date the calendar sets: a compact field whose
// calendar is drawn below it on demand.
func (a *App) recapDateField(c *ui.Context) {
	t := c.Theme()
	st := a.recap
	field := ui.Row(c).Width(102).Height(24).PaddingY(2).PaddingX(8).Radius(8).
		Justify(ui.SpaceBetween).Background(t.Surface).Border(1, t.Border)
	if field.Hovered() {
		field.Background(t.SurfaceHover)
	}
	field.Children(func() {
		ui.Text(c, st.jumpDate.Format("2006-01-02")).FontSize(11.5).
			TextColor(t.Text).SingleLine()
		ui.Icon(c, calendarMark).Size(10, 10).TextColor(t.TextMuted)
	})
	if field.Clicked() {
		st.calOpen = !st.calOpen
		if st.calOpen {
			st.calMonth = st.jumpDate
		}
		if a.win != nil {
			a.win.Invalidate()
		}
	}
	ui.PopoverBase(c, field, &st.calOpen, func(panel ui.Element) {
		a.recapCalendar(c, panel)
	})
}

// recapCalendar is the month grid under the date: weeks start on Monday, the
// chosen day is filled, and another month is a click away.
func (a *App) recapCalendar(c *ui.Context, panel ui.Element) {
	t := c.Theme()
	st := a.recap
	month := st.calMonth
	if month.IsZero() {
		month = st.jumpDate
	}
	y, m, _ := month.Date()
	panel.Padding(8).Radius(10).Background(t.Surface).Border(1, t.Border).
		Shadow(0, 6, 18, 0, tint(t.Text, 0.12)).Children(func() {
		ui.Column(c).Width(7 * 26).Gap(2).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Text(c, fmt.Sprintf("%d年%d月", y, int(m))).FontSize(11.5).
					FontWeight(600).TextColor(t.Text)
				ui.Spacer(c)
				if a.recapMonthButton(c, "‹") {
					st.calMonth = time.Date(y, m, 1, 0, 0, 0, 0, time.Local).AddDate(0, -1, 0)
				}
				if a.recapMonthButton(c, "›") {
					st.calMonth = time.Date(y, m, 1, 0, 0, 0, 0, time.Local).AddDate(0, 1, 0)
				}
			})
			ui.Row(c).FillWidth().Children(func() {
				for _, name := range []string{"一", "二", "三", "四", "五", "六", "日"} {
					ui.Text(c, name).Width(26).FontSize(10).TextColor(t.TextMuted).
						TextAlign(ui.Center).SingleLine()
				}
			})
			first := time.Date(y, m, 1, 0, 0, 0, 0, time.Local)
			offset := (int(first.Weekday()) + 6) % 7
			days := first.AddDate(0, 1, -1).Day()
			rows := (offset + days + 6) / 7
			day := first.AddDate(0, 0, -offset)
			now := time.Now()
			for r := 0; r < rows; r++ {
				ui.Row(c).FillWidth().Children(func() {
					for k := 0; k < 7; k++ {
						d := day
						day = day.AddDate(0, 0, 1)
						a.recapCalendarDay(c, d, m, now)
					}
				})
			}
		})
	})
}

func (a *App) recapMonthButton(c *ui.Context, label string) bool {
	t := c.Theme()
	el := ui.Text(c, label).FontSize(12).Width(20).Height(20).Radius(5).
		TextAlign(ui.Center).SingleLine().TextColor(t.TextMuted)
	if el.Hovered() {
		el.TextColor(t.Text).Background(t.SurfaceHover)
	}
	return el.Clicked()
}

func (a *App) recapCalendarDay(c *ui.Context, d time.Time, month time.Month, now time.Time) {
	t := c.Theme()
	st := a.recap
	cell := ui.Box(c).Width(26).Height(22).Radius(6).Center()
	chosen := sameDay(d, st.jumpDate)
	today := sameDay(d, now)
	if chosen {
		cell.Background(t.Accent)
	} else if today {
		cell.Background(tint(t.Text, 0.06))
	} else if cell.Hovered() {
		cell.Background(t.SurfaceHover)
	}
	cell.Children(func() {
		el := ui.Text(c, fmt.Sprintf("%d", d.Day())).FontSize(11).SingleLine().
			TextAlign(ui.Center)
		switch {
		case chosen:
			el.TextColor(t.AccentText)
		case d.Month() != month:
			el.TextColor(tint(t.TextMuted, 0.55))
		default:
			el.TextColor(t.Text)
		}
	})
	if cell.Clicked() {
		y, mo, dd := d.Date()
		h, mi := st.jumpDate.Hour(), st.jumpDate.Minute()
		st.jumpDate = time.Date(y, mo, dd, h, mi, 0, 0, time.Local)
		st.jumpTime = st.jumpDate
		st.calOpen = false
		if a.win != nil {
			a.win.Invalidate()
		}
	}
}

func sameDay(a, b time.Time) bool {
	y1, m1, d1 := a.Date()
	y2, m2, d2 := b.Date()
	return y1 == y2 && m1 == m2 && d1 == d2
}

// recapJumpDay jumps to the first entry of a day, which is the day chip's
// meaning: 今天 lands on this morning, not on the newest moment inside it.
func (a *App) recapJumpDay(day time.Time, preset string) {
	st := a.recap
	if st == nil {
		return
	}
	y, m, d := day.Date()
	st.jumpDate = time.Date(y, m, d, 0, 0, 0, 0, time.Local)
	st.jumpTime = st.jumpDate
	st.jumpPreset = preset
	a.recapJump(st.jumpDate, st.jumpTime)
}

// recapBackToLatest leaves the jump and returns to the newest entries.
func (a *App) recapBackToLatest() {
	st := a.recap
	if st == nil {
		return
	}
	st.jumpPending = false
	st.jumpPreset = ""
	st.customOpen = false
	st.calOpen = false
	st.jumpTarget = time.Time{}
	st.list.FollowEnd = true
	st.list.ScrollToEnd()
	if a.win != nil {
		a.win.Invalidate()
	}
}

// recapFiltered reports whether any menu is narrowing the line.
func (a *App) recapFiltered() bool {
	st := a.recap
	return st != nil && (st.workspace != recapAllWorkspaces || st.dir != recapAllDirs ||
		st.engine != recapAllEngines || st.model != recapAllModels)
}

// recapApplyFilters starts the line again under the current menus. Sessions
// are re-picked before anything is read; the model menu also filters turns as
// they come in, since a session can change models between turns.
func (a *App) recapApplyFilters() {
	st := a.recap
	if st == nil {
		return
	}
	st.gen++
	st.next, st.cursor, st.earlier = 0, time.Time{}, nil
	st.entries, st.byKey = nil, map[string]*recapEntry{}
	st.expanded, st.full = map[string]bool{}, map[string]*model.Turn{}
	st.loadingTurn, st.turnErr = map[string]bool{}, map[string]string{}
	st.loading, st.exhausted, st.err = false, false, ""
	st.jumpPending, st.jumpPreset, st.customOpen = false, "", false
	st.calOpen = false
	st.jumpTarget = time.Time{}
	st.list.FollowEnd = true
	st.sessions = a.recapCandidates()
	a.loadRecapPage()
	if a.win != nil {
		a.win.Invalidate()
	}
}

// recapClearFilters widens the line back to every session.
func (a *App) recapClearFilters() {
	st := a.recap
	if st == nil {
		return
	}
	st.workspace, st.dir, st.engine, st.model = recapAllWorkspaces, recapAllDirs, recapAllEngines, recapAllModels
	a.recapRefreshDirs()
	a.recapApplyFilters()
}

func (a *App) recapEmpty(c *ui.Context) {
	t := c.Theme()
	st := a.recap
	ui.Column(c).Fill().Center().Gap(10).Padding(36).Children(func() {
		switch {
		case st.loading:
			ui.Spinner(c).Label("正在读取时间轴")
			ui.Text(c, "正在读取时间轴…").FontSize(12).TextColor(t.TextMuted)
		case st.err != "":
			ui.Text(c, "打不开时间轴").FontSize(16).Bold().TextColor(t.Danger)
			ui.Text(c, st.err).FontSize(12).TextColor(t.TextMuted).TextAlign(ui.Center)
			if ui.PrimaryButton(c, "重试").Clicked() {
				a.recapRetry()
			}
		case a.recapFiltered():
			ui.Icon(c, recapMark).Size(42, 42).TextColor(t.TextMuted)
			ui.Text(c, "没有匹配的回顾").FontSize(16).Bold()
			ui.Text(c, "调整工作空间、目录、Agent 或模型，或者清除筛选").FontSize(12).
				TextColor(t.TextMuted)
			if ui.Button(c, "清除筛选").Clicked() {
				a.recapClearFilters()
			}
		default:
			ui.Icon(c, recapMark).Size(42, 42).TextColor(t.TextMuted)
			ui.Text(c, "还没有可以回顾的对话").FontSize(16).Bold()
			ui.Text(c, "你发出的每一条消息都会按时间出现在这里").FontSize(12).
				TextColor(t.TextMuted)
		}
	})
}

// recapDayHeader is the day's place in the line: a quiet label, the count it
// holds, and a hairline that fades into the page. It sticks to the top while
// its day scrolls under it.
func (a *App) recapDayHeader(c *ui.Context, row recapRow) {
	t := c.Theme()
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Padding(18, 24, 10, 24).
		Background(t.Background).Children(func() {
		ui.Text(c, row.header).FontSize(11).FontWeight(700).TextColor(t.Text).
			Padding(2, 8).Radius(6).Background(tint(t.Text, 0.05))
		ui.Text(c, fmt.Sprintf("%d 轮", row.count)).FontSize(10).TextColor(t.TextMuted).
			SingleLine()
		ui.Box(c).Height(1).Grow(1).Background(tint(t.TextMuted, 0.16))
	})
}

// recapCard is one entry on the line: the time in its gutter, a node on the
// rail, and a card with the place, model, price, prompt and reply preview.
func (a *App) recapCard(c *ui.Context, e *recapEntry) {
	t := c.Theme()
	st := a.recap
	expanded := st.expanded[e.key]
	accent := engineColor(t, e.session.Engine)
	// A button inside the card is an action of its own, not a request to fold
	// the card it sits in.
	action := false

	ui.Row(c).FillWidth().AlignItems(ui.Stretch).Padding(0, 24, 0, 24).Children(func() {
		ui.Column(c).Width(46).Padding(14, 12, 0, 0).AlignItems(ui.End).Children(func() {
			ui.Text(c, e.timeLabel()).FontSize(11).TextColor(t.TextMuted).SingleLine()
		})
		// The rail: a hairline through the row, interrupted by the node that
		// marks this entry. The node carries the engine's color, so a run of
		// sessions can be recognized by hue before its labels are read.
		ui.Column(c).Width(24).AlignItems(ui.Center).Children(func() {
			ui.Box(c).Width(1).Height(12).Background(tint(t.TextMuted, 0.22))
			ui.Box(c).Size(15, 15).Radius(7.5).Background(tint(accent, 0.16)).Center().
				Children(func() {
					ui.Box(c).Size(6, 6).Radius(3).Background(accent)
				})
			ui.Box(c).Width(1).Grow(1).Background(tint(t.TextMuted, 0.22))
		})
		ui.Column(c).Grow(1).Padding(0, 0, 16, 0).Children(func() {
			card := ui.Column(c).FillWidth().Gap(8).Padding(12, 16, 13, 16).Radius(12).
				Background(tint(t.Text, 0.034))
			if expanded {
				card.Background(tint(t.Text, 0.05))
			}
			if card.Hovered() {
				card.Background(tint(t.Text, 0.06))
			}
			card.Children(func() {
				a.recapCardHeader(c, e, expanded)
				ui.Text(c, strings.TrimSpace(e.user)).FontSize(13.5).LineHeight(1.45).
					TextColor(t.Text).MaxLines(collapsedLines(expanded, 3))
				if e.reply != "" && !expanded {
					ui.Row(c).FillWidth().Gap(9).AlignItems(ui.Stretch).Children(func() {
						ui.Box(c).Width(2).Radius(1).Background(tint(accent, 0.45))
						ui.Text(c, recapReplyPreview(e.reply)).FontSize(12.5).
							TextColor(t.TextMuted).LineHeight(1.4).MaxLines(2).Grow(1)
					})
				}
				if len(e.notices) > 0 {
					ui.Text(c, strings.Join(e.notices, " · ")).FontSize(11).
						TextColor(t.Warning).MaxLines(1)
				}
				if expanded {
					ui.Divider(c)
					a.recapFullBody(c, e)
					ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						enter := ui.Button(c, "进入对话 →").FontSize(11.5)
						if enter.Clicked() {
							action = true
							st.enter = e
						}
						copyInput := ui.Button(c, "复制输入").FontSize(11.5)
						if copyInput.Clicked() {
							action = true
							copyText(e.user)
						}
						ui.Spacer(c)
						if recapHasCost(e.cost) {
							ui.Text(c, tokenLine(e.cost)).FontSize(10).TextColor(t.TextMuted).
								SingleLine().Tooltip(tokenLine(e.cost))
						}
						if len(e.cost.Unpriced) > 0 {
							ui.Text(c, "未定价").FontSize(10).TextColor(t.Warning).
								Tooltip("没有这几条调用对应模型的价目表")
						}
					})
				}
			})
			if card.Clicked() && !action {
				a.toggleRecapEntry(e)
			}
		})
	})
}

// timeLabel is the gutter's time; a turn with no clock falls back to its day.
func (e *recapEntry) timeLabel() string {
	if e.started.IsZero() {
		return ""
	}
	return e.started.Local().Format("15:04")
}

func (a *App) recapCardHeader(c *ui.Context, e *recapEntry, expanded bool) {
	t := c.Theme()
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, recapPlace(e.session)).FontSize(12.5).FontWeight(600).TextColor(t.Text).
			SingleLine().Grow(1).Tooltip(e.session.CWD)
		switch e.status {
		case "failed":
			badge(c, "失败", t.Danger, tint(t.Danger, 0.12))
		case "incomplete":
			badge(c, "未完成", t.Warning, tint(t.Warning, 0.14))
		}
		ui.Text(c, engineLabel(e.session.Engine)).FontSize(10.5).
			TextColor(engineColor(t, e.session.Engine)).SingleLine()
		if e.model != "" {
			ui.Text(c, e.model).FontSize(10.5).TextColor(t.TextMuted).SingleLine().
				MaxWidth(180).Tooltip(e.model)
		}
		if recapHasCost(e.cost) {
			ui.Text(c, costShort(e.cost)).FontSize(11.5).FontWeight(600).TextColor(t.Text).
				SingleLine().Tooltip(costLabel(e.cost))
		}
		chevron := chevronRightMark
		if expanded {
			chevron = chevronDownMark
		}
		ui.Icon(c, chevron).Size(8, 8).TextColor(t.TextMuted)
	})
}

// recapFullBody shows the whole prompt and reply once a turn's blocks have
// been read. The summary carries previews only; the full text comes from the
// turn read started when the card opened.
func (a *App) recapFullBody(c *ui.Context, e *recapEntry) {
	t := c.Theme()
	ui.Text(c, "完整输入").FontSize(10).FontWeight(700).TextColor(t.TextMuted).
		LetterSpacing(0.4)
	ui.Text(c, strings.TrimSpace(e.user)).FontSize(13).LineHeight(1.45).TextColor(t.Text)
	if work := recapWorkLine(e); work != "" {
		ui.Text(c, work).FontSize(10.5).TextColor(t.TextMuted)
	}
	turn := a.recap.full[e.key]
	if turn == nil {
		if err := a.recap.turnErr[e.key]; err != "" {
			ui.Text(c, "完整内容读取失败："+err).FontSize(11).TextColor(t.Danger)
		} else {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Spinner(c).Label("正在读取完整内容")
				ui.Text(c, "正在读取完整输出…").FontSize(11).TextColor(t.TextMuted)
			})
		}
		return
	}
	_, output := recapTurnTexts(e.session.Engine, turn)
	ui.Text(c, "完整输出").FontSize(10).FontWeight(700).TextColor(t.TextMuted).
		LetterSpacing(0.4)
	if strings.TrimSpace(output) == "" {
		ui.Text(c, "（这一轮没有文字输出）").FontSize(11.5).TextColor(t.TextMuted)
		return
	}
	// The reply is written in Markdown; render it as the conversation does
	// rather than showing its source.
	col := ui.Column(c).FillWidth()
	width := col.LayoutBounds().W
	col.Children(func() {
		cfg := mathInlineConfigFor(&a.md, markdownOptionSize(&a.md, c), width)
		markdown.View(c, mathSanitizeCachedWidth(output, cfg).text, &a.md)
	})
}

// recapReplyPreview is the folded reply as a reader would say it: the
// Markdown a model writes — headings, list bullets, emphasis, links — is
// laid plain, so the two-line preview reads like prose rather than source.
func recapReplyPreview(s string) string {
	var b strings.Builder
	for _, raw := range strings.Split(s, "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case line == "",
			strings.HasPrefix(line, "```"),
			strings.HasPrefix(line, "~~~"),
			strings.Trim(line, "|-: ") == "":
			continue
		}
		line = strings.TrimSpace(strings.TrimLeft(line, "#>"))
		switch {
		case len(line) >= 2 && (line[0] == '-' || line[0] == '*' || line[0] == '+') && line[1] == ' ':
			line = strings.TrimSpace(line[2:])
		default:
			i := 0
			for i < len(line) && line[i] >= '0' && line[i] <= '9' {
				i++
			}
			if i > 0 && i+1 < len(line) && (line[i] == '.' || line[i] == ')') && line[i+1] == ' ' {
				line = strings.TrimSpace(line[i+2:])
			}
		}
		line = recapUnlink(line)
		line = strings.NewReplacer("**", "", "__", "", "`", "").Replace(line)
		if line == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString(" ")
		}
		b.WriteString(line)
	}
	return b.String()
}

// recapUnlink turns [label](destination) into label.
func recapUnlink(s string) string {
	for {
		open := strings.Index(s, "](")
		if open < 0 {
			return s
		}
		start := strings.LastIndex(s[:open], "[")
		end := strings.IndexByte(s[open+2:], ')')
		if start < 0 || end < 0 {
			return s
		}
		end += open + 2
		s = s[:start] + s[start+1:open] + s[end+1:]
	}
}

// recapWorkLine is what happened between the prompt and the reply: the tools
// the turn ran and the thinking it did. Empty when it only talked.
func recapWorkLine(e *recapEntry) string {
	var parts []string
	if e.tools > 0 {
		parts = append(parts, fmt.Sprintf("%d 次工具调用", e.tools))
	}
	if e.thinking > 0 {
		parts = append(parts, fmt.Sprintf("%d 段思考", e.thinking))
	}
	return strings.Join(parts, " · ")
}

func (a *App) toggleRecapEntry(e *recapEntry) {
	st := a.recap
	if st == nil {
		return
	}
	if st.expanded[e.key] {
		delete(st.expanded, e.key)
		return
	}
	st.expanded[e.key] = true
	if st.full[e.key] == nil {
		a.loadRecapTurn(e)
	}
	if a.win != nil {
		a.win.Invalidate()
	}
}

// loadRecapTurn reads one turn's whole blocks, which the summary kept folded
// away. A source without the turn view folds the transcript instead.
func (a *App) loadRecapTurn(e *recapEntry) {
	st := a.recap
	if st == nil || st.loadingTurn[e.key] || st.full[e.key] != nil {
		return
	}
	st.loadingTurn[e.key] = true
	delete(st.turnErr, e.key)
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var turn *model.Turn
		var err error
		if reader, ok := a.src.(summarySource); ok {
			turn, err = reader.ReadTurn(ctx, e.session.Key, e.turnKey)
		}
		if turn == nil && err == nil {
			var events []engine.Event
			events, err = a.src.Events(ctx, e.session.Key)
			if err == nil {
				for _, t := range turnview.Build(events, e.session.Model, e.session.Effort) {
					if t.Key == e.turnKey || (e.turnID != "" && t.ID == e.turnID) {
						turn = t
						break
					}
				}
			}
		}
		a.onMain(func() {
			if a.recap != st && a.recapReturn != st {
				return
			}
			st.loadingTurn[e.key] = false
			switch {
			case err != nil:
				st.turnErr[e.key] = err.Error()
			case turn == nil:
				st.turnErr[e.key] = "没有找到这一轮的完整内容"
			default:
				st.full[e.key] = turn
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// recapTurnTexts is a turn's typed prompt and its written reply, without the
// tool calls and thinking between them.
func recapTurnTexts(agent string, turn *model.Turn) (input, output string) {
	var in, out []string
	for _, b := range turn.Blocks {
		switch b.Kind {
		case model.BlockUser:
			if text := strings.TrimSpace(engine.Messages(agent).Decode(b.Text, false).Text); text != "" {
				in = append(in, text)
			}
		case model.BlockAssistant:
			if text := strings.TrimSpace(b.Text); text != "" {
				out = append(out, text)
			}
		}
	}
	return strings.Join(in, "\n\n"), strings.Join(out, "\n\n")
}

func (a *App) canReturnToRecap() bool {
	st := a.recapReturn
	return st != nil && st.byKey[st.returnKey] != nil && st.byKey[st.returnKey].session.Key == a.selected
}

// enterRecapEntry opens the session the entry belongs to, at that turn.
func (a *App) enterRecapEntry(e *recapEntry) {
	if st := a.recap; st != nil {
		st.enter, st.returnKey = nil, e.key
		st.jumpPending = false
		a.recapReturn = st
	}
	a.assistant = nil
	a.recap = nil
	a.completions.target = source.TurnCompletion{Session: e.session.Key, TurnID: e.turnID}
	a.openSessionRoute(e.session.Key)
	if a.win != nil {
		a.win.Invalidate()
	}
}

// recapRows splits the line at day boundaries. Entries are oldest first, so
// the list reads top to bottom and opens on the newest at its end.
func recapRows(entries []*recapEntry, now time.Time) []recapRow {
	rows := make([]recapRow, 0, len(entries)+8)
	day, header := "", -1
	for _, e := range entries {
		key := recapDayKey(e.started)
		if key != day {
			day = key
			rows = append(rows, recapRow{key: "day:" + key, header: recapDayLabel(e.started, now)})
			header = len(rows) - 1
		}
		rows[header].count++
		rows = append(rows, recapRow{key: e.key, entry: e})
	}
	return rows
}

func recapPlace(s model.Session) string {
	switch {
	case strings.TrimSpace(s.ProjectName) != "":
		return s.ProjectName
	case strings.TrimSpace(s.Workspace) != "":
		return s.Workspace
	case strings.TrimSpace(s.CWD) != "":
		return filepath.Base(s.CWD)
	case strings.TrimSpace(s.Machine) != "":
		return s.Machine
	}
	return s.Title
}

func recapHasCost(c model.CostSummary) bool {
	return c.CostUSD > 0 || c.Input+c.Output+c.CacheRead+c.CacheWrite > 0 || len(c.Unpriced) > 0
}

func recapDayKey(t time.Time) string {
	return t.Local().Format("2006-01-02")
}

func recapDayLabel(t, now time.Time) string {
	y, m, d := t.Local().Date()
	ny, nm, nd := now.Local().Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, time.Local)
	today := time.Date(ny, nm, nd, 0, 0, 0, 0, time.Local)
	switch {
	case day.Equal(today):
		return "今天"
	case day.Equal(today.AddDate(0, 0, -1)):
		return "昨天"
	}
	label := fmt.Sprintf("%d月%d日", int(m), d)
	if y != ny {
		label = fmt.Sprintf("%d年%s", y, label)
	}
	return label + " " + weekdayCN(t)
}

func weekdayCN(t time.Time) string {
	return [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}[t.Weekday()]
}

func collapsedLines(expanded bool, n int) int {
	if expanded {
		return 0
	}
	return n
}
