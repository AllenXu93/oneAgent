package view

import (
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/egoist/mygo/ui"
)

type reviewPicker struct {
	key, scope, peer string
	origin, reviewer *daemonapi.ReviewTarget
	source.Reviewer
}

func reviewTarget(s model.Session) *daemonapi.ReviewTarget {
	return &daemonapi.ReviewTarget{ManagedID: s.ManagedID, NativeID: s.NativeID, CWD: s.CWD}
}

func reviewCommandArgs(args string) bool {
	switch args {
	case "", "status", "stop", "resume":
		return true
	}
	name, _, _ := strings.Cut(args, " ")
	_, err := engine.Lookup(name)
	return name == "start" || err == nil
}

func (a *App) reviewChoice(s model.Session, name string) source.Reviewer {
	last := a.src.(reviewSource).LastReviewer()
	if last.Engine != "" && (name == "" || name == last.Engine) {
		return last
	}
	if name == "" || name == s.Engine {
		return source.Reviewer{Engine: s.Engine, Model: s.Model, Effort: s.Effort}
	}
	defaults := a.src.AgentDefaults("", name)
	return source.Reviewer{Engine: name, Model: defaults.Model, Effort: defaults.Effort}
}

func (a *App) slashReview(args string) {
	if a.detail == nil {
		return
	}
	if _, ok := a.src.(reviewSource); !ok || a.reviews.busy {
		a.sendErr = "评审服务暂不可用，请稍后重试"
		return
	}
	s := a.detail.Session
	a.reviews.picker = nil
	switch args {
	case "status", "stop", "resume":
		a.sendReviewControl(s, daemonapi.ReviewAction{Key: s.Key, Action: "loop-" + args})
		return
	}
	name, scope, _ := strings.Cut(args, " ")
	scope = strings.TrimSpace(scope)
	if name == "start" {
		name = ""
	} else if scope == "" {
		scope, _ = a.sourceLastUserTurn(s)
	}
	if scope == "" {
		a.sendErr = "请用 /review start <范围> 指定本次需求"
		return
	}
	p := reviewPicker{key: s.Key, origin: reviewTarget(s), scope: scope, Reviewer: a.reviewChoice(s, name)}
	if args == "" {
		a.sendErr = ""
		a.reviews.picker = &p
		a.toolbox.focusDraft = true
		a.invalidate()
		return
	}
	a.startReviewChoice(s, p)
}

func (a *App) startReviewChoice(s model.Session, p reviewPicker) {
	if a.reviews.busy || p.key != s.Key {
		return
	}
	if p.peer != "" && !slices.ContainsFunc(a.reviewPeers(s), func(peer model.Session) bool {
		return peer.Key == p.peer && peer.Engine == p.Engine && peer.Model == p.Model && peer.Effort == p.Effort
	}) {
		a.sendErr = "所选评审会话已变化，请重新选择"
		return
	}
	req := daemonapi.ReviewAction{Key: s.Key, Action: "loop-start", ReviewerKey: p.peer, SourceTarget: p.origin, ReviewerTarget: p.reviewer}
	req.Request.Engine, req.Request.Model, req.Request.Effort = p.Engine, p.Model, p.Effort
	req.Request.Instruction = p.scope
	a.reviews.picker = nil
	a.sendReviewControl(s, req)
}

func (a *App) sendReviewControl(s model.Session, p daemonapi.ReviewAction) {
	a.reviewAction(p, func(result daemonapi.ReviewResult) {
		if result.LoopStarted {
			r := source.Reviewer{Engine: p.Request.Engine, Model: p.Request.Model, Effort: p.Request.Effort}
			if err := a.src.(reviewSource).SetLastReviewer(r); err != nil && a.selected == s.Key {
				a.sendErr = "评审已启动，保存上次选择失败：" + err.Error()
			}
		}
		if a.detail != nil && a.detail.Session.Key == s.Key && a.detail.Session.ReviewStatus == s.ReviewStatus {
			a.detail.Session.ReviewStatus = result.LoopStatus
		}
	})
}

func (a *App) reviewPeers(s model.Session) []model.Session {
	groups, members := a.reviewGroups()
	var peers []model.Session
	if g := groups[members[s.Key]]; g != nil {
		for _, peer := range g.sessions {
			if peer.Key != s.Key && peer.Machine == s.Machine && !peer.Remote && peer.CWD == s.CWD && peer.ManagedID != "" && !peer.Active && !peer.Archived && peer.Status == "completed" {
				peers = append(peers, peer)
			}
		}
	}
	return peers
}

func (a *App) reviewPickerView(c *ui.Context, s model.Session) {
	p := a.reviews.picker
	if p == nil || p.key != s.Key {
		return
	}
	list, ready := a.sessionCatalog(s)
	spec := composerCLISpec(list, ready, p.Engine)
	spec.sections[0].title = "新建评审会话"
	label := "评审 · " + engineLabel(p.Engine)
	if p.peer != "" {
		label = "请重选评审会话"
	}
	peers := a.reviewPeers(s)
	existing := pickSection{title: "复用当前任务的会话"}
	for _, peer := range peers {
		if peer.Key == p.peer {
			label = reviewRecipientLabel(peer)
		}
		existing.options = append(existing.options, pickOption{label: reviewRecipientLabel(peer), note: peer.Model, engine: peer.Engine, value: "session:" + peer.Key, checked: p.peer == peer.Key})
	}
	if p.peer != "" {
		for i := range spec.sections[0].options {
			spec.sections[0].options[i].checked = false
		}
	}
	if len(existing.options) > 0 {
		spec.sections = append(spec.sections, existing)
	}
	ui.Row(c).FillWidth().Wrap().Gap(6).AlignItems(ui.Center).Children(func() {
		a.pickChip(c, "review-agent", label, "选择评审 Agent 或已有会话", spec, func(v string) {
			if key, ok := strings.CutPrefix(v, "session:"); ok {
				for _, peer := range peers {
					if peer.Key == key {
						p.peer = key
						p.reviewer = reviewTarget(peer)
						p.Reviewer = source.Reviewer{Engine: peer.Engine, Model: peer.Model, Effort: peer.Effort}
						return
					}
				}
				return
			}
			p.peer = ""
			p.reviewer = nil
			p.Reviewer = a.reviewChoice(s, v)
		})
		if p.peer == "" {
			if info, ok := a.engineInfo(p.Engine); ok {
				if len(info.Models) > 0 {
					a.startModelChip(c, "review-agent-model", info, &p.Model, false)
				}
				a.startEffortChip(c, "review-agent-effort", info.Efforts, &p.Effort, false)
			}
		}
		if ui.PrimaryButton(c, "开始评审").Tooltip("回车确认并允许自动修复\n" + p.scope).Disabled(a.reviews.busy).Clicked() {
			a.startReviewChoice(s, *p)
		}
		if ui.Button(c, "取消").Clicked() {
			a.reviews.picker = nil
		}
	})
}
