package view

import (
	"context"
	"path/filepath"
	"sort"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/egoist/mygo/ui"
)

// noWorkspace is the workspace field's empty choice. A directory and a
// workspace are alternatives, and most new conversations start in a directory.
const noWorkspace = "不使用 workspace"

// newChatState is the new-conversation window: the directory or workspace and
// the agent, model and effort the first message starts with. The session does
// not exist until that message is sent.
type newChatState struct {
	Engine    string
	Dir       string
	Workspace string
	// workspacePath is the directory the chosen workspace stands for. Editing
	// the directory afterwards releases the workspace, so the two fields
	// cannot disagree about where the session runs.
	workspacePath string
	Model         string
	Effort        string
	Draft         string
	Err           string
	sending       bool
	// focus asks the next frame to put the caret in the message, so the "+"
	// button lands on typing rather than on choosing a directory again.
	focus bool
}

// openNewChat shows the new-conversation window in place of a session. dir is
// the directory the window was opened from, empty when it was not.
func (a *App) openNewChat(dir string) {
	nc := &newChatState{Dir: strings.TrimSpace(dir), Workspace: noWorkspace, focus: true}
	if nc.Dir != "" {
		if ws := a.workspaceAt(nc.Dir); ws != "" {
			nc.Workspace, nc.workspacePath = ws, nc.Dir
		}
	}
	a.newChat = nc
	a.loadEngines()
	a.syncNewChat(nc)
	if a.win != nil {
		a.win.Invalidate()
	}
}

// loadEngines reads this machine's agent CLIs once. The window stays usable
// while the catalogs are read; the agent field fills in when they arrive.
func (a *App) loadEngines() {
	if a.enginesLoaded || a.enginesLoading {
		return
	}
	a.enginesLoading = true
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		list, err := a.src.Engines(ctx)
		a.onMain(func() {
			a.enginesLoading = false
			if err != nil {
				a.enginesErr = "读取 agent 失败: " + err.Error()
			} else {
				a.engines, a.enginesErr, a.enginesLoaded = list, "", true
				if a.newChat != nil {
					a.syncNewChat(a.newChat)
				}
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) engineInfo(id string) (source.EngineInfo, bool) {
	for _, e := range a.engines {
		if e.ID == id || e.Name == id {
			return e, true
		}
	}
	return source.EngineInfo{}, false
}

// syncNewChat repairs the choices after the engines arrive or the user changes
// the agent or workspace: the selected agent exists, the model and effort
// belong to it, and a workspace's directory is the one shown.
func (a *App) syncNewChat(nc *newChatState) {
	if nc.Engine == "" && len(a.engines) > 0 {
		nc.Engine = a.engines[0].ID
	}
	if info, ok := a.engineInfo(nc.Engine); ok {
		if nc.Model != "" && !contains(info.Models, nc.Model) {
			nc.Model = ""
		}
		if nc.Effort != "" && !contains(info.Efforts, nc.Effort) {
			nc.Effort = ""
		}
	}
	// A workspace sets the directory; editing the directory afterwards lets
	// the workspace go, because the manager would otherwise run in the
	// workspace and ignore the typed path.
	if nc.workspacePath != "" && filepath.Clean(nc.Dir) != filepath.Clean(nc.workspacePath) {
		nc.Workspace, nc.workspacePath = noWorkspace, ""
	}
	if ws := strings.TrimSpace(nc.Workspace); ws != "" && ws != noWorkspace {
		if path, ok := a.workspacePath(ws); ok && filepath.Clean(nc.Dir) != filepath.Clean(path) {
			nc.Dir, nc.workspacePath = path, ws
		}
	}
}

func (a *App) workspacePath(name string) (string, bool) {
	for _, w := range a.workspaces {
		if w.Name == name {
			return w.Path, true
		}
	}
	return "", false
}

// newChatView is the right pane while a conversation is being composed: the
// directory and workspace with search, the agent and its model and effort,
// and the first message that creates the session.
func (a *App) newChatView(c *ui.Context) {
	t := c.Theme()
	nc := a.newChat
	a.syncNewChat(nc)

	ui.Column(c).Fill().Background(t.Background).Children(func() {
		ui.Row(c).Padding(20, 32, 14, 32).Gap(12).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "新对话").FontSize(20).Bold().Grow(1)
			if ui.Button(c, "取消").Clicked() {
				a.newChat = nil
			}
		})
		ui.Divider(c)

		ui.Scroll(c).Grow(1).Padding(24, 40).Children(func() {
			ui.Column(c).Gap(16).FillWidth().Children(func() {
				a.newChatField(c, "目录", func() {
					ui.Combobox(c, &nc.Dir, a.directoryOptions()).FillWidth().
						Label("目录").Tooltip("输入以搜索目录，或直接填写路径")
				})
				a.newChatField(c, "workspace", func() {
					ui.Combobox(c, &nc.Workspace, a.workspaceOptions()).FillWidth().
						Label("workspace").Tooltip("输入以搜索 workspace；选择一个会切换目录")
				})

				ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
					a.newChatEngineChip(c, nc)
					a.newChatModelChip(c, nc)
					a.newChatEffortChip(c, nc)
					ui.Spacer(c)
					if info, ok := a.engineInfo(nc.Engine); ok {
						ui.Text(c, info.Name).FontSize(11).TextColor(t.TextMuted)
					}
				})

				if a.enginesLoading {
					ui.Text(c, "正在检测本机的 agent…").FontSize(11).TextColor(t.TextMuted)
				}
				if a.enginesErr != "" {
					ui.Text(c, a.enginesErr).FontSize(11).TextColor(t.Danger)
				}
				if nc.Err != "" {
					ui.Text(c, nc.Err).FontSize(11).TextColor(t.Danger)
				}

				ta := ui.TextArea(c, &nc.Draft).Lines(3, 10).FillWidth().
					Padding(8, 10).Background(a.colors(c).input).Border(1, t.Border).
					Radius(12).Placeholder("第一条消息：发送后创建 session")
				if nc.focus {
					ta = ta.AutoFocus()
					nc.focus = false
				}
				ta.OnTextKey(func(k ui.TextKey) bool {
					if k.Key == ui.KeyEnter && k.Mods == 0 {
						a.createSession()
						return true
					}
					return false
				})

				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "发送后会把右侧切换到新 session").FontSize(10).TextColor(t.TextMuted)
					ui.Spacer(c)
					label := "创建并发送"
					if nc.sending {
						label = "创建中…"
					}
					canSend := !nc.sending && strings.TrimSpace(nc.Draft) != "" &&
						(nc.workspacePath != "" || strings.TrimSpace(nc.Dir) != "")
					if ui.PrimaryButton(c, label).Disabled(!canSend).Clicked() && canSend {
						a.createSession()
					}
				})
			})
		})
	})
}

// newChatField labels one field above it.
func (a *App) newChatField(c *ui.Context, label string, field func()) {
	t := c.Theme()
	ui.Column(c).Gap(5).FillWidth().Children(func() {
		ui.Text(c, label).FontSize(11).TextColor(t.TextMuted)
		field()
	})
}

// newChatEngineChip chooses the agent. Its menu names the installed CLIs, and
// the choice is the engine ID the session starts with.
func (a *App) newChatEngineChip(c *ui.Context, nc *newChatState) {
	t := c.Theme()
	label := "选择 agent"
	if info, ok := a.engineInfo(nc.Engine); ok {
		label = info.Name
	}
	chip := ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(4, 9).Radius(8).
		Background(t.Surface).Border(1, t.Border).Tooltip("选择 agent")
	if chip.Hovered() {
		chip.Background(t.SurfaceHover)
	}
	chip.Children(func() {
		ui.Text(c, label).FontSize(11).TextColor(t.Text).SingleLine()
		ui.Icon(c, chevronDownMark).Size(8, 8).TextColor(t.TextMuted)
	})
	chip.Menu(func(m *ui.Menu) {
		for _, e := range a.engines {
			if m.Item(e.Name).Radio(e.ID == nc.Engine).Chosen() {
				nc.Engine = e.ID
			}
		}
	})
}

// newChatModelChip shows the model the first turn asks for. An empty choice is
// the CLI's own default; the menu says which model that is when the catalog
// knows it.
func (a *App) newChatModelChip(c *ui.Context, nc *newChatState) {
	t := c.Theme()
	info, _ := a.engineInfo(nc.Engine)
	label := "模型 · 默认"
	if nc.Model != "" {
		label = "模型 · " + nc.Model
	} else if info.DefaultModel != "" {
		label = "模型 · 默认（" + info.DefaultModel + "）"
	}
	chip := ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(4, 9).Radius(8).
		Background(t.Surface).Border(1, t.Border).Tooltip("选择模型")
	if chip.Hovered() {
		chip.Background(t.SurfaceHover)
	}
	chip.Children(func() {
		ui.Icon(c, boltMark).Size(11, 11).TextColor(t.Accent)
		ui.Text(c, label).FontSize(11).TextColor(t.Text).SingleLine()
		ui.Icon(c, chevronDownMark).Size(8, 8).TextColor(t.TextMuted)
	})
	chip.Menu(func(m *ui.Menu) {
		if m.Item("默认").Radio(nc.Model == "").Chosen() {
			nc.Model = ""
		}
		for _, model := range info.Models {
			if m.Item(model).Radio(nc.Model == model).Chosen() {
				nc.Model = model
			}
		}
	})
}

// newChatEffortChip chooses the reasoning effort; an engine without efforts
// has no chip.
func (a *App) newChatEffortChip(c *ui.Context, nc *newChatState) {
	info, ok := a.engineInfo(nc.Engine)
	if !ok || len(info.Efforts) == 0 {
		return
	}
	t := c.Theme()
	label := "推理强度 · 默认"
	if nc.Effort != "" {
		label = "推理强度 · " + effortLabel(nc.Effort)
	}
	chip := ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(4, 9).Radius(8).
		Background(t.Surface).Border(1, t.Border).Tooltip("选择推理强度")
	if chip.Hovered() {
		chip.Background(t.SurfaceHover)
	}
	chip.Children(func() {
		ui.Text(c, label).FontSize(11).TextColor(t.Text).SingleLine()
		ui.Icon(c, chevronDownMark).Size(8, 8).TextColor(t.TextMuted)
	})
	chip.Menu(func(m *ui.Menu) {
		if m.Item("默认").Radio(nc.Effort == "").Chosen() {
			nc.Effort = ""
		}
		for _, level := range info.Efforts {
			if m.Item(effortLabel(level)).Radio(nc.Effort == level).Chosen() {
				nc.Effort = level
			}
		}
	})
}

// directoryOptions are the directories this machine has sessions in, plus the
// registered workspaces' paths. The combobox filters them as the user types;
// a path that is not listed can still be typed.
func (a *App) directoryOptions() []string {
	set := map[string]bool{}
	for _, s := range a.sessions {
		if s.Remote || s.CWD == "" {
			continue
		}
		set[filepath.Clean(s.CWD)] = true
	}
	for _, w := range a.workspaces {
		if w.Path != "" {
			set[filepath.Clean(w.Path)] = true
		}
	}
	out := make([]string, 0, len(set))
	for path := range set {
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

func (a *App) workspaceOptions() []string {
	out := []string{noWorkspace}
	for _, w := range a.workspaces {
		out = append(out, w.Name)
	}
	return out
}

// createSession starts the conversation from the new-chat window. The first
// message is the session's first turn; once the source returns the session,
// the right pane switches to it and the window closes.
func (a *App) createSession() bool {
	nc := a.newChat
	if nc == nil || nc.sending {
		return false
	}
	text := strings.TrimSpace(nc.Draft)
	if text == "" {
		nc.Err = "先写第一条消息"
		return false
	}
	info, ok := a.engineInfo(nc.Engine)
	if !ok {
		nc.Err = "正在读取本机的 agent，请稍后再试"
		return false
	}
	dir := strings.TrimSpace(nc.Dir)
	ws := strings.TrimSpace(nc.Workspace)
	if ws == noWorkspace || ws == "" {
		ws = ""
	} else if _, ok := a.workspacePath(ws); !ok {
		ws = "" // typed text that is not a registered workspace
	}
	if dir == "" && ws == "" {
		nc.Err = "选择目录或 workspace"
		return false
	}
	// The workspace supplies the directory; the manager refuses both together.
	if ws != "" {
		dir = ""
	}
	req := source.NewSessionRequest{
		Engine: info.ID, Dir: dir, Workspace: ws, Text: text,
		Model: nc.Model, Effort: nc.Effort,
	}
	nc.sending, nc.Err = true, ""
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		result, err := a.src.NewSession(ctx, req)
		if err != nil {
			a.onMain(func() {
				nc.sending = false
				nc.Err = "创建 session 失败: " + err.Error()
				if a.win != nil {
					a.win.Invalidate()
				}
			})
			return
		}
		sessions, listErr := a.src.List(context.Background())
		events, evErr := a.src.Events(ctx, result.Key)
		a.onMain(func() {
			if listErr == nil {
				a.sessions = sessions
				present.SortSessions(a.sessions)
				a.listErr = ""
				a.status = a.src.Status()
			}
			if a.newChat == nc {
				a.newChat = nil
			}
			a.selected = result.Key
			a.setSelected(result.Key)
			a.detailErr = ""
			a.sendErr = ""
			a.receipt = ""
			a.draft = ""
			a.attachments = nil
			a.resetComposer(result.Key)
			if s, ok := a.session(result.Key); ok {
				if evErr == nil {
					a.applyEvents(s, events)
				} else {
					a.applyEvents(s, nil)
				}
				a.sessionModel, a.sessionEffort = s.Model, s.Effort
				a.modelChoice, a.effortChoice = s.Model, s.Effort
				if a.modelChoice == "" {
					a.modelChoice = "默认"
				}
				if a.effortChoice == "" {
					a.effortChoice = "默认"
				}
			}
			a.sending[result.Key] = true
			a.chat.FollowEnd = true
			a.scrollToLast = true
			if a.win != nil {
				a.win.Invalidate()
			}
		})
		a.watch(result.Key)
	}()
	return true
}
