package view

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/egoist/mygo/ui"
)

func (a *App) machineOffline(name string) bool {
	for _, machine := range a.machines {
		if name != "" && !machine.Local && machine.Name == name {
			return !machine.Online
		}
	}
	return false
}

func (a *App) newChatMachineChip(c *ui.Context, nc *newChatState) {
	label := "本机"
	if nc.Machine != "" {
		label = nc.Machine
	}
	opts := []pickOption{{label: "本机", checked: nc.Machine == ""}}
	for _, option := range a.homeMachineOptions()[2:] {
		option.checked = option.value == nc.Machine
		opts = append(opts, option)
	}
	a.pickChip(c, "new-machine", "环境 · "+label, "选择对话运行的环境",
		pickSpec{min: 140, max: 250, triggerMax: 112, compact: true, sections: []pickSection{{title: "运行环境", options: opts}}}, func(machine string) {
			a.changeNewChatMachine(nc, machine)
		})
}

func (a *App) changeNewChatMachine(nc *newChatState, machine string) {
	if machine == nc.Machine || nc.sending || nc.forkFrom != "" {
		return
	}
	nc.cancelWaiting()
	a.newChat = nil // transfer this form, don't also park it
	a.openNewChatMachine("", machine)
	fresh := a.newChat
	fresh.Interactive = nc.Interactive
	fresh.Draft, fresh.Attachments, fresh.taskSource, fresh.follow = nc.Draft, nc.Attachments, nc.taskSource, nc.follow
}

func (a *App) remoteNewChatWorkspaces(nc *newChatState) []pickOption {
	var opts []pickOption
	for _, group := range a.workspaceGroups {
		for _, member := range group.Members {
			if member.Machine != nc.Machine {
				continue
			}
			for _, dir := range member.AllPaths() {
				if nc.taskSource.Key != "" && a.sameTaskWorkspace(nc, dir) {
					continue
				}
				label, note := group.Name, shortPath(dir)
				if label == "" {
					label = member.Name
				}
				if label == "" {
					label = shortPath(dir)
				}
				if member.Name != "" && member.Name != label {
					note = member.Name + " · " + note
				}
				opts = append(opts, pickOption{label: label, value: dir, note: note, tip: dir, checked: nc.Dir == dir})
			}
		}
	}
	return opts
}

func (a *App) sidebarNewConversation(c *ui.Context) {
	var sections []pickSection
	for _, machine := range a.homeMachineOptions()[2:] {
		options := a.remoteNewChatWorkspaces(&newChatState{Machine: machine.value})
		if len(options) == 0 {
			options = []pickOption{{label: "选择目录…"}}
		}
		for i := range options {
			options[i].value = machine.value + "\x00" + options[i].value
			options[i].tip = strings.TrimSpace(machine.value + " " + options[i].tip)
		}
		sections = append(sections, pickSection{title: machine.label, options: options})
	}
	if len(sections) == 0 {
		a.sidebarRow(c, plusMark, "新建对话", a.sidebarNewChat)
		return
	}
	ui.Row(c).FillWidth().Gap(2).AlignItems(ui.Center).Children(func() {
		a.sidebarRow(c, plusMark, "新建对话", a.sidebarNewChat).Grow(1).Shrink(1).MinWidth(0)
		control := ui.ButtonBase(c).Height(24).Padding(0, 7).Radius(6).AlignItems(ui.Center).Gap(4).
			Label("在远端环境新建对话").Tooltip("选择远端机器和工作区").Shrink(0)
		if control.Hovered() || a.pickOpen == "sidebar-new-destination" {
			control.Background(c.Theme().SurfaceHover)
		}
		control.Children(func() {
			ui.Text(c, "远端").FontSize(11.5).TextColor(c.Theme().TextMuted)
			ui.Icon(c, chevronDownMark).Size(8, 8).TextColor(c.Theme().TextMuted)
		})
		a.pickOpenOn(c, control, "sidebar-new-destination",
			pickSpec{min: 175, max: 310, search: true, placeholder: "搜索环境或工作区", sections: sections}, func(value string) {
				if machine, dir, ok := strings.Cut(value, "\x00"); ok {
					a.openNewChatMachine(dir, machine)
				}
			})
	})
}

func (a *App) sameTaskWorkspace(nc *newChatState, dir string) bool {
	source := nc.taskSource
	if dir == "" {
		return false
	}
	sameMachine := (!source.Remote && nc.Machine == "") || (source.Remote && nc.Machine == source.Machine)
	if sameMachine && filepath.Clean(dir) == filepath.Clean(source.CWD) {
		return true
	}
	if sameMachine && nc.Machine == "" && source.Workspace != "" && a.workspaceAt(dir) == source.Workspace {
		return true
	}
	machine := nc.Machine
	if machine == "" {
		for _, m := range a.machines {
			if m.Local {
				machine = m.Name
				break
			}
		}
	}
	for _, group := range a.workspaceGroups {
		if source.WorkspaceGroupID == "" || group.ID != source.WorkspaceGroupID {
			continue
		}
		for _, member := range group.Members {
			if member.Machine != machine {
				continue
			}
			for _, path := range member.AllPaths() {
				relative, err := filepath.Rel(path, dir)
				if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
					return true
				}
			}
		}
	}
	return false
}

func (a *App) openTaskSend(s model.Session) {
	a.openNewChat("")
	a.newChat.taskSource = s
	var candidate string
	for _, machine := range a.machines {
		if machine.Local || !machine.Online || machine.Name == s.Machine {
			continue
		}
		if candidate != "" {
			return
		}
		candidate = machine.Name
	}
	if candidate != "" {
		a.changeNewChatMachine(a.newChat, candidate)
	}
}

func (a *App) relatedRecipients(s model.Session) []model.Session {
	groups, members := a.reviewGroups()
	group := groups[members[s.Key]]
	if group == nil {
		return nil
	}
	var recipients []model.Session
	for _, peer := range group.sessions {
		if peer.Key != s.Key && !peer.Archived {
			recipients = append(recipients, peer)
		}
	}
	slices.SortStableFunc(recipients, func(a, b model.Session) int { return b.Updated.Compare(a.Updated) })
	return recipients
}

func (a *App) conversationActions(c *ui.Context, s model.Session) {
	actions := []pickOption{
		{label: "交接任务", value: "handoff", note: "带上最近的要求", disabled: a.reviews.busy},
		{label: "新建关联对话", value: "linked", note: "从空白任务开始", disabled: a.reviews.busy},
		{label: "发到其他工作区", value: "new-location"},
	}
	if s.Key == a.reviews.handoffTo {
		if origin, ok := a.session(a.reviews.handoffFrom); ok {
			actions = append(actions, pickOption{label: "返回来源对话", value: "session:" + origin.Key, tip: origin.Title})
		}
	}
	sections := []pickSection{{options: actions}}
	if recipients := a.relatedRecipients(s); len(recipients) > 0 {
		options := make([]pickOption, 0, len(recipients))
		for _, peer := range recipients {
			label := peer.Title
			if label == "" {
				label = reviewRecipientLabel(peer)
			}
			options = append(options, pickOption{label: label, value: "session:" + peer.Key,
				note: reviewRecipientLabel(peer), tip: peer.CWD})
		}
		sections = append(sections, pickSection{title: "续聊关联对话", options: options})
	}
	button := a.composerMenuButton(c, "conversation-actions", "交接", "交接任务、新建或续聊关联对话", false, false)
	a.pickOpenOn(c, button, "conversation-actions",
		pickSpec{large: true, min: 184, max: 360, sections: sections}, func(value string) {
			switch value {
			case "linked":
				if !a.reviews.busy && a.reviews.create == nil {
					a.openLinkedCreate(s, s.Engine, "")
				}
			case "handoff":
				if a.reviews.busy {
					return
				}
				draft := ""
				if prompt, _ := a.sourceLastUserTurn(s); prompt != "" {
					draft = "请接手当前任务。\n\n当前要求\n" + prompt
				}
				a.openLinkedForm(s, s.Engine, draft, true)
			case "new-location":
				a.openTaskSend(s)
			default:
				if key, ok := strings.CutPrefix(value, "session:"); ok {
					a.openSession(key)
				}
			}
		})
}

func (a *App) selectHandoffRecipient(form *linkedCreateForm, target model.Session) {
	form.recipient, form.err = target.Key, ""
	form.machine, form.engine = target.Machine, target.Engine
	form.model, form.effort = "", ""
	if a.reviews.catalogs[form.machine] == nil {
		a.loadReviewCatalog(form.machine)
	}
}

func (a *App) handoffRecipientPicker(c *ui.Context, form *linkedCreateForm) {
	options := []pickOption{{label: "新建关联对话", checked: form.recipient == ""}}
	label := options[0].label
	for _, peer := range a.relatedRecipients(form.source) {
		title := peer.Title
		if title == "" {
			title = reviewRecipientLabel(peer)
		}
		if peer.Key == form.recipient {
			label = title
		}
		options = append(options, pickOption{label: title, value: peer.Key, checked: peer.Key == form.recipient,
			note: peer.Machine + " · " + engineLabel(peer.Engine), tip: peer.CWD})
	}
	a.pickChip(c, "handoff-recipient", label, "选择接手对话",
		pickSpec{min: 190, max: 380, sections: []pickSection{{title: "接手对话", options: options}}}, func(key string) {
			if a.reviews.busy {
				return
			}
			if target, ok := a.session(key); ok {
				a.selectHandoffRecipient(form, target)
			} else {
				form.recipient, form.err = "", ""
				if form.scope != nil && form.scope.Group == "" {
					form.machine = form.source.Machine
				}
				if form.scope == nil && !form.scanning {
					a.scanLinkedForm(form)
				}
			}
		})
}

func (a *App) sendExistingHandoff(form *linkedCreateForm, prompt string) {
	target, ok := a.session(form.recipient)
	if !ok || !slices.ContainsFunc(a.relatedRecipients(form.source), func(peer model.Session) bool {
		return peer.Key == target.Key
	}) {
		form.err = "接手对话已不可用，请重新选择。"
		return
	}
	form.err, a.sendErr = "", ""
	req := source.SendRequest{Key: target.Key, Text: prompt}
	previous := form.sendID.id
	req.RequestID = form.sendID.request(req, nil)
	if req.RequestID != previous {
		form.sendID.queue = target.Active || a.sending[target.Key]
	}
	req.Queue = form.sendID.queue
	a.reviews.busy = true
	a.background(func() {
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		res, err := a.src.Send(ctx, req)
		a.onMain(func() {
			a.reviews.busy = false
			if err != nil {
				form.err = err.Error()
				a.invalidate()
				return
			}
			if a.reviews.create == form {
				a.reviews.create = nil
				key := target.Key
				if _, ok := a.session(res.Key); ok {
					key = res.Key
				}
				a.openSession(key)
				a.reviews.handoffFrom, a.reviews.handoffTo = form.source.Key, key
				a.refreshQueued(key)
				if a.win != nil {
					go a.watch(key)
				}
			}
			a.receipt = "交接说明已发送"
			a.invalidate()
		})
	})
}

func (a *App) openSyncedHandoff() {
	pending := a.reviews.openHandoff
	if pending == nil {
		return
	}
	if a.selected != pending.origin || a.board != nil || a.newChat != nil || a.settings != nil || a.assistant != nil || a.recap != nil || a.reviews.create != nil {
		a.reviews.openHandoff = nil
		return
	}
	for _, task := range a.reviews.tasks {
		if task.ID != pending.id || task.Child == nil {
			continue
		}
		for _, session := range a.sessions {
			if session.Machine == task.Machine && session.Engine == task.Engine &&
				((task.Child.ID != "" && session.ManagedID == task.Child.ID) ||
					(task.Child.NativeID != "" && session.NativeID == task.Child.NativeID)) {
				a.reviews.openHandoff = nil
				a.openSession(session.Key)
				a.reviews.handoffFrom, a.reviews.handoffTo = pending.source, session.Key
				return
			}
		}
	}
}
