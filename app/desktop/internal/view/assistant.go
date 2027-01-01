package view

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/AllenXu93/oneAgent/shared/assistantprompts"
	"github.com/egoist/mygo/ui"
)

var assistantMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path d="M10 3L12.6 9.4L19 12L12.6 14.6L10 21L7.4 14.6L1 12L7.4 9.4Z M19 2V8 M16 5H22" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" stroke-linecap="round"/></svg>`))

type assistantSource interface {
	Assistant(context.Context, gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error)
}

const assistantModelPicker = "assistant-model"

type assistantState struct {
	models                          []string
	offerLogin                      bool
	hosts                           []gatewayapi.AssistantHost
	hostID, cwd                     string
	discovered, legacy, allSessions bool
	directory                       *gatewayapi.AssistantDirectory
	hostDrafts                      map[string]map[string]*string
	profile                         *gatewayapi.AssistantProfile
	newName                         string

	peerTurn string
	peerKey  string

	search, traceID, originalID string
	attentionOnly               bool
	data                        gatewayapi.AssistantSnapshot
	list                        ui.ListState
	drafts                      map[string]*string
	busy, archived, saved       bool
	err                         string
	edit                        *gatewayapi.AssistantChange
	retry                       gatewayapi.AssistantRequest
	timer                       *time.Timer
	generation                  uint64
	avatar                      int
	templates                   []assistantprompts.Template
	template                    int
	overviewTab                 string
}

// OpenAssistant opens the bundled assistant when launched with --assistant.
func (a *App) OpenAssistant() { a.openAssistant("list") }

func (a *App) openAssistant(op string) { a.enterAssistant(gatewayapi.AssistantRequest{Op: op}) }
func (a *App) enterAssistant(req gatewayapi.AssistantRequest) {
	a.closeBoard()
	a.pickOpen = ""
	a.readingSession = ""
	a.settings = nil
	a.leaveNewChat()
	a.recap = nil
	a.stopConversationFeed()
	a.completions.target = source.TurnCompletion{}
	if req.Op == "list" && a.assistant == nil && a.assistantReturn != nil {
		a.assistant = a.assistantReturn
		a.assistantReturn = nil
		a.askAssistant(a.assistant.refresh())
		return
	}
	if a.assistant == nil {
		if a.assistantDrafts == nil {
			a.assistantDrafts = map[string]map[string]*string{"": {}}
		}
		a.assistant = &assistantState{drafts: a.assistantDrafts[""], hostDrafts: a.assistantDrafts}
	}
	if req.Scope != "" {
		a.assistant.discovered = true
		a.assistant.templates = nil
		a.assistant.profile = nil
		a.assistant.selectHost(req.HostID)
	}
	a.askAssistant(req)
}

func (st *assistantState) refresh() gatewayapi.AssistantRequest {
	if st.data.ThreadID != "" {
		return gatewayapi.AssistantRequest{Op: "open", ThreadID: st.data.ThreadID}
	}
	return gatewayapi.AssistantRequest{Op: "list"}
}

func (st *assistantState) clearSentDraft(p gatewayapi.AssistantRequest) {
	if draft := st.drafts[p.ThreadID]; draft != nil && strings.TrimSpace(*draft) == p.Text {
		*draft = ""
	}
}

func (st *assistantState) apply(p gatewayapi.AssistantRequest, out gatewayapi.AssistantSnapshot) {
	st.retry = gatewayapi.AssistantRequest{}
	st.err = ""
	if p.Op == "directories" {
		st.directory = out.Directory
		return
	}
	if out.Host != nil {
		out.Local = out.Host.Local
	}
	if p.Op == "profile" || p.Op == "save_profile" {
		if out.Profile == nil || out.ThreadID != st.data.ThreadID {
			st.err = "请升级助理服务后再编辑"
			return
		}
		if p.Op == "profile" {
			st.profile = out.Profile
			for _, th := range st.data.Threads {
				if th.ID == out.ThreadID {
					st.newName = th.Title
					st.avatar = max(1, th.Avatar)
				}
			}
		} else {
			st.profile = nil
			if p.Avatar > 0 {
				for i := range st.data.Threads {
					if st.data.Threads[i].ID == p.ThreadID {
						st.data.Threads[i].Avatar = p.Avatar
						st.data.Threads[i].Title = p.Text
					}
				}
			}
			st.newName = ""
		}
		return
	}
	if p.Op == "create" {
		st.directory = nil
		st.templates = nil
		st.newName = ""
	}
	st.saved = p.Op == "save"
	st.edit = nil
	st.models = nil
	if cfg := out.Settings; cfg != nil {
		st.edit = &gatewayapi.AssistantChange{Name: cfg.Name, Enabled: cfg.Enabled, URL: cfg.URL, Model: cfg.Model}
	}
	if p.Op == "send" && out.Enabled {
		st.clearSentDraft(p)
	}
	if out.ThreadID != st.data.ThreadID {
		st.traceID, st.originalID, st.peerKey = "", "", ""
		if p.Op == "create" {
			st.search = ""
			st.archived = false
			st.attentionOnly = false
		}
		st.overviewTab = ""
		st.profile = nil
		st.list = ui.ListState{FollowEnd: out.ThreadID != ""}
	}
	if p.Op == "send" {
		st.list.ScrollToEnd()
	}
	// Older pages extend the same keyed list. A refresh only replaces the
	// overlapping tail, so it cannot erase the page the reader just opened.
	old := st.data.Messages
	if out.ThreadID != "" && out.ThreadID == st.data.ThreadID && len(old) > 0 {
		if p.Before == old[0].Seq && p.Before > 0 {
			if n := len(out.Messages); n > 0 {
				st.list.FollowEnd = false
				st.list.ScrollTo(n-1, ui.End)
			}
			out.Messages = slices.Concat(out.Messages, old)
		} else if out.More && len(out.Messages) > 0 {
			i := slices.IndexFunc(old, func(m gatewayapi.AssistantMessage) bool { return m.ID == out.Messages[0].ID })
			if i >= 0 {
				out.More = st.data.More
				if i > 0 {
					out.Messages = slices.Concat(old[:i], out.Messages)
				}
			}
		}
	}
	st.data = out
}

func (a *App) askAssistant(p gatewayapi.AssistantRequest) {
	a.requestAssistant(p, false)
}

// Polls never disable the composer. A user action supersedes a pending poll
// so a late response cannot switch threads or restore an older transcript.
func (a *App) requestAssistant(p gatewayapi.AssistantRequest, background bool) {
	st := a.assistant
	if st == nil || st.busy {
		return
	}
	if st.timer != nil {
		st.timer.Stop()
	}
	src, ok := a.src.(assistantSource)
	if !ok {
		st.err = "当前版本不支持助理"
		return
	}
	p.HostID = st.hostID
	if p.Op == "create" {
		p.CWD = st.cwd
		p.AllSessions = st.allSessions
	}
	if p.Op == "create" || p.Op == "send" {
		if p.ID == "" && p.HostID == st.retry.HostID && p.CWD == st.retry.CWD && p.AllSessions == st.retry.AllSessions && p.Op == st.retry.Op && p.Text == st.retry.Text && p.ThreadID == st.retry.ThreadID && p.Avatar == st.retry.Avatar && sameAssistantProfile(p.Profile, st.retry.Profile) {
			p.ID = st.retry.ID
		}
		if p.ID == "" {
			p.ID = rand.Text()
		}
	}
	st.generation++
	gen := st.generation
	st.busy = !background
	st.saved = false
	if p.Op == "models" {
		st.models = nil
		st.err = ""
	}
	if a.pickOpen == assistantModelPicker {
		a.pickOpen = ""
	}
	discover := p.Op == "list" && st.templates == nil
	first := !st.discovered
	a.background(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var discovery gatewayapi.AssistantSnapshot
		var offer bool
		if discover {
			if source, ok := src.(assistantInstaller); ok {
				offer = source.AssistantLoginAvailable()
			}
			discovery, _ = src.Assistant(ctx, gatewayapi.AssistantRequest{Op: "hosts"})
			if first && p.HostID == "" && len(discovery.Hosts) > 0 && discovery.Hosts[0].Local {
				p.HostID = discovery.Hosts[0].ID
			}
		}
		out, err := src.Assistant(ctx, p)
		if err == nil && p.HostID != "" && (out.Host == nil || out.Host.ID != p.HostID) {
			err = errors.New("目标机器不匹配，请升级 daemon")
		}
		a.onMain(func() {
			// A successful receipt can arrive after leaving the assistant.
			if p.Op == "send" && err == nil && out.Enabled && a.assistant != st {
				st.clearSentDraft(p)
			}
			if a.assistant != st || gen != st.generation {
				return
			}
			st.busy = false
			if discover {
				st.offerLogin = offer
				st.discovered = true
				if len(discovery.Hosts) > 0 || discovery.Legacy {
					st.hosts = discovery.Hosts
					st.legacy = discovery.Legacy
				}
				if st.hostID != p.HostID {
					st.selectHost(p.HostID)
				}
			}
			if err != nil {
				st.err = err.Error()
				st.retry = p
				st.retry.Config = nil
				if p.Op == "save_profile" || p.Op == "models" {
					st.retry = gatewayapi.AssistantRequest{}
				}
				return
			}
			if p.Op == "models" {
				st.retry = gatewayapi.AssistantRequest{}
				if len(out.Models) == 0 {
					st.err = "未获取模型列表，可手动填写模型"
					return
				}
				st.models = out.Models
				a.pickOpen, a.pickQuery, a.pickIndex, a.pickReveal = assistantModelPicker, "", 0, -1
				return
			}
			st.apply(p, out)
			if st.edit == nil && st.profile == nil && st.templates == nil && a.win != nil {
				delay := 5 * time.Second
				for _, th := range out.Threads {
					if (th.Pending || th.ActiveRuns > 0) && (out.ThreadID == "" || th.ID == out.ThreadID) {
						delay = time.Second
						break
					}
				}
				st.timer = time.AfterFunc(delay, func() {
					a.onMain(func() {
						if a.assistant == st && st.generation == gen && !st.busy && st.edit == nil {
							a.requestAssistant(st.refresh(), true)
						}
					})
				})
			}
		})
	})
}

func (st *assistantState) settingsDirty() bool {
	cfg, saved := st.edit, st.data.Settings
	return cfg != nil && (saved == nil || cfg.APIKey != "" || cfg.Name != saved.Name ||
		cfg.Enabled != saved.Enabled || cfg.URL != saved.URL || cfg.Model != saved.Model)
}

func (a *App) assistantView(c *ui.Context) {
	st := a.assistant
	t := c.Theme()
	data := st.data
	name := data.Name
	if name == "" {
		name = "助理"
	}
	id := data.ThreadID
	var current gatewayapi.AssistantThread
	for _, thread := range data.Threads {
		if thread.ID == id {
			current = thread
			break
		}
	}
	ask := func(op string) { a.askAssistant(gatewayapi.AssistantRequest{Op: op, ThreadID: id}) }
	paneHeader(c).Children(func() {
		paneHeaderRow(c).Children(func() {
			if st.templates != nil || st.profile != nil {
				a.assistantEditorHeader(c, st)
				return
			}
			if id != "" || st.edit != nil {
				if compactAction(c, backMark, "返回助理列表").Height(26).Disabled(st.busy).Clicked() {
					ask("list")
				}
			}
			if id == "" {
				ui.Icon(c, assistantMark).Size(18, 18).TextColor(t.TextMuted)
				paneTitle(c, name)
				if st.edit == nil {
					a.assistantHosts(c, st, false)
				}
				if data.Local && data.Host == nil {
					ui.Text(c, "本机常驻").FontSize(11).TextColor(t.TextMuted)
				}
				ui.Spacer(c)
			} else {
				botPortrait(c, current.Avatar, 22)
				title := current.Title
				if title == "" {
					title = "新助理"
				}
				paneTitle(c, title).Grow(1).Tooltip(title)
				if data.Host != nil {
					full := assistantLocation(data.Host, current)
					width := a.mainPaneWidth(c)
					if width < 440 || width < 560 && (st.busy || current.Archived) {
						ui.Icon(c, machineMark).Size(15, 15).TextColor(t.TextMuted).Label(full).Tooltip(full)
					} else {
						location := full
						if width < 680 {
							location = shortAssistantLocation(data.Host, current)
						}
						ui.Text(c, location).SingleLine().TruncateMiddle().MaxWidth(clampFloat32(width-365, 92, 230)).MinWidth(0).TextColor(t.TextMuted).FontSize(12).Tooltip(full)
					}
				}
				if slices.ContainsFunc(data.Threads, func(t gatewayapi.AssistantThread) bool { return t.ID != id && !t.Archived }) {
					ui.Button(c, "切换").Height(26).Padding(3, 7).FontSize(12).PopoverMenuButton(func(m *ui.Menu) {
						m.MaxWidth(360)
						for _, th := range data.Threads {
							if th.ID == id || th.Archived {
								continue
							}
							item := th.Title
							if item == "" {
								item = "新助理"
							}
							entry := m.Item(item).ID(th.ID).Disabled(st.busy).Trailing(assistantDate(th.Updated, time.Now()))
							entry.Content(func(x ui.MenuItemContent) {
								ui.Row(x.Context).AlignItems(ui.Center).Gap(9).Padding(2, 0).Children(func() {
									botPortrait(x.Context, th.Avatar, 24)
									ui.Text(x.Context, item).MaxWidth(190).SingleLine().FontSize(13).TextColor(x.Text)
								})
							})
							if entry.Chosen() {
								a.askAssistant(gatewayapi.AssistantRequest{Op: "open", ThreadID: th.ID})
							}
						}
					})
				}
				if current.Archived {
					if ui.Button(c, "恢复助理").Disabled(st.busy).Clicked() {
						ask("restore")
					}
				}
				moreButton(c).Menu(func(m *ui.Menu) {
					if !current.Archived {
						if m.Item("编辑助理").Disabled(st.busy).Chosen() {
							a.openAssistantProfile("agent.md")
						}
						if m.Item("编辑长期记忆").Disabled(st.busy).Chosen() {
							a.openAssistantProfile("memory.md")
						}
					}
					if !current.Archived && m.Item("归档助理").Disabled(st.busy).Chosen() {
						ask("archive")
					}
					if (data.Host == nil || data.Local) && m.Item("全局模型设置").Disabled(st.busy).Chosen() {
						ask("settings")
					}
				})
			}
			if st.busy {
				ui.Spinner(c).Label("同步中")
			}
			if st.edit == nil {
				if id == "" && (data.Host == nil || data.Local) && compactAction(c, gearMark, "全局模型设置").Height(26).Disabled(st.busy).Clicked() {
					ask("settings")
				}
				if data.Enabled && compactAction(c, plusMark, "创建助理").Height(26).Disabled(st.busy).Clicked() {
					st.cwd = ""
					st.directory = nil
					st.allSessions = false
					st.generation++
					st.avatar = randomPortrait(0)
					st.templates = assistantprompts.New()
					st.template = 0
					st.newName = ""
					st.err = ""
				}
			}
		})
	})
	ui.Divider(c)
	body := ui.Column(c).FillWidth().Grow(1)
	if id == "" || st.edit != nil || !data.Enabled {
		body.Gap(12).Padding(12, 24, 18, 24)
	}
	body.Children(func() {
		if st.err != "" {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, st.err).FontSize(12).TextColor(t.Danger).Grow(1)
				if st.retry.Op != "" && st.retry.Op != "save" && ui.Button(c, "重试").Disabled(st.busy).Clicked() {
					a.askAssistant(st.retry)
				}
			})
		}
		if st.profile != nil || st.templates != nil {
			a.assistantEditor(c, st)
			return
		}
		if cfg := st.edit; cfg != nil {
			ui.Scroll(c).FillWidth().Grow(1).Children(func() {
				ui.Column(c).FillWidth().MaxWidth(540).Gap(12).Children(func() {
					ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
						ui.Text(c, "启用助理").Bold()
						ui.Switch(c, &cfg.Enabled).Disabled(st.busy)
					})
					scope := "两端共享设置。"
					if data.Local {
						scope = "本机独立设置和助理。"
					}
					ui.Text(c, scope+"提问与查询结果会发到指定的模型服务。").FontSize(12).TextColor(t.TextMuted)
					ui.Text(c, "昵称").FontSize(12)
					ui.TextInput(c, &cfg.Name).FillWidth().Disabled(st.busy)
					ui.Text(c, "API 根地址 · OpenAI Chat Completions").FontSize(12)
					url := ui.TextInput(c, &cfg.URL).FillWidth().Disabled(st.busy)
					hint := "未设置，仅支持 /help 等命令"
					if data.Settings.KeySet {
						hint = "已设置，留空保留。更换地址需重填"
					}
					ui.Text(c, "API Key").FontSize(12)
					key := ui.TextInput(c, &cfg.APIKey).Password().Placeholder(hint).FillWidth().Disabled(st.busy)
					if url.Changed() || key.Changed() {
						st.models = nil
						st.saved = false
						st.err = ""
						if a.pickOpen == assistantModelPicker {
							a.pickOpen = ""
						}
					}
					ui.Text(c, "模型").FontSize(12)
					ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
						if ui.TextInput(c, &cfg.Model).Placeholder("可手动填写模型 ID").Grow(1).MinWidth(0).Disabled(st.busy).Changed() {
							st.saved = false
						}
						if data.Local && st.hostID != "" {
							if len(st.models) > 0 && !st.busy {
								opts := make([]pickOption, 0, len(st.models))
								for _, id := range st.models {
									opts = append(opts, pickOption{label: id, value: id, checked: id == cfg.Model})
								}
								a.pickChip(c, assistantModelPicker, "选择模型 · "+strconv.Itoa(len(opts)), "选择模型", pickSpec{
									search: true, placeholder: "搜索模型", large: true, min: 210, max: 360,
									sections: []pickSection{{options: opts}},
								}, func(id string) { cfg.Model = id; st.saved = false })
							}
							if ui.Button(c, "检查模型").Height(32).FontSize(13).Disabled(st.busy).Clicked() {
								a.askAssistant(gatewayapi.AssistantRequest{Op: "models", Config: &gatewayapi.AssistantChange{URL: cfg.URL, APIKey: cfg.APIKey}})
							}
						}
					})
					if ui.PrimaryButton(c, "保存设置").Disabled(st.busy).Clicked() {
						change := *cfg
						a.askAssistant(gatewayapi.AssistantRequest{Op: "save", Config: &change})
					}
					if st.settingsDirty() {
						ui.Text(c, "尚未保存").TextColor(t.TextMuted)
					} else if st.saved {
						ui.Text(c, "已保存").TextColor(t.Success)
					}
				})
			})
			return
		}
		if id == "" && st.offerLogin {
			a.assistantLogin(c, st)
		}
		if data.Host != nil && id == "" {
			h := data.Host
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
				model := h.Model
				if !h.Ready {
					model += " · 未配置或未开启"
				}
				ui.Text(c, model).FontSize(12).TextColor(t.TextMuted).Grow(1)
				if h.Local {
					label := "共享到手机和其他桌面"
					if h.Shared {
						label = "连接中 · 停止共享"
						if h.Connected {
							label = "已共享 · 停止共享"
						}
					}
					if ui.Button(c, label).Height(26).FontSize(12).Disabled(st.busy).Tooltip("允许同一账号下有控制权限的设备使用本机全部助理").Clicked() {
						a.askAssistant(gatewayapi.AssistantRequest{Op: "share", Share: !h.Shared})
					}
				}
			})
		}
		if !data.Enabled {
			if !st.busy && st.err == "" {
				hint := "助理已关闭。打开设置即可启用。"
				if data.Host != nil && !data.Local {
					hint = "请在 " + data.Host.Machine + " 上启用助理并配置模型。"
				}
				ui.Text(c, hint).TextColor(t.TextMuted)
				if data.Local && ui.Button(c, "配置本机模型").Height(28).Disabled(st.busy).Clicked() {
					ask("settings")
				}
			}
			return
		}
		if id == "" {
			a.assistantThreads(c, st)
			return
		}
		if current.Title != "" {
			name = current.Title
		}
		a.assistantChat(c, st, name, current)
	})
}

func assistantRunStatus(thread gatewayapi.AssistantThread) string {
	var parts []string
	if thread.ActiveRuns > 0 {
		parts = append(parts, "分身处理中 "+strconv.Itoa(thread.ActiveRuns))
	}
	if thread.WaitingRuns > 0 {
		parts = append(parts, "等你回答 "+strconv.Itoa(thread.WaitingRuns))
	}
	return strings.Join(parts, " · ")
}

func assistantStage(msg gatewayapi.AssistantMessage) string {
	if msg.Status == "queued" && msg.Ahead > 0 {
		return "排队中 · 前面还有 " + strconv.Itoa(msg.Ahead) + " 条"
	}
	if msg.Stage != "" {
		return msg.Stage
	}
	if msg.Reply != "" {
		return msg.Reply
	}
	return "正在回复…"
}

// Older services identify notifications only by the reserved message ID.
// Never render the internal prompt used to wake a parent as a user message.
func assistantNotice(msg gatewayapi.AssistantMessage) string {
	switch {
	case msg.Kind == "agent" || strings.HasPrefix(msg.ID, "agent/"):
		return "分身回报"
	case msg.Kind == "goal" || msg.Kind == "watch" || msg.Kind == "timer" ||
		strings.HasPrefix(msg.ID, "watch:") || strings.HasPrefix(msg.ID, "timer:"):
		if msg.Text != "" {
			return msg.Text
		}
		return "助理通知"
	default:
		return ""
	}
}

// The observed agent may have printed arbitrary Markdown. Render these
// excerpts as inert, wrapping text, including legacy indented messages.
func assistantWatchExcerpt(msg gatewayapi.AssistantMessage) string {
	if msg.Kind != "watch" && !strings.HasPrefix(msg.ID, "watch:") {
		return ""
	}
	heading, body, ok := strings.Cut(msg.Reply, "\n\n")
	if !ok || (heading != "最新回复节选" && heading != "最终答复节选") {
		return ""
	}
	return strings.TrimSpace(body)
}

func assistantNoticeHeader(c *ui.Context, notice, stamp string) {
	t := c.Theme()
	ui.Divider(c)
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Padding(4, 0).Children(func() {
		ui.Text(c, notice).FontSize(12).FontWeight(600).TextColor(t.Accent).Background(t.SurfaceHover).Padding(5, 9).Radius(7).MinWidth(0).SingleLine().Tooltip(notice)
		ui.Spacer(c)
		if stamp != "" {
			ui.Text(c, stamp).FontSize(11).TextColor(t.TextMuted)
		}
	})
}

const assistantWidth = 820

func (a *App) assistantChat(c *ui.Context, st *assistantState, name string, thread gatewayapi.AssistantThread) {
	t := c.Theme()
	data := st.data
	id := data.ThreadID
	side := a.conversationSidePadding()
	pad := a.composerPad(c)
	ui.Column(c).Grow(1).FillWidth().Children(func() {
		if data.More && len(data.Messages) > 0 {
			ui.Row(c).FillWidth().Gap(8).Justify(ui.Center).Children(func() {
				if ui.Button(c, "加载更早消息").Disabled(st.busy).Clicked() {
					a.askAssistant(gatewayapi.AssistantRequest{Op: "open", ThreadID: id, Before: data.Messages[0].Seq})
				}
			})
		}
		if len(data.Messages) == 0 {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(12).Children(func() {
				botPortrait(c, thread.Avatar, 50)
				ui.Text(c, "今天需要我跟进什么？").FontSize(22).Bold()
				ui.Text(c, "直接告诉我想查的进展、要记的待办，或何时提醒你。").TextColor(t.TextMuted).FontSize(13)
				if !thread.Archived {
					for _, prompt := range []string{"总结今天的进展，按工作区分组", "检查未完成的会话，优先列出需要我回答的问题", "查看这个助理的待办、监听和提醒"} {
						if ui.Button(c, prompt).Disabled(st.busy).Clicked() {
							a.askAssistant(gatewayapi.AssistantRequest{Op: "send", ThreadID: id, Text: prompt})
						}
					}
				}
			})
		} else {
			st.list.Key = func(i int) any { return data.Messages[i].ID }
			// Pin the measured end directly. Streaming text and media can resize
			// the last row again before a follow animation has settled.
			st.list.FollowAnimation = nil
			fixed, top := a.conversationTopPadding(c, data.Overview != nil && !thread.Archived)
			if fixed > 0 {
				ui.Box(c).Height(fixed).Shrink(0)
			}
			c.Key("assistant-messages-" + id)
			ui.List(c, &st.list, len(data.Messages), func(i int) {
				a.assistantTurn(c, st, name, data.Messages[i])
			}).Grow(1).FillWidth().Padding(top, side, 4, side).Gap(conversationTurnGap)
		}
		if thread.Archived {
			return
		}
		if st.drafts[id] == nil {
			st.drafts[id] = new(string)
		}
		draft := st.drafts[id]
		send := func(value string) {
			text := strings.TrimSpace(value)
			if text == "" || st.busy || a.assistant != st || st.data.ThreadID != id {
				return
			}
			a.askAssistant(gatewayapi.AssistantRequest{Op: "send", ThreadID: id, Text: text})
		}
		ui.Column(c).FillWidth().Padding(6, pad, 20, pad).Children(func() {
			ui.Column(c).FillWidth().MaxWidth(a.chatWidth()).AlignSelf(ui.Center).Gap(8).Children(func() {
				if status := assistantRunStatus(thread); status != "" && (data.Overview == nil || data.Overview.Runs.Count == 0) {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
						ui.Text(c, status).Grow(1).MinWidth(0).SingleLine().FontSize(12).TextColor(t.TextMuted)
						if ui.Button(c, "查看分身").Disabled(st.busy).Clicked() {
							send("/runs")
						}
					})
				}
				c.Key("assistant-compose-" + id)
				a.composerCard(c).Children(func() {
					input := a.composerInput(c, draft, "").Placeholder("问进展、记待办，或告诉我什么时候提醒你…").
						Tooltip("Enter 发送 · Shift+Enter 换行").OnTextKey(func(k ui.TextKey) bool {
						if k.Key != ui.KeyEnter || k.Mods != 0 {
							return false
						}
						send(k.Text())
						return true
					})
					input.AutoFocus()
					markdownButton := a.markdownTools(c, input, draft)
					ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
						markdownButton()
						botPortrait(c, thread.Avatar, 18)
						ui.Text(c, name).FontSize(12).FontWeight(600).TextColor(t.TextMuted).SingleLine()
						if data.Local {
							ui.Text(c, "本机常驻").FontSize(11).TextColor(t.TextMuted)
						}
						ui.Spacer(c)
						if !st.list.AtEnd() && len(data.Messages) > 0 {
							if ui.Button(c, "↓ 最新").FontSize(11).Clicked() {
								st.list.ScrollToEnd()
							}
						} else {
							ui.Text(c, "Shift + Enter 换行").FontSize(11).TextColor(t.TextMuted).SingleLine().MinWidth(0)
						}
						a.composerSend(c, "发送", !st.busy && strings.TrimSpace(*draft) != "", func() { send(*draft) })
					})
				})
			})
		})
		a.assistantToolbox(c, st)
	})
}

// Expanding a preview must not send a command or alter the chat history.
func (a *App) assistantToolbox(c *ui.Context, st *assistantState) {
	o := st.data.Overview
	if o == nil {
		st.overviewTab = ""
		return
	}
	type category struct {
		title, command string
		group          gatewayapi.AssistantOverviewGroup
	}
	tabs := []category{
		{"任务", "列出所有跟进任务", o.Tasks}, {"待办", "列出所有待办", o.Todos}, {"闹钟", "列出全部提醒", o.Alarms},
		{"监听", "列出全部监听", o.Watches}, {"记忆", "列出长期记忆", o.Memories}, {"分身", "查看分身进展", o.Runs},
	}
	total, active := 0, -1
	for i, tab := range tabs {
		total += tab.group.Count
		if tab.title == st.overviewTab {
			active = i
		}
	}
	open := active >= 0
	t := c.Theme()
	c.Key("assistant-overview-" + st.data.ThreadID)
	anchor := toolboxAnchor(c, "助理工具箱", strconv.Itoa(total), "助理工具箱 · 任务、待办、闹钟、监听、记忆和分身", t.TextMuted, 0, false, open, false)
	if anchor.Clicked() {
		open = !open
	}
	if !open {
		st.overviewTab = ""
		return
	}
	if active < 0 {
		active = slices.IndexFunc(tabs, func(v category) bool { return v.group.Count > 0 })
		if active < 0 {
			active = 4
		}
	}
	width, height := c.Size()
	ui.PopoverBase(c, anchor, &open, func(panel ui.Element) {
		styleToolbox(c, panel, width)
		panel.Children(func() {
			ui.Row(c).FillWidth().Padding(7, 10).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, assistantMark).Size(14, 14).TextColor(t.TextMuted)
				ui.Text(c, "助理工具箱").FontSize(13).FontWeight(600)
				ui.Spacer(c)
				if compactAction(c, pencilMark, "编辑助理").Disabled(st.busy).Clicked() {
					open = false
					a.openAssistantProfile("agent.md")
				}
				if compactAction(c, chevronUpMark, "收起工具箱").Clicked() {
					open = false
				}
			})
			ui.Row(c).FillWidth().Padding(0, 9, 6, 9).Wrap().Gap(3).Children(func() {
				for i, tab := range tabs {
					if compactTab(c, "工具箱", tab.title, nil, active == i, tab.group.Count).Clicked() {
						active = i
					}
				}
			})
			ui.Divider(c)
			c.Key(tabs[active].title)
			ui.Scroll(c).FillWidth().MaxHeight(max(110, min(420, height-210))).Children(func() {
				ui.Column(c).FillWidth().Padding(9, 10, 2, 10).Gap(6).Children(func() {
					selected := tabs[active]
					if selected.title == "记忆" {
						if ui.Button(c, "编辑长期记忆 · memory.md").FontSize(12).Disabled(st.busy).Clicked() {
							open = false
							a.openAssistantProfile("memory.md")
						}
					}
					if selected.group.Count == 0 {
						ui.Text(c, "暂无"+selected.title).FontSize(12).TextColor(t.TextMuted).Padding(10, 7)
					} else {
						overviewItems(c, selected.group, selected.command)
					}
				})
			})
		})
	}).AttachTo(anchor, ui.AnchorBottomEnd, ui.AnchorTopEnd).AttachEdgeMargin(8).Margin(6, 0, 0, 0)
	if open {
		st.overviewTab = tabs[active].title
	} else {
		st.overviewTab = ""
	}
}
func overviewItems(c *ui.Context, selected gatewayapi.AssistantOverviewGroup, hint string) {
	t := c.Theme()
	items := selected.Items[:min(5, len(selected.Items))]
	ui.Column(c).FillWidth().Gap(7).Padding(9, 12).Radius(10).Border(1, t.Border).Background(t.Surface).Children(func() {
		for _, item := range items {
			color := t.Accent
			switch {
			case item.State == "paused":
				color = t.TextMuted
			case item.Failed || item.State == "failed" || item.State == "blocked":
				color = t.Danger
			case item.State == "active" || item.Checked > 0:
				color = t.Success
			}
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(9).Children(func() {
				badge(c, item.ID, color, tint(color, 0.10))
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, item.Label).FillWidth().FontSize(13).SingleLine().Tooltip(item.Label)
					if detail := assistantItemDetail(item); detail != "" {
						ui.Text(c, detail).FillWidth().FontSize(11).TextColor(t.TextMuted).Tooltip(detail)
					}
				})
				ui.Text(c, assistantItemStatus(item)).FontSize(12).TextColor(color).SingleLine()
			})
		}
		if n := selected.Count - len(items); n > 0 {
			ui.Text(c, "另有 "+strconv.Itoa(n)+" 项 · 可以问我「"+hint+"」").FontSize(11).TextColor(t.TextMuted)
		}
	})
}

var assistantStates = map[string]string{
	"saved":     "已记住",
	"dependent": "等待前置任务", "blocked": "待回答", "uncertain": "需核对", "review": "待验收",
	"running": "进行中", "queued": "排队中", "waiting": "等待跟进", "failed": "失败",
	"open": "待办", "active": "监听中", "once": "单次", "recurring": "重复", "paused": "已暂停",
}

func assistantItemDetail(item gatewayapi.AssistantOverviewItem) string {
	if item.Checked <= 0 {
		return item.Detail
	}
	result := "检查正常"
	if item.Failed {
		result = "检查失败"
	}
	return strings.TrimSpace(item.Detail + " · " + time.UnixMilli(item.Checked).Local().Format("01-02 15:04") + " " + result)
}

func assistantItemStatus(item gatewayapi.AssistantOverviewItem) string {
	state := assistantStates[item.State]
	if state == "" {
		state = item.State
	}
	if item.Due > 0 && item.State != "paused" {
		if item.Failed {
			state = "待重试"
		} else if item.State == "recurring" && item.Detail != "" {
			state = "下次"
		}
		when := time.UnixMilli(item.Due).Local()
		format := "01-02 15:04"
		if when.Format(time.DateOnly) == time.Now().Format(time.DateOnly) {
			format = "15:04"
		}
		state = strings.TrimSpace(state + "  " + when.Format(format))
	}
	return state
}

func (a *App) assistantTurn(c *ui.Context, st *assistantState, name string, msg gatewayapi.AssistantMessage) {
	t := c.Theme()
	turn := a.turnColumn(c)
	turn.Children(func() {
		stamp := ""
		if msg.At > 0 {
			stamp = clock(time.UnixMilli(msg.At))
		}
		if notice := assistantNotice(msg); notice != "" {
			assistantNoticeHeader(c, notice, stamp)
		} else {
			ui.Column(c).FillWidth().Gap(3).Children(func() {
				a.promptSurface(c, false, func() {
					a.assistantMarkdown(c, st, gatewayapi.AssistantMessage{ID: "question/" + msg.ID}, msg.Text, turn)
				})
				a.messageFooter(c, stamp, a.theme != paperPalette, msg.Text, nil, nil)
			})
		}
		if msg.Pending || msg.Status == "failed" {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				if msg.Pending {
					ui.Spinner(c).Label("处理中")
					ui.Text(c, assistantStage(msg)).FontSize(12).TextColor(t.TextMuted).MinWidth(0).Grow(1).SingleLine()
				} else {
					ui.Text(c, "处理失败").FontSize(12).TextColor(t.Danger)
				}
			})
		}
		st.operationView(c, msg)
		if !msg.Pending {
			text := msg.Reply
			if msg.Reading != "" && st.originalID != msg.ID {
				text = msg.Reading
			}
			a.replySurface(c).Children(func() {
				if a.theme == paperPalette {
					ui.Text(c, name).FontSize(11).TextColor(t.TextMuted)
				}
				excerpt := assistantWatchExcerpt(msg)
				copied := msg.Reply
				if excerpt == "" {
					a.assistantMarkdown(c, st, msg, text, turn)
				} else {
					copied = excerpt
					if len(msg.Sources) != 1 {
						ui.Text(c, excerpt).FillWidth().Selectable()
					}
				}
				a.assistantSources(c, st, msg)
				a.messageFooter(c, "", false, copied, nil, func() {
					if msg.Reading != "" {
						label := "查看原文与引用"
						if st.originalID == msg.ID {
							label = "返回易读版"
						}
						if ui.Text(c, label).AlignSelf(ui.Start).FontSize(12).TextColor(t.Accent).Padding(4, 0).Clicked() {
							if st.originalID == msg.ID {
								st.originalID = ""
							} else {
								st.originalID = msg.ID
							}
						}
					}
				})
			})
		}
	})
}
