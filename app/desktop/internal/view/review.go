package view

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/daemon"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/handoff"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

type reviewSource interface {
	Review(context.Context, daemon.ReviewAction) (daemon.ReviewResult, error)
}
type reviewState struct {
	tasks                []handoff.Task
	form                 *handoff.ReviewScope
	key, machine, engine string
	model, effort        string
	catalogs             map[string]*reviewCatalog
	busy                 bool
	overview             store.Ref
	histories            map[string]*reviewHistory
}

type reviewCatalog struct {
	engines []source.EngineInfo
	loading bool
	err     error
}

type reviewHistory struct {
	updated time.Time
	status  string
	detail  *model.Detail
	err     string
	md      markdown.Options
}

func (a *App) followReviews() {
	src, ok := a.src.(reviewSource)
	if !ok {
		return
	}
	after := ""
	for {
		res, e := src.Review(context.Background(), daemon.ReviewAction{Action: "watch", After: after})
		if e != nil || res.Feed == nil {
			after = ""
			time.Sleep(5 * time.Second)
			continue
		}
		if res.Feed.Tasks != nil {
			a.onMain(func() { a.reviews.tasks = res.Feed.Tasks; a.win.Invalidate() })
		}
		after = res.Feed.Revision
	}
}
func (a *App) reviewAction(p daemon.ReviewAction, done func(daemon.ReviewResult)) {
	src, ok := a.src.(reviewSource)
	if !ok || a.reviews.busy {
		return
	}
	a.reviews.busy = true
	a.sendErr = ""
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		res, e := src.Review(ctx, p)
		a.onMain(func() {
			a.reviews.busy = false
			if e != nil {
				a.sendErr = e.Error()
				a.uiErr = e.Error()
			} else {
				done(res)
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}
func (a *App) reviewCLI(c *ui.Context, s model.Session) {
	st := &a.reviews
	current := s.Engine
	if st.key == s.Key {
		current = st.engine
	}
	var options []pickOption
	for _, id := range engine.IDs() {
		options = append(options, pickOption{label: engineLabel(id), value: id, checked: current == id})
	}
	spec := pickSpec{min: 145, sections: []pickSection{{title: "选择 CLI", options: options}}}
	if st.key != s.Key {
		spec.actions = []pickAction{{label: "交接到其他机器…", run: func() { a.scanReview(s, s.Engine) }}}
	}
	a.pickChip(c, "composer-cli", "CLI · "+engineLabel(current), "选择此条消息的 CLI", spec, func(id string) {
		if id == s.Engine && (st.key != s.Key || st.machine == s.Machine) {
			if !st.busy {
				st.key, st.form, a.sendErr = "", nil, ""
			}
			return
		}
		if st.key == s.Key {
			if !st.busy && st.engine != id {
				st.engine, st.model, st.effort = id, "", ""
			}
			return
		}
		a.scanReview(s, id)
	})
}

func (a *App) scanReview(s model.Session, target string) {
	st := &a.reviews
	if st.busy {
		return
	}
	st.key, st.engine, st.machine, st.form = s.Key, target, s.Machine, nil
	st.model, st.effort = "", ""
	st.catalogs = make(map[string]*reviewCatalog)
	a.sendErr = ""
	if s.Workspace == "" && s.WorkspaceID == "" {
		a.sendErr = "请先将当前目录登记为工作空间，再交接给其他 CLI"
		return
	}
	a.reviewAction(daemon.ReviewAction{Action: "scan", Key: s.Key, Request: handoff.Request{UseWorkspace: true}}, func(res daemon.ReviewResult) {
		if st.key != s.Key || res.Scope == nil {
			return
		}
		st.form = res.Scope
		if st.machine == "" && len(res.Scope.Targets) > 0 {
			st.machine = res.Scope.Targets[0].Machine
		}
		a.loadReviewCatalog(st.machine)
	})
}

func (a *App) loadReviewCatalog(machine string) {
	catalog := &reviewCatalog{loading: true}
	a.reviews.catalogs[machine] = catalog
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		items, err := a.src.EnginesFor(ctx, machine)
		a.onMain(func() {
			catalog.engines, catalog.err, catalog.loading = items, err, false
			if a.win != nil && a.reviews.catalogs[a.reviews.machine] == catalog {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) reviewSettings(c *ui.Context) {
	st := &a.reviews
	if st.form == nil {
		return
	}
	catalog := st.catalogs[st.machine]
	if catalog == nil || catalog.loading {
		ui.Text(c, "正在读取模型…").FontSize(10).TextColor(c.Theme().TextMuted)
		return
	}
	if catalog.err != nil {
		if ui.Button(c, "重试读取模型").Tooltip(catalog.err.Error()).Clicked() {
			a.loadReviewCatalog(st.machine)
		}
		return
	}
	for _, info := range catalog.engines {
		if info.ID == st.engine {
			if len(info.Models) > 0 {
				a.startModelChip(c, "review-model", info, &st.model)
			}
			a.startEffortChip(c, "review-effort", info.Efforts, &st.effort)
			return
		}
	}
}

func (a *App) reviewForm(c *ui.Context, s model.Session) {
	st := &a.reviews
	if st.key != s.Key {
		return
	}
	if st.form == nil {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if st.busy {
				ui.Text(c, "正在读取工作区…").FontSize(11)
				return
			}
			if ui.Button(c, "重新读取工作区").Clicked() {
				a.scanReview(s, st.engine)
			}
			if ui.Button(c, "取消交接").Clicked() {
				st.key, a.sendErr = "", ""
			}
		})
		return
	}
	var machines []string
	for _, m := range st.form.Targets {
		if !slices.Contains(machines, m.Machine) {
			machines = append(machines, m.Machine)
		}
	}
	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		if len(machines) > 1 {
			a.reviewMachine(c, machines)
		}
		if ui.Button(c, "取消").Clicked() && !st.busy {
			st.key, st.form, a.sendErr = "", nil, ""
		}
	})
}

func reviewWorkspaceLine(c *ui.Context, path string, revision *handoff.Revision) ui.Element {
	line := path
	if revision != nil {
		branch := revision.Branch
		if branch == "" {
			branch = "游离 HEAD"
		}
		line += " · " + branch
	}
	return ui.Text(c, line).FontSize(11).TextColor(c.Theme().TextMuted).SingleLine().Tooltip(line)
}
func (a *App) reviewMachine(c *ui.Context, machines []string) {
	st := &a.reviews
	var options []pickOption
	for _, machine := range machines {
		options = append(options, pickOption{label: machine, value: machine, checked: machine == st.machine})
	}
	a.pickChip(c, "review-machine", st.machine, "选择接手目标",
		pickSpec{min: 100, max: 220, sections: []pickSection{{options: options}}}, func(machine string) {
			if st.busy || machine == st.machine {
				return
			}
			st.machine, st.model, st.effort = machine, "", ""
			if st.catalogs[machine] == nil {
				a.loadReviewCatalog(machine)
			}
		})
}
func (a *App) sendReview(s model.Session) bool {
	st := &a.reviews
	if st.form == nil || st.key != s.Key || st.busy {
		return false
	}
	if len(a.attachments) > 0 {
		a.sendErr = "交接只发送文字，请移除附件后再发送"
		return false
	}
	draft := a.draft
	if strings.TrimSpace(draft) == "" {
		a.sendErr = "输入要交接的消息"
		return false
	}
	req := handoff.Request{
		UseWorkspace: true, Machine: st.machine, Engine: st.engine, Instruction: draft,
		Model: st.model, Effort: st.effort, SourceRevision: st.form.SourceRevision,
	}
	a.reviewAction(daemon.ReviewAction{Action: "publish", Key: s.Key, Request: req}, func(res daemon.ReviewResult) {
		if res.Record == nil {
			return
		}
		st.key, st.form = "", nil
		if a.selected == s.Key && a.draft == draft {
			a.draft = ""
		}
		a.startReview(res.Record.ID)
	})
	return true
}
func (a *App) startReview(id string) {
	a.reviewAction(daemon.ReviewAction{Action: "start", ID: id}, func(daemon.ReviewResult) { a.receipt = "接手会话已创建" })
}
func (a *App) reviewOverview(c *ui.Context) {
	ref := a.reviews.overview
	groups, _ := a.reviewGroups()
	group := groups[ref]
	if group == nil || len(group.sessions) == 0 {
		ui.Text(c, "任务总览暂不可用")
		return
	}
	var recipients []pickOption
	receiver := group.sessions[0]
	for _, s := range group.sessions {
		selected := s.Key == a.selected
		recipients = append(recipients, pickOption{label: s.Engine + " · " + s.Machine, value: s.Key, checked: selected})
		if selected {
			receiver = s
		}
	}
	ui.Row(c).Padding(8, 14).Gap(12).AlignItems(ui.Center).Children(func() {
		ui.Text(c, "任务总览")
		a.pickChip(c, "review-recipient", "发给 "+receiver.Engine+" · "+receiver.Machine, "选择消息接收者",
			pickSpec{min: 140, max: 220, sections: []pickSection{{options: recipients}}}, func(key string) {
				if key == a.selected {
					return
				}
				histories := a.reviews.histories
				followEnd, scrollToLast := a.chat.FollowEnd, a.scrollToLast
				a.openSession(key)
				a.reviews.overview, a.reviews.histories = ref, histories
				a.chat.FollowEnd, a.scrollToLast = followEnd, scrollToLast
			})
	})

	type rowKey struct {
		session, task string
		turn          any
	}
	type row struct {
		key      rowKey
		session  model.Session
		view     transcriptView
		turn     *model.Turn
		note     string
		acceptID string
	}
	var rows []row
	if group.source.Key == "" {
		rows = append(rows, row{note: "来源会话暂不可用"})
	}
	for _, s := range group.sessions {
		d, md, note := a.reviewTranscript(s)
		rows = append(rows, row{key: rowKey{session: s.Key}, session: s, note: note})
		if d == nil {
			continue
		}
		v := transcriptView{detail: d, md: md, branches: forkPoints(d)}
		for i, t := range a.conversationTurns(d) {
			rows = append(rows, row{key: rowKey{session: s.Key, turn: turnKey(t, i)}, view: v, turn: t})
		}
	}
	for _, review := range group.reviews {
		if review.child.Key != "" {
			continue
		}
		task := review.task
		r := row{key: rowKey{task: task.ID}, session: model.Session{Engine: task.Engine, Machine: task.Machine}}
		if task.Child == nil {
			r.acceptID, r.note = task.ID, "等待接手"
		} else {
			r.note = "正在同步对话…"
		}
		rows = append(rows, r)
	}
	a.conversationList(c, "", len(rows), func(i int) any {
		return rows[i].key
	}, func(i int) {
		r := rows[i]
		if r.turn != nil {
			a.turn(c, r.view, r.turn)
			return
		}
		a.reviewDivider(c, r.session, r.note, r.acceptID)
	})
}

func (a *App) reviewDivider(c *ui.Context, s model.Session, note, acceptID string) {
	t := c.Theme()
	ui.Row(c).FillWidth().MaxWidth(conversationWidth).AlignSelf(ui.Center).
		Gap(8).AlignItems(ui.Center).Children(func() {
		if s.Engine != "" {
			engineAvatar(c, s.Engine, 14)
			label := engineLabel(s.Engine)
			if s.Machine != "" {
				label += " · " + s.Machine
			}
			ui.Text(c, label).FontSize(11).TextColor(t.TextMuted).SingleLine().Tooltip(s.Title)
		}
		if note != "" {
			ui.Text(c, note).FontSize(11).TextColor(t.TextMuted).SingleLine().Tooltip(note)
		}
		ui.Row(c).Grow(1).Height(1).Background(t.Border)
		if acceptID != "" && ui.Button(c, "接手").Clicked() {
			a.startReview(acceptID)
		}
	})
}

func (a *App) reviewTranscript(s model.Session) (*model.Detail, *markdown.Options, string) {
	const loading = "正在读取对话…"
	feed := a.conversationFeed
	if s.Key == a.selected && (feed == nil || feed.key != s.Key || !feed.hasEarlier) {
		if a.detail == nil && a.detailErr != "" {
			return nil, nil, a.detailErr
		}
		if a.detail == nil {
			return nil, nil, loading
		}
		return a.detail, &a.md, ""
	}
	if a.reviews.histories == nil {
		a.reviews.histories = make(map[string]*reviewHistory)
	}
	h := a.reviews.histories[s.Key]
	if h == nil || !h.updated.Equal(s.Updated) || h.status != s.Status {
		next := &reviewHistory{updated: s.Updated, status: s.Status, detail: a.details[s.Key]}
		if h != nil {
			next.detail = h.detail
		}
		h = next
		a.reviews.histories[s.Key] = h
		a.configureMarkdownFor(&h.md, s)
		load := func() {
			ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
			defer cancel()
			events, err := a.src.Events(ctx, s.Key)
			a.onMain(func() {
				if a.reviews.histories[s.Key] != next {
					return
				}
				if err != nil {
					next.err = err.Error()
				} else {
					d := present.Detail(s, events)
					preserveOpen(next.detail, d)
					next.detail = d
					if e, ok := a.echo[s.Key]; ok && echoLanded(e, events) {
						delete(a.echo, s.Key)
					}
				}
				if a.win != nil {
					a.win.Invalidate()
				}
			})
		}
		if a.win == nil {
			load()
		} else {
			go load()
		}
	}
	if h.detail == nil && h.err == "" {
		return nil, nil, loading
	}
	h.md.Theme = a.md.Theme
	return h.detail, &h.md, h.err
}
