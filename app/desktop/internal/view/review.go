package view

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

type reviewSource interface {
	LastReviewer() source.Reviewer
	SetLastReviewer(source.Reviewer) error
	Review(context.Context, daemonapi.ReviewAction) (daemonapi.ReviewResult, error)
}
type reviewState struct {
	timeline               *reviewTimeline
	jump                   *reviewJump
	picker                 *reviewPicker
	tasks                  []handoff.Task
	form                   *handoff.ReviewScope
	key, machine, engine   string
	model, effort          string
	catalogs               map[string]*reviewCatalog
	busy                   bool
	launch                 *reviewLaunch
	overview               store.Ref
	histories              map[string]*reviewHistory
	create                 *linkedCreateForm
	draftOwner             string
	recipients             map[reviewRecipientKey]store.Ref
	openHandoff            *handoffNavigation
	handoffFrom, handoffTo string
}

type handoffNavigation struct {
	id, origin, source string
}

type reviewRecipientKey struct {
	task   store.Ref
	engine string
}

type reviewLaunch struct {
	id, draftKey, draft string
	quotes              []draftQuote
}

type linkedCreateForm struct {
	source           model.Session
	engine           string
	model            string
	effort           string
	machine          string
	useWorktree      bool
	worktree         string
	groupWorktree    string
	hasGroupWorktree bool
	draft            string
	scope            *handoff.ReviewScope
	scanning         bool
	err              string
	handoff          bool
	recipient        string
	origin           string
	launchID         string
	sendID           imageSendIdentity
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
		res, e := src.Review(context.Background(), daemonapi.ReviewAction{Action: "watch", After: after})
		if e != nil || res.Feed == nil {
			after = ""
			time.Sleep(5 * time.Second)
			continue
		}
		if res.Feed.Tasks != nil {
			a.onMain(func() {
				a.reviews.tasks = res.Feed.Tasks
				if a.board != nil {
					a.board.at = time.Time{}
				}
				a.openSyncedHandoff()
				a.invalidate()
			})
		}
		after = res.Feed.Revision
	}
}
func (a *App) reviewAction(p daemonapi.ReviewAction, done func(daemonapi.ReviewResult)) {
	src, ok := a.src.(reviewSource)
	if !ok || a.reviews.busy {
		return
	}
	owner := a.selected
	a.reviews.busy = true
	a.sendErr = ""
	a.background(func() {
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		res, e := src.Review(ctx, p)
		a.onMain(func() {
			a.reviews.busy = false
			if e != nil {
				if a.selected == owner {
					a.sendErr = e.Error()
				}
			} else {
				done(res)
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	})
}
func (a *App) reviewCLI(c *ui.Context, s model.Session) {
	st := &a.reviews
	groups, members := a.reviewGroups()
	root := members[s.Key]
	group := groups[root]
	current := s.Engine
	creating := st.key == s.Key
	if creating {
		current = st.engine
	}
	list, ready := a.sessionCatalog(s)
	if creating {
		if cat := st.catalogs[st.machine]; cat != nil {
			list, ready = cat.engines, !cat.loading
		}
	}
	spec := composerCLISpec(list, ready, current)
	for i := range spec.sections[0].options {
		opt := &spec.sections[0].options[i]
		if group != nil {
			if target := a.reviewRecipient(root, group, s, opt.value); target.Key != "" {
				opt.note, opt.disabled = "续聊已有会话", false
			} else if !opt.disabled {
				opt.note = "新建关联会话"
			}
		}
	}
	if group != nil {
		var sessions []pickOption
		for _, candidate := range group.sessions {
			if candidate.Engine == current && (!candidate.Archived || candidate.Key == s.Key) {
				sessions = append(sessions, pickOption{
					label: "续聊 " + reviewRecipientLabel(candidate), value: "session:" + candidate.Key,
					note: a.reviewRecipientLocation(candidate, group), tip: candidate.CWD,
					engine: candidate.Engine, checked: !creating && candidate.Key == s.Key,
				})
			}
		}
		if len(sessions) > 0 {
			spec.sections = append([]pickSection{{title: "当前任务的会话", options: sessions}}, spec.sections...)
		}
	}
	if !creating {
		spec.actions = []pickAction{{label: "＋ 新建 " + engineLabel(current) + " 关联会话", run: func() { a.scanReview(s, s.Engine) }}}
	}
	// The chip carries the engine's icon and the agent's name under the same
	// "CLI · " label the compact form uses, so the two read alike; with a
	// group the value names the recipient instead.
	label := "CLI · " + engineLabel(current)
	if group != nil && !creating {
		label = "发给 " + reviewRecipientLabel(s)
	}
	a.pickChip(c, "composer-cli", label, "选择此条消息的接收者", spec, func(id string) {
		if st.busy {
			return
		}
		if key, ok := strings.CutPrefix(id, "session:"); ok && group != nil {
			for _, candidate := range group.sessions {
				if candidate.Key == key {
					a.selectReviewRecipient(root, candidate)
					return
				}
			}
			return
		}
		if target := a.reviewRecipient(root, group, s, id); target.Key != "" {
			a.selectReviewRecipient(root, target)
			return
		}
		if creating {
			if st.engine != id {
				st.engine, st.model, st.effort = id, "", ""
			}
			return
		}
		a.scanReview(s, id)
	})
}

func (a *App) reviewRecipient(root store.Ref, group *reviewGroup, current model.Session, engineID string) model.Session {
	if current.Engine == engineID {
		return current
	}
	var target model.Session
	if group == nil {
		return target
	}
	last := a.reviews.recipients[reviewRecipientKey{root, engineID}]
	for _, candidate := range group.sessions {
		if candidate.Engine != engineID || candidate.Archived {
			continue
		}
		if reviewRecipientRef(candidate) == last {
			return candidate
		}
		if target.Key == "" || candidate.Updated.After(target.Updated) {
			target = candidate
		}
	}
	return target
}

func reviewRecipientRef(s model.Session) store.Ref {
	id := s.NativeID
	if id == "" {
		id = s.Key
	}
	return reviewRef(s, id)
}

func (a *App) selectReviewRecipient(root store.Ref, target model.Session) {
	st := &a.reviews
	a.closeReviewComposer()
	if root.NativeID != "" {
		if st.recipients == nil {
			st.recipients = make(map[reviewRecipientKey]store.Ref)
		}
		if current, ok := a.session(a.selected); ok {
			st.recipients[reviewRecipientKey{root, current.Engine}] = reviewRecipientRef(current)
		}
		st.recipients[reviewRecipientKey{root, target.Engine}] = reviewRecipientRef(target)
	}
	if target.Key == a.selected {
		return
	}
	histories := st.histories
	create := st.create
	followEnd, scrollToLast := a.chat.FollowEnd, a.scrollToLast
	a.completions.target = source.TurnCompletion{}
	a.openSessionWithDraft(target.Key, true)
	st.overview, st.histories, st.create = root, histories, create
	a.chat.FollowEnd, a.scrollToLast = followEnd, scrollToLast
}

func (a *App) closeReviewComposer() {
	a.reviews.key, a.reviews.form, a.reviews.launch = "", nil, nil
	a.sendErr = ""
}

func (a *App) scanReview(s model.Session, target string) {
	st := &a.reviews
	if st.busy {
		return
	}
	st.key, st.engine, st.machine, st.form = s.Key, target, s.Machine, nil
	st.launch = nil
	st.model, st.effort = "", ""
	st.catalogs = make(map[string]*reviewCatalog)
	a.sendErr = ""
	a.reviewAction(daemonapi.ReviewAction{Action: "scan", Key: s.Key, Request: handoff.Request{UseWorkspace: true}}, func(res daemonapi.ReviewResult) {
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

func (a *App) sessionCatalog(s model.Session) ([]source.EngineInfo, bool) {
	if !s.Remote {
		a.loadEngines()
		return a.engines, a.enginesLoaded
	}
	if a.remoteMachine != s.Machine || a.remoteCatalog == nil {
		a.remoteMachine = s.Machine
		a.remoteCatalog = &reviewCatalog{loading: true}
		a.fetchCatalog(s.Machine, a.remoteCatalog)
	}
	return a.remoteCatalog.engines, !a.remoteCatalog.loading
}

func (a *App) loadReviewCatalog(machine string) {
	catalog := &reviewCatalog{loading: true}
	a.reviews.catalogs[machine] = catalog
	a.fetchCatalog(machine, catalog)
}
func (a *App) fetchCatalog(machine string, catalog *reviewCatalog) {
	a.watching.Add(1)
	a.background(func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		items, err := a.src.EnginesFor(ctx, machine)
		a.onMain(func() {
			catalog.engines, catalog.err, catalog.loading = items, err, false
			if a.win != nil && (a.reviews.catalogs[a.reviews.machine] == catalog || a.remoteCatalog == catalog) {
				a.win.Invalidate()
			}
		})
	})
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
				a.startModelChip(c, "review-model", info, &st.model, true)
			}
			a.startEffortChip(c, "review-effort", info.Efforts, &st.effort, true)
			return
		}
	}
}

func (a *App) reviewForm(c *ui.Context, s model.Session) {
	st := &a.reviews
	if st.key != s.Key {
		return
	}
	t := c.Theme()
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Padding(7, 9).Radius(7).
		Background(t.SurfaceHover).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, "新建 "+engineLabel(st.engine)+" 关联会话").FontSize(12).FontWeight(600)
			location := "沿用当前目录"
			if st.machine != s.Machine {
				location = "使用目标工作区目录"
			}
			if st.machine != "" {
				location += " · " + st.machine
			}
			if st.form != nil && st.form.SourceRevision != nil && st.form.SourceRevision.Branch != "" {
				location += " · " + st.form.SourceRevision.Branch
			}
			ui.Text(c, location).FontSize(10.5).SingleLine().TextColor(t.TextMuted)
		})
		if iconAction(c, backMark, "返回续聊", "返回续聊").Disabled(st.busy).Clicked() {
			a.closeReviewComposer()
		}
	})
	if st.form == nil {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if st.busy {
				ui.Text(c, "正在读取会话目录…").FontSize(11)
				return
			}
			if ui.Button(c, "重新读取会话目录").Clicked() {
				a.scanReview(s, st.engine)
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
	if len(machines) > 1 {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			a.reviewMachine(c, machines)
		})
	}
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
	if st.launch != nil {
		a.launchReview(st.launch)
		return true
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
	quotes := slices.Clone(a.quotes)
	scope, draftKey := st.form, a.composerDraftKey()
	req := handoff.Request{
		UseWorkspace: true, Machine: st.machine, Engine: st.engine, Instruction: composeMessage(quotes, draft),
		Model: st.model, Effort: st.effort, SourceRevision: st.form.SourceRevision,
	}
	a.reviewAction(daemonapi.ReviewAction{Action: "publish", Key: s.Key, Request: req}, func(res daemonapi.ReviewResult) {
		if res.Record == nil {
			return
		}
		launch := &reviewLaunch{id: res.Record.ID, draftKey: draftKey, draft: draft, quotes: quotes}
		if st.key == s.Key && st.form == scope {
			st.launch = launch
		}
		a.launchReview(launch)
	})
	return true
}

func (a *App) launchReview(launch *reviewLaunch) {
	a.reviewAction(daemonapi.ReviewAction{Action: "start", ID: launch.id}, func(daemonapi.ReviewResult) {
		if a.reviews.launch == launch {
			a.closeReviewComposer()
		}
		if a.composerDraftKey() == launch.draftKey {
			if a.draft == launch.draft && slices.Equal(a.quotes, launch.quotes) {
				a.draft, a.quotes = "", nil
			}
		} else if a.drafts[launch.draftKey] == launch.draft && slices.Equal(a.quoteDrafts[launch.draftKey], launch.quotes) {
			delete(a.drafts, launch.draftKey)
			delete(a.quoteDrafts, launch.draftKey)
		}
		a.receipt = "接手会话已创建"
	})
}
func (a *App) startReview(id string) {
	a.reviewAction(daemonapi.ReviewAction{Action: "start", ID: id}, func(daemonapi.ReviewResult) { a.receipt = "接手会话已创建" })
}
func (a *App) reviewOverviewHeader(c *ui.Context) {
	t := c.Theme()
	ref := a.reviews.overview
	groups, _ := a.reviewGroups()
	group := groups[ref]
	if group == nil || len(group.sessions) == 0 {
		a.header(c)
		return
	}
	main := group.source
	if main.Key == "" {
		main = group.sessions[0]
	}
	title := strings.TrimSpace(main.Title)
	if title == "" {
		title = "任务总览"
	}
	state, color := reviewGroupStatus(group.sessions, t)
	ui.Column(c).Padding(22, 32, 16, 32).Gap(10).Children(func() {
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			if main.Engine != "" {
				engineAvatar(c, main.Engine, 28)
			}
			ui.Text(c, title).FontSize(20).FontWeight(700).LetterSpacing(-0.3).
				SingleLine().Grow(1)
			badge(c, state, color, tint(color, 0.12))
		})
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			a.sessionWorkspaceLine(c, main)
			if main.Workspace != "" {
				ui.Text(c, main.Workspace).FontSize(11.5).TextColor(t.TextMuted)
			}
			if main.Machine != "" {
				ui.Text(c, main.Machine).FontSize(11.5).TextColor(t.TextMuted)
			}
			ui.Text(c, fmt.Sprintf("%d 个关联会话", len(group.sessions))).FontSize(11.5).TextColor(t.TextMuted)
			if wt := reviewGroupWorktree(group); wt != "" {
				badge(c, "分支 · "+wt, t.Accent, tint(t.Accent, 0.12))
			}
		})
	})
}

func reviewGroupWorktree(group *reviewGroup) string {
	if group == nil {
		return ""
	}
	for _, rev := range group.reviews {
		if wt := strings.TrimSpace(rev.task.Worktree); wt != "" {
			return wt
		}
	}
	for _, s := range group.sessions {
		if wt := managedWorktreeBranchFromCWD(s.CWD); wt != "" {
			return wt
		}
	}
	return ""
}

func managedWorktreeBranchFromCWD(cwd string) string {
	clean := filepath.ToSlash(filepath.Clean(strings.TrimSpace(cwd)))
	idx := strings.Index(clean, "/worktrees/")
	if idx < 0 {
		return ""
	}
	rest := strings.TrimPrefix(clean[idx+len("/worktrees/"):], "/")
	parts := strings.Split(rest, "/")
	if len(parts) >= 2 && parts[1] != "" {
		return parts[1]
	}
	return ""
}

func deterministicTaskWorktree(root store.Ref, fallbackKey string) string {
	seed := root.String()
	if root.NativeID == "" {
		seed = fallbackKey
	}
	sum := sha256.Sum256([]byte(seed))
	return "task-" + hex.EncodeToString(sum[:4])
}

func (a *App) taskGroupWorktree(source model.Session) (branch string, existing bool) {
	groups, membership := a.reviewGroups()
	if root, ok := membership[source.Key]; ok {
		if g := groups[root]; g != nil {
			if wt := reviewGroupWorktree(g); wt != "" {
				return wt, true
			}
			return deterministicTaskWorktree(root, source.Key), false
		}
	}
	if wt := managedWorktreeBranchFromCWD(source.CWD); wt != "" {
		return wt, true
	}
	return deterministicTaskWorktree(reviewRef(source, source.NativeID), source.Key), false
}

func reviewRecipientLabel(s model.Session) string {
	base := engineLabel(s.Engine)
	if title := oneLine(s.Title, 26); title != "" {
		return base + " · " + title
	}
	return base
}

func (a *App) reviewRecipientLocation(s model.Session, group *reviewGroup) string {
	branch := managedWorktreeBranchFromCWD(s.CWD)
	if g := a.composerGit; !s.Remote && g != nil && g.dir == localWorkingDir(s.CWD) && g.branch != "" {
		branch = g.branch
	}
	if branch == "" {
		for _, rev := range group.reviews {
			switch {
			case rev.child.Key == s.Key && rev.task.Worktree != "":
				branch = rev.task.Worktree
			case reviewRef(s, s.NativeID) == rev.task.Source && rev.task.SourceRevision != nil:
				branch = rev.task.SourceRevision.Branch
			}
		}
	}
	if branch != "" && s.Machine != "" {
		return s.Machine + " · " + branch
	}
	return s.Machine + branch
}

func (a *App) openLinkedCreate(source model.Session, targetEngine, draft string) {
	a.openLinkedForm(source, targetEngine, draft, false)
}

func (a *App) openLinkedForm(source model.Session, targetEngine, draft string, handingOff bool) {
	if source.Key == "" {
		return
	}
	if targetEngine == "" {
		targetEngine = source.Engine
	}
	modelChoice, effortChoice := "", ""
	if targetEngine == source.Engine {
		modelChoice, effortChoice = source.Model, source.Effort
	}
	groupWT, hasGroupWT := a.taskGroupWorktree(source)
	form := &linkedCreateForm{
		source:           source,
		engine:           targetEngine,
		model:            modelChoice,
		effort:           effortChoice,
		machine:          source.Machine,
		useWorktree:      hasGroupWT,
		worktree:         groupWT,
		groupWorktree:    groupWT,
		hasGroupWorktree: hasGroupWT,
		draft:            draft,
		handoff:          handingOff,
		origin:           a.selected,
	}
	a.reviews.create = form
	a.sendErr = ""
	if a.reviews.catalogs == nil {
		a.reviews.catalogs = make(map[string]*reviewCatalog)
	}
	if form.handoff {
		for _, peer := range a.relatedRecipients(form.source) {
			if !a.machineOffline(peer.Machine) {
				a.selectHandoffRecipient(form, peer)
				break
			}
		}
	}
	if form.machine != "" && a.reviews.catalogs[form.machine] == nil {
		a.loadReviewCatalog(form.machine)
	}
	a.scanLinkedForm(form)
}

func (a *App) scanLinkedForm(form *linkedCreateForm) {
	src, ok := a.src.(reviewSource)
	if !ok {
		form.err = "本机服务不支持工作区交接"
		return
	}
	form.scanning, form.err, form.scope = true, "", nil
	a.background(func() {
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		res, err := src.Review(ctx, daemonapi.ReviewAction{
			Action: "scan", Key: form.source.Key, Request: handoff.Request{UseWorkspace: true},
		})
		a.onMain(func() {
			if a.reviews.create != form {
				return
			}
			form.scanning = false
			if err != nil {
				form.err = "读取会话目录失败：" + err.Error()
				return
			}
			if res.Scope == nil {
				form.err = "读取会话目录失败：未返回目录信息"
				return
			}
			form.scope = res.Scope
			if form.scope.Group == "" && form.recipient == "" {
				form.machine = form.source.Machine
			}
			if res.Scope.Worktree != "" && !form.hasGroupWorktree {
				form.useWorktree = true
				form.hasGroupWorktree = true
				form.groupWorktree = res.Scope.Worktree
				form.worktree = res.Scope.Worktree
			}
			if form.machine == "" && len(res.Scope.Targets) > 0 {
				form.machine = res.Scope.Targets[0].Machine
			}
			if form.machine != "" && a.reviews.catalogs[form.machine] == nil {
				a.loadReviewCatalog(form.machine)
			}
		})
	})
}

func (a *App) sourceLastUserTurn(s model.Session) (prompt, turnID string) {
	var d *model.Detail
	if s.Key == a.selected && a.detail != nil {
		d = a.detail
	} else if h := a.reviews.histories[s.Key]; h != nil && h.detail != nil {
		d = h.detail
	} else if cached := a.details[s.Key]; cached != nil {
		d = cached
	}
	if d == nil {
		return "", ""
	}
	for i := len(d.Turns) - 1; i >= 0; i-- {
		turn := d.Turns[i]
		for j := len(turn.Blocks) - 1; j >= 0; j-- {
			b := turn.Blocks[j]
			if b.Kind == model.BlockUser && strings.TrimSpace(b.Text) != "" {
				if decode := engine.Messages(s.Engine).DecodeReply; decode != nil {
					if reply, ok := decode(b.Text); ok {
						return reply, turn.ID
					}
				}
				return strings.TrimSpace(b.Text), turn.ID
			}
		}
	}
	return "", ""
}

func (a *App) submitLinkedCreate(form *linkedCreateForm) {
	if form == nil || a.reviews.busy {
		return
	}
	if form.launchID != "" {
		a.launchLinkedForm(form)
		return
	}
	prompt := strings.TrimSpace(form.draft)
	if prompt == "" {
		form.err = "输入任务或问题"
		return
	}
	if a.machineOffline(form.machine) {
		form.err = form.machine + " 已离线，草稿已保留。"
		return
	}
	if form.recipient != "" {
		a.sendExistingHandoff(form, prompt)
		return
	}
	if form.scanning {
		return
	}
	if form.scope == nil {
		form.err = "请先读取来源会话目录。"
		return
	}
	if !form.hasTarget() {
		form.err = "请先配置目标环境的工作空间目录。"
		return
	}
	_, sourceTurnID := a.sourceLastUserTurn(form.source)
	worktree := ""
	if form.useWorktree && form.worktreeAvailable() {
		worktree = strings.TrimSpace(form.worktree)
		if worktree == "" {
			worktree = form.groupWorktree
		}
		if worktree == "" {
			worktree = defaultWorktreeName(form.engine)
		}
	}
	req := handoff.Request{
		UseWorkspace: true,
		Machine:      form.machine,
		Engine:       form.engine,
		Model:        form.model,
		Effort:       form.effort,
		Instruction:  prompt,
		SourceTurnID: sourceTurnID,
		Worktree:     worktree,
	}
	if form.scope != nil {
		req.SourceRevision = form.scope.SourceRevision
	}
	form.err = ""
	a.reviewAction(daemonapi.ReviewAction{Action: "publish", Key: form.source.Key, Request: req}, func(res daemonapi.ReviewResult) {
		if res.Record == nil {
			form.err = "未收到创建记录。"
			return
		}
		form.launchID = res.Record.ID
		a.launchLinkedForm(form)
	})
}

func (a *App) launchLinkedForm(form *linkedCreateForm) {
	a.reviewAction(daemonapi.ReviewAction{Action: "start", ID: form.launchID}, func(daemonapi.ReviewResult) {
		if a.reviews.create == form {
			a.reviews.create = nil
			if form.handoff {
				a.reviews.openHandoff = &handoffNavigation{id: form.launchID, origin: form.origin, source: form.source.Key}
				a.openSyncedHandoff()
			}
		}
		if form.handoff {
			a.receipt = "交接说明已发送"
		} else {
			a.receipt = "关联对话已创建"
		}
	})
}

func (form *linkedCreateForm) targetWorkspace() store.WorkspaceRef {
	var found store.WorkspaceRef
	if form.scope != nil {
		for _, member := range form.scope.Targets {
			if member.Machine != form.machine {
				continue
			}
			if member.Key == form.source.WorkspaceID {
				return member
			}
			if found.Key == "" {
				found = member
			}
		}
	}
	return found
}

func (form *linkedCreateForm) hasTarget() bool {
	target := form.targetWorkspace()
	return target.Key != "" || (target.Machine == form.source.Machine && target.Path != "")
}

func (form *linkedCreateForm) worktreeAvailable() bool {
	if form.scope == nil || form.targetWorkspace().Key == "" {
		return false
	}
	hasGit := form.scope.SourceRevision != nil
	if form.machine == form.source.Machine {
		return hasGit || !form.source.Remote && isGitRepositoryDir(form.source.CWD)
	}
	if !hasGit {
		return false
	}
	source, target := form.source.WorkspaceID, form.targetWorkspace().Key
	return target != "" && (target == source || store.WorkspaceRepo(source) != "" && store.WorkspaceRepo(source) == store.WorkspaceRepo(target))
}

func (a *App) linkedDestination(c *ui.Context, form *linkedCreateForm) {
	workspace, path := form.source.Workspace, form.source.CWD
	if recipient, ok := a.session(form.recipient); ok {
		workspace, path = recipient.Workspace, recipient.CWD
	} else if form.machine != form.source.Machine {
		target := form.targetWorkspace()
		workspace, path = target.Name, strings.Join(target.AllPaths(), "\n")
		if workspace == "" {
			workspace = target.Key
		}
	}
	group := form.source.WorkspaceGroup
	if group == "" {
		group = workspace
	}
	if group == "" {
		group = form.source.Workspace
	}
	if group == "" && path != "" {
		group = baseName(path)
	}
	if group == "" {
		group = "待选择"
	}
	machine := form.machine
	if machine == "" {
		machine = "本机"
	}
	location := "目标 · " + machine + " · " + group
	if form.recipient == "" && form.machine == form.source.Machine && (!form.useWorktree || !form.worktreeAvailable()) && path != "" {
		location = "目标 · " + machine + " · " + path
	} else if workspace != "" && workspace != group {
		location += " · " + workspace
	}
	ui.Text(c, location).FontSize(11).TextColor(c.Theme().TextMuted).SingleLine().Tooltip(path)
}

func (a *App) linkedCreateFormView(c *ui.Context) {
	form := a.reviews.create
	if form == nil {
		return
	}
	t := c.Theme()
	title, submit, placeholder := "新建关联对话", "创建并发送", "写下新对话的第一条消息"
	if form.handoff {
		title, placeholder = "交接任务", "说明当前进展和下一步"
	}
	if form.recipient != "" {
		submit = "发送交接说明"
	}
	ui.Column(c).FillWidth().MaxWidth(a.chatWidth()).AlignSelf(ui.Center).
		Padding(12, 16).Gap(10).Radius(10).Border(1, t.Border).Background(t.Surface).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Text(c, title).FontSize(13).FontWeight(650)
			ui.Spacer(c)
			if iconAction(c, xMark, "关闭", "关闭关联对话面板").Disabled(a.reviews.busy).Clicked() {
				a.reviews.create = nil
			}
		})
		sourceLabel := strings.TrimSpace(form.source.Title)
		if sourceLabel == "" {
			sourceLabel = engineLabel(form.source.Engine)
		}
		ui.Text(c, "来源会话 · "+sourceLabel).FontSize(11).TextColor(t.TextMuted).SingleLine()
		a.linkedDestination(c, form)
		if a.reviews.busy {
			progress := "正在创建关联对话…"
			switch {
			case form.launchID != "":
				progress = "正在启动目标对话并发送…"
			case form.recipient != "":
				progress = "正在发送交接说明…"
			}
			ui.Text(c, progress).FontSize(11).TextColor(t.TextMuted)
			return
		}
		if form.launchID != "" {
			ui.Text(c, "已有创建记录，重试将继续启动同一条对话。").FontSize(11).TextColor(t.TextMuted)
			if a.sendErr != "" {
				ui.Text(c, a.sendErr).FontSize(11).TextColor(t.Danger).MaxLines(2)
			}
			if ui.PrimaryButton(c, "继续启动").Disabled(a.reviews.busy).Clicked() {
				a.launchLinkedForm(form)
			}
			return
		}
		ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
			if form.handoff {
				a.handoffRecipientPicker(c, form)
			}
			if form.recipient == "" {
				a.linkedEnvironmentPicker(c, form)
			}
		})
		if form.recipient == "" {
			if form.scope != nil && !form.hasTarget() {
				ui.Text(c, form.machine+" 尚未映射到这个工作空间。").FontSize(11).TextColor(t.TextMuted)
				if form.scope.Group != "" && ui.Button(c, "配置目录映射").Clicked() {
					a.openHandoffMapping(form)
				}
			} else {
				a.linkedNewSessionOptions(c, form)
			}
		}

		input := ui.TextArea(c, &form.draft).Lines(2, 6).Placeholder(placeholder).FillWidth().Padding(composerTextPad)
		a.markdownInput(c, input, &form.draft)

		if form.err != "" {
			ui.Text(c, form.err).FontSize(11).TextColor(t.Danger).SingleLine().Tooltip(form.err)
		} else if a.sendErr != "" {
			ui.Text(c, a.sendErr).FontSize(11).TextColor(t.Danger).MaxLines(2).Tooltip(a.sendErr)
		} else if a.machineOffline(form.machine) {
			ui.Text(c, form.machine+" 已离线，草稿已保留。").FontSize(11).TextColor(t.TextMuted)
		} else if form.scanning && form.recipient == "" {
			ui.Text(c, "正在读取会话目录…").FontSize(11).TextColor(t.TextMuted)
		}

		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			if ui.Button(c, "带入这轮任务").Disabled(form.scanning).Clicked() {
				if prompt, _ := a.sourceLastUserTurn(form.source); prompt != "" {
					form.draft = prompt
				}
			}
			ui.Spacer(c)
			unavailable := form.recipient == "" && (form.scope == nil || form.scanning || !form.hasTarget())
			if ui.PrimaryButton(c, submit).Disabled(unavailable || a.machineOffline(form.machine) || strings.TrimSpace(form.draft) == "").Clicked() {
				a.submitLinkedCreate(form)
			}
		})
	})
}

func (a *App) linkedEnvironmentPicker(c *ui.Context, form *linkedCreateForm) {
	if form.scope == nil || form.scope.Group == "" {
		return
	}
	mapped := map[string]bool{}
	var machines []string
	for _, member := range form.scope.Targets {
		if !mapped[member.Machine] {
			machines = append(machines, member.Machine)
			mapped[member.Machine] = true
		}
	}
	for _, machine := range a.machines {
		if machine.Name != "" && !slices.Contains(machines, machine.Name) {
			machines = append(machines, machine.Name)
		}
	}
	var options []pickOption
	for _, name := range machines {
		note := ""
		if !mapped[name] {
			note = "未映射目录"
		} else if a.machineOffline(name) {
			note = "离线"
		}
		options = append(options, pickOption{label: name, value: name, note: note, checked: name == form.machine})
	}
	if len(options) == 0 {
		return
	}
	a.pickChip(c, "linked-machine", "环境 · "+form.machine, "选择目标环境",
		pickSpec{min: 160, max: 250, sections: []pickSection{{options: options}}}, func(machine string) {
			if machine == form.machine {
				return
			}
			form.machine, form.model, form.effort, form.err = machine, "", "", ""
			if mapped[machine] && a.reviews.catalogs[machine] == nil {
				a.loadReviewCatalog(machine)
			}
		})
}

func (a *App) linkedNewSessionOptions(c *ui.Context, form *linkedCreateForm) {
	t := c.Theme()
	ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
		var engineOpts []pickOption
		for _, id := range engine.IDs() {
			engineOpts = append(engineOpts, pickOption{label: engineLabel(id), value: id, checked: id == form.engine})
		}
		a.pickChip(c, "linked-engine", "CLI · "+engineLabel(form.engine), "选择新会话的 CLI",
			pickSpec{min: 140, sections: []pickSection{{options: engineOpts}}}, func(id string) {
				if id == form.engine {
					return
				}
				form.engine = id
				form.recipient = ""
				if id == form.source.Engine {
					form.model, form.effort = form.source.Model, form.source.Effort
				} else {
					form.model, form.effort = "", ""
				}
			})

		if catalog := a.reviews.catalogs[form.machine]; catalog != nil && !catalog.loading && catalog.err == nil {
			for _, info := range catalog.engines {
				if info.ID == form.engine {
					if len(info.Models) > 0 {
						a.startModelChip(c, "linked-model", info, &form.model, false)
					}
					a.startEffortChip(c, "linked-effort", info.Efforts, &form.effort, false)
					break
				}
			}
		}

	})
	if form.worktreeAvailable() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			sharedLabel := "共用当前目录"
			if form.machine != form.source.Machine {
				sharedLabel = "使用目标工作区目录"
			}
			dirModeLabel := sharedLabel
			if form.useWorktree {
				dirModeLabel = "任务组共享 Worktree"
			}
			opts := []pickOption{
				{label: "任务组共享 Worktree（保证同分支）", value: "worktree", checked: form.useWorktree},
				{label: sharedLabel, value: "shared", checked: !form.useWorktree},
			}
			a.pickChip(c, "linked-dir-mode", dirModeLabel, "选择目录与分支隔离模式",
				pickSpec{min: 190, sections: []pickSection{{options: opts}}}, func(v string) {
					form.useWorktree = v == "worktree"
					if form.useWorktree && strings.TrimSpace(form.worktree) == "" {
						form.worktree = form.groupWorktree
					}
				})
			if form.useWorktree {
				ui.TextInput(c, &form.worktree).Placeholder("分支 / Worktree 名称（默认同任务组共享）").Grow(1)
			}
		})
		if form.hasGroupWorktree && form.useWorktree {
			ui.Text(c, "当前关联会话组已绑定分支 "+form.groupWorktree+"，新建会话将复用同一 Worktree").
				FontSize(10.5).TextColor(t.TextMuted).SingleLine()
		}
	}

}

func (a *App) reviewOverview(c *ui.Context) {
	ref := a.reviews.overview
	groups, _ := a.reviewGroups()
	group := groups[ref]
	if group == nil || len(group.sessions) == 0 {
		ui.Text(c, "任务总览暂不可用")
		return
	}
	main := group.source
	if main.Key == "" {
		main = group.sessions[0]
	}
	if !a.isReadingPaper() {
		ui.Row(c).Padding(8, 14).Gap(12).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "任务总览")
			if ui.PrimaryButton(c, "＋ 新建关联会话").Padding(4, 10).FontSize(11.5).Clicked() {
				if a.reviews.create != nil {
					a.reviews.create = nil
				} else {
					a.openLinkedCreate(main, main.Engine, "")
				}
			}
		})
		if a.reviews.create != nil {
			ui.Column(c).FillWidth().Padding(8, 14).Children(func() {
				a.linkedCreateFormView(c)
			})
		}
	}

	type rowKey struct {
		session, task string
		turn          any
	}
	type row struct {
		key      rowKey
		session  model.Session
		view     transcriptView
		turn     *model.Turn
		pending  *pendingSend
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
		for _, p := range a.pendings(s.Key) {
			rows = append(rows, row{key: rowKey{session: s.Key, turn: p.rowKey()}, pending: &p})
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
	}, func(i int) bool {
		return rows[i].pending != nil
	}, func(i int) {
		r := rows[i]
		if r.pending != nil {
			a.queuedRow(c, *r.pending)
			return
		}
		if r.turn != nil {
			a.turn(c, r.view, r.turn)
			return
		}
		a.reviewDivider(c, r.session, r.note, r.acceptID)
	})
}

func (a *App) reviewDivider(c *ui.Context, s model.Session, note, acceptID string) {
	t := c.Theme()
	ui.Row(c).FillWidth().MaxWidth(a.chatWidth()).AlignSelf(ui.Center).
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
					a.dropStartedPending(d, events)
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

// Active includes sessions waiting for a reply. Count by turn outcome so
// a stopped or unknown session never turns the whole task green.
func reviewGroupStatus(sessions []model.Session, t *ui.Theme) (string, ui.Color) {
	var waiting, running, failed, other int
	var reason string
	for _, s := range sessions {
		switch label := agentStateLabel(s); label {
		case "待回答":
			waiting++
		case "运行中":
			running++
		case "失败":
			failed++
		case "已完成":
		default:
			if label == "" {
				label = "状态未知"
			}
			if other == 0 {
				reason = label
			} else if label != reason {
				reason = "未完成"
			}
			other++
		}
	}
	if waiting+failed+other == 0 {
		if running > 0 {
			return fmt.Sprintf("%d 个会话运行中", running), t.Warning
		}
		return "已完成", t.TextMuted
	}
	var parts []string
	for _, kind := range []struct {
		count int
		name  string
	}{{waiting, "待回答"}, {running, "运行中"}, {failed, "失败"}, {other, reason}} {
		if kind.count > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", kind.count, kind.name))
		}
	}
	color := t.Warning
	if failed > 0 {
		color = t.Danger
	}
	return strings.Join(parts, " · "), color
}
