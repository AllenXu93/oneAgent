package view

import (
	"context"
	"path"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/turnview"
	"github.com/egoist/mygo/ui"
)

// conversationSlashCommands are the window commands a conversation's composer
// offers. They run here instead of being sent to the agent; the agent's skills
// follow them in the menu and are still inserted as CLI commands.
func (a *App) conversationSlashCommands() []slashItem {
	return []slashItem{
		{name: "model", desc: "选择模型；/model <名称> 直接切换", run: a.slashModel},
		{name: "effort", desc: "选择推理强度；/effort <级别> 直接切换", run: a.slashEffort},
		{name: "usage", desc: "查看这个 agent 的额度", run: func(string) { a.slashUsage() }},
		{name: "compact", desc: "压缩上下文；/compact <提示词> 指定保留重点", run: func(args string) { a.compactConversation(args) }},
		{name: "btw", desc: "从当前会话分叉提问，不打断主对话", run: a.askBTW},
		{name: "fork", desc: "从当前对话创建分支", run: a.slashFork},
		{name: "review", desc: "选择评审 Agent 并自动修复 · /review agy · status / stop / resume", run: a.slashReview},
		{name: "watch", desc: "关注一个会话；/watch <关键词> 筛选", run: a.slashWatch},
		{name: "new", desc: "用当前 agent 和目录新建会话", run: func(args string) { a.newConversation(args, false) }},
		{name: "new-and-watch", desc: "新建会话并关注它", run: func(args string) { a.newConversation(args, true) }},
	}
}

// newChatSlashCommands are the commands that make sense before a session
// exists. New/fork/watch need a conversation, so the page does not offer them;
// its Enter already creates the session.
func (a *App) newChatSlashCommands(nc *newChatState) []slashItem {
	return []slashItem{
		{name: "model", desc: "选择模型；/model <名称> 直接切换", run: func(args string) { a.newChatModel(nc, args) }},
		{name: "effort", desc: "选择推理强度；/effort <级别> 直接切换", run: func(args string) { a.newChatEffort(nc, args) }},
		{name: "usage", desc: "查看这个 agent 的额度", run: func(string) { a.newChatUsage(nc) }},
	}
}

// openSlashPicker opens a select without a click, for the commands that have
// nothing to do until the user chooses a value.
func (a *App) openSlashPicker(id string) {
	a.pickOpen, a.pickQuery = id, ""
	a.pickIndexQuery, a.pickIndex, a.pickReveal = "", 0, 0
	a.invalidate()
}

// slashModel either opens the model list or applies the model named after the
// command. A model that is not in the catalog is refused rather than sent to
// an agent that would fail the turn.
func (a *App) slashModel(args string) {
	args = strings.TrimSpace(args)
	if args == "" {
		a.openSlashPicker("model")
		return
	}
	choice, ok := matchChoice(a.modelOptions(), args)
	if !ok {
		a.receipt = "没有匹配的模型：" + args
		a.invalidate()
		return
	}
	a.modelChoice = choice
	a.receipt = "模型：" + choice
	a.invalidate()
}

func (a *App) slashEffort(args string) {
	args = strings.TrimSpace(args)
	options := a.effortOptions()
	if len(options) <= 1 {
		a.receipt = "当前 agent 不支持推理强度"
		a.invalidate()
		return
	}
	if args == "" {
		a.openSlashPicker("effort")
		return
	}
	choice, ok := matchChoice(options, args)
	if !ok {
		a.receipt = "没有匹配的推理强度：" + args
		a.invalidate()
		return
	}
	a.effortChoice = choice
	label := choice
	if choice != "默认" {
		label = effortLabel(choice)
	}
	a.receipt = "推理强度：" + label
	a.invalidate()
}

// compactConversation asks the agent's CLI to summarize the context, with the
// arguments as the instruction it follows where the CLI accepts one. It is a
// turn of its own on the daemon's queue, so it waits behind a running turn and
// reports through the transcript like one.
func (a *App) compactConversation(args string) {
	if a.detail == nil {
		return
	}
	s := a.detail.Session
	driver, err := engine.Lookup(s.Engine)
	if err != nil || !driver.Capabilities().Compact {
		a.receipt = "当前 agent 不支持压缩上下文"
		a.invalidate()
		return
	}
	args = strings.TrimSpace(args)
	if args != "" && !driver.Capabilities().CompactPrompt {
		a.receipt = "当前 agent 不支持自定义压缩提示词"
		a.invalidate()
		return
	}
	compacter, ok := a.src.(interface {
		Compact(context.Context, string, string) (source.SendResult, error)
	})
	if !ok {
		a.receipt = "当前数据源不支持压缩上下文"
		a.invalidate()
		return
	}
	key := s.Key
	a.receipt = ""
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		_, err := compacter.Compact(ctx, key, args)
		a.onMain(func() {
			if err != nil {
				a.receipt = "压缩失败：" + err.Error()
			} else {
				a.receipt = "已开始压缩上下文"
			}
			a.invalidate()
		})
	}()
}

// slashFork opens the branch window at the end of the conversation, with the
// arguments as the message the branch starts with. The branch is created when
// that message is sent, so an empty argument list leaves the user in the
// branch window to write it.
func (a *App) slashFork(args string) {
	if a.detail == nil {
		return
	}
	s := a.detail.Session
	driver, err := engine.Lookup(s.Engine)
	if err != nil {
		a.receipt = "当前 agent 不支持分支"
		a.invalidate()
		return
	}
	action := turnview.ForkAction{Target: engine.ForkTarget{Kind: engine.ForkEnd}}
	if !driver.Capabilities().Fork || s.Engine == "agy" && s.NativeID == "" {
		// A session without a native fork target can still start a branch at the end by
		// copying the transcript through its last saved reply.
		reply := lastReplyMessageID(a.detail.Turns)
		copied, ok := engine.MessageFork(driver, engine.ForkMessage{
			Role: engine.TypeAssistant, MessageID: reply, Final: true, Completed: true,
		})
		if reply == "" || !ok || !copied.Copy {
			a.receipt = "当前 agent 不支持从对话末尾分支；请在某条回复上复制到新聊天"
			a.invalidate()
			return
		}
		action = copied
	}
	a.openForkChat(s, action, strings.TrimSpace(args))
}

// lastReplyMessageID names the newest completed assistant message: the copy
// boundary for a branch at the end of an engine without native forks.
func lastReplyMessageID(turns []*model.Turn) string {
	for i := len(turns) - 1; i >= 0; i-- {
		for j := len(turns[i].Blocks) - 1; j >= 0; j-- {
			b := turns[i].Blocks[j]
			if b.Kind == model.BlockAssistant && !b.Streaming && b.MessageID != "" {
				return b.MessageID
			}
		}
	}
	return ""
}

// slashWatch opens the session picker. Following a session keeps its row in
// 关注 after it ends; the words after the command filter the list, so
// "/watch 计价" finds it without scrolling.
func (a *App) slashWatch(args string) {
	if a.detail == nil {
		return
	}
	a.openSlashPicker("watch")
	a.pickQuery = strings.TrimSpace(args)
	a.invalidate()
}

// watchPanel draws the session picker /watch opened, below the composer. It is
// a select without a chip of its own: the command is its trigger.
func (a *App) watchPanel(c *ui.Context, anchor ui.Element) {
	if a.pickOpen != "watch" {
		return
	}
	open := true
	a.pickPanel(c, anchor, &open, a.watchSpec(), func(key string) {
		title := key
		for _, s := range a.sessions {
			if s.Key == key {
				title = s.Title
				break
			}
		}
		if strings.TrimSpace(title) == "" {
			title = key
		}
		a.receipt = "已关注：" + title
		a.setFollowed(key, true)
		a.invalidate()
	})
	if !open {
		a.pickOpen = ""
	}
}

// watchSpec lists the sessions /watch can follow. This conversation's own
// directory comes first: those are the sessions it is most likely to mean,
// and the rest stay one section below rather than mixed in.
func (a *App) watchSpec() pickSpec {
	spec := pickSpec{
		search:      true,
		placeholder: "选择要关注的会话",
		min:         260,
		max:         460,
	}
	if a.detail == nil {
		return spec
	}
	cur := a.detail.Session
	curDir := strings.TrimRight(cur.CWD, "/")
	same := pickSection{title: "同目录"}
	if curDir != "" {
		if base := path.Base(curDir); base != "." && base != "/" {
			same.title += " · " + base
		}
	}
	other := pickSection{title: "其他目录"}
	for _, s := range a.sessions {
		if s.Key == "" || s.Archived {
			continue
		}
		label := s.Title
		if strings.TrimSpace(label) == "" {
			label = s.Key
		}
		note := engineLabel(s.Engine)
		switch {
		case s.Key == cur.Key:
			note = "当前会话"
		case s.Remote || (s.Machine != "" && s.Machine != cur.Machine):
			note = s.Machine + " · " + note
		}
		opt := pickOption{label: label, value: s.Key, note: note, tip: s.CWD, checked: s.Followed}
		if curDir != "" && strings.TrimRight(s.CWD, "/") == curDir && s.Machine == cur.Machine {
			same.options = append(same.options, opt)
		} else {
			other.options = append(other.options, opt)
		}
	}
	if len(same.options) > 0 {
		spec.sections = append(spec.sections, same)
	}
	if len(other.options) > 0 {
		spec.sections = append(spec.sections, other)
	}
	return spec
}

// newConversation starts a conversation of its own with the agent, directory
// and model of the one being read, which is what "oneagent new" does from a
// shell. Without text it opens the new-conversation window instead, where the
// first message can be written. follow keeps it in 关注 afterwards.
func (a *App) newConversation(args string, follow bool) {
	if a.detail == nil {
		return
	}
	s := a.detail.Session
	machine := ""
	if s.Remote {
		machine = s.Machine
	}
	model, effort := a.modelChoice, a.effortChoice
	if model == "默认" {
		model = ""
	}
	if effort == "默认" {
		effort = ""
	}
	a.openNewChatMachine(s.CWD, machine)
	nc := a.newChat
	if nc == nil {
		return
	}
	nc.Engine, nc.Model, nc.Effort = s.Engine, model, effort
	if prefs, ok := a.src.(sessionSpeedPrefs); ok && s.Engine == "codex" {
		nc.ServiceTier = prefs.SessionSpeed(s.Key)
	}
	// The new conversation starts with the settings the current one uses. A
	// remote catalog arrives after this window opens, and syncing it must not
	// replace the copied model and effort with the agent's defaults.
	nc.preserveSettings = true
	nc.follow = follow
	nc.Draft = strings.TrimSpace(args)
	if nc.Draft == "" {
		return
	}
	a.createSession()
}

// newChatModel applies /model on the new-conversation page.
func (a *App) newChatModel(nc *newChatState, args string) {
	args = strings.TrimSpace(args)
	if args == "" {
		a.openSlashPicker("new-model")
		return
	}
	info, _ := a.newChatEngineInfo(nc, nc.Engine)
	options := append([]string{"默认"}, info.Models...)
	if nc.Model != "" && !contains(options, nc.Model) {
		options = append(options, nc.Model)
	}
	choice, ok := matchChoice(options, args)
	if !ok {
		nc.Err = "没有匹配的模型：" + args
		a.invalidate()
		return
	}
	if choice == "默认" {
		choice = ""
	}
	nc.Model = choice
	nc.Err = ""
	a.invalidate()
}

func (a *App) newChatEffort(nc *newChatState, args string) {
	args = strings.TrimSpace(args)
	info, _ := a.newChatEngineInfo(nc, nc.Engine)
	if len(info.Efforts) == 0 {
		nc.Err = "当前 agent 不支持推理强度"
		a.invalidate()
		return
	}
	if args == "" {
		a.openSlashPicker("new-effort")
		return
	}
	options := append([]string{"默认"}, info.Efforts...)
	choice, ok := matchChoice(options, args)
	if !ok {
		nc.Err = "没有匹配的推理强度：" + args
		a.invalidate()
		return
	}
	if choice == "默认" {
		choice = ""
	}
	nc.Effort = choice
	nc.Err = ""
	a.invalidate()
}

// matchChoice finds the option a command's argument names. An exact value
// wins, then a level's display label ("高" for "high"), then the best fuzzy
// match, so "/model sonnet" reaches claude-sonnet-5-5 without spelling it out.
func matchChoice(options []string, arg string) (string, bool) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return "", false
	}
	for _, option := range options {
		if strings.EqualFold(option, arg) {
			return option, true
		}
	}
	for _, option := range options {
		if label := effortLabel(option); label != option && strings.EqualFold(label, arg) {
			return option, true
		}
	}
	best, bestScore := "", 3
	for _, option := range options {
		if score := fuzzyScore(arg, option); score >= 0 && score < bestScore {
			best, bestScore = option, score
		}
	}
	return best, best != ""
}
