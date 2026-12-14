package view

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/turnview"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// noWorkspace is the workspace field's empty choice. A directory and a
// workspace are alternatives, and most new conversations start in a directory.
const noWorkspace = "不使用 workspace"

// newChatState is the new-conversation window: the directory or workspace and
// the agent, model and effort the first message starts with. The session does
// not exist until that message is sent.
type newChatState struct {
	defaultsEngine   string
	preserveSettings bool
	Engine           string
	// Machine is the remote machine the conversation runs on; empty means
	// this one. Remote catalogs are loaded into engines rather than reusing
	// the local CLIs.
	Machine        string
	taskSource     model.Session
	engines        []source.EngineInfo
	enginesLoaded  bool
	enginesLoading bool
	enginesErr     string
	Dir            string
	Workspace      string
	// CreateWorkspace registers Dir as a workspace on Machine when the first
	// message is sent. The remote registry is not readable here, so this is
	// how a workspace is added to another machine from this window.
	CreateWorkspace  string
	editingWorkspace bool
	// workspacePath is the directory the chosen workspace stands for. Editing
	// the directory afterwards releases the workspace, so the two fields
	// cannot disagree about where the session runs.
	workspacePath string
	// workspaceAuto says the workspace was derived from Dir rather than picked
	// by the user. A session directory below the workspace's root keeps the
	// workspace as its group while the conversation still starts exactly in
	// that directory; any choice the user makes clears the flag.
	workspaceAuto bool
	// sameDir marks a window opened from an existing session's own directory.
	// Until the user picks another destination, its first message carries that
	// exact directory with no workspace, creation or worktree redirect; the
	// automatic workspace is only how the card labels it.
	sameDir     bool
	UseWorktree bool
	Worktree    string
	Model       string
	Effort      string
	Draft       string
	Attachments []string
	imageSendID imageSendIdentity
	Err         string
	// editingDir swaps the directory chip for a path input, for a directory
	// that has no session and is not a registered workspace yet.
	editingDir bool
	sending    bool
	// pendingSend keeps the first message written before the agent catalog
	// arrived. A remote machine reports its CLIs after the window opens, so
	// /new from a remote conversation would otherwise leave the prompt in a
	// window that still looks new; the turn starts when the catalog lands.
	pendingSend bool
	// focus asks the next frame to put the caret in the message, so the "+"
	// button lands on typing rather than on choosing a directory again.
	focus bool
	// forkKey is the session this window branches from; empty means a fresh
	// conversation. forkAt carries the action selected in the transcript.
	forkKey  string
	forkAt   turnview.ForkAction
	forkFrom string
	// follow keeps the session this window creates in the 关注 view, which is
	// the only difference between /new and /new-and-watch.
	follow bool
}

// openNewChat shows the new-conversation window in place of a session. dir is
// the directory the window was opened from, empty when it was not.
func (a *App) openNewChat(dir string) {
	a.openNewChatMachine(dir, "")
}

// openNewChatMachine is the same window for a remote directory: the
// conversation runs on machine, whose catalog replaces this machine's.
func (a *App) openNewChatMachine(dir, machine string) {
	a.settings = nil
	a.recap = nil
	nc := &newChatState{
		Dir: strings.TrimSpace(dir), Workspace: noWorkspace, focus: true, Machine: machine,
	}
	if nc.Dir != "" && machine == "" {
		if ws := a.workspaceAt(nc.Dir); ws != "" {
			nc.Workspace, nc.workspacePath = ws, nc.Dir
		}
	}
	a.newChat = nc
	a.slash = slashState{}
	a.quota = nil
	if machine == "" {
		a.loadEngines()
	} else {
		a.loadNewChatEngines(nc)
	}
	a.syncNewChat(nc)
	if a.win != nil {
		a.win.Invalidate()
	}
}

// openForkChat opens the new-conversation window over a session's
// message. at is the native message the branch keeps up to; draft is the text
// to put in the message box, which is the prompt itself for a user message
// and empty after an agent reply, where the user says what comes next. The
// branch is created when that message is sent, so closing the window leaves
// the original untouched and starts nothing.
func (a *App) openForkChat(s model.Session, at turnview.ForkAction, draft string) {
	if s.Key == "" {
		return
	}
	nc := &newChatState{
		Engine: s.Engine, Dir: s.CWD, Model: s.Model, Effort: s.Effort,
		Draft: draft, focus: true, preserveSettings: true, forkKey: s.Key, forkAt: at, forkFrom: s.Title,
	}
	if s.Remote {
		nc.Machine = s.Machine
	}
	// An engine without per-message forks branches at the end. With them but
	// nothing recorded before the message, there is nothing to keep: the text
	// starts a conversation of its own, which is what the branch would hold.
	if at.Fresh {
		nc.forkKey = ""
	}
	a.settings = nil
	a.recap = nil
	a.sendErr = ""
	a.newChat = nc
	a.slash = slashState{}
	a.quota = nil
	if nc.Machine == "" {
		a.loadEngines()
	} else {
		a.loadNewChatEngines(nc)
	}
	a.syncNewChat(nc)
	if a.win != nil {
		a.win.Invalidate()
	}
}

// loadNewChatEngines reads a remote machine's reported CLIs. The daemon
// uploads that catalog, so it answers quickly and describes what actually
// exists on the other machine.
func (a *App) loadNewChatEngines(nc *newChatState) {
	if nc.Machine == "" || nc.enginesLoaded || nc.enginesLoading {
		return
	}
	nc.enginesLoading = true
	a.watching.Add(1)
	a.background(func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		list, err := a.src.EnginesFor(ctx, nc.Machine)
		a.onMain(func() {
			if a.newChat != nc {
				return
			}
			nc.enginesLoading = false
			if err != nil {
				nc.enginesErr = "读取 " + nc.Machine + " 的 agent 失败: " + err.Error()
				nc.pendingSend = false
			} else {
				nc.engines, nc.enginesErr, nc.enginesLoaded = list, "", true
			}
			a.syncNewChat(nc)
			if err == nil {
				a.sendPending(nc)
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	})
}

// newChatEngines is what this window offers: this machine's catalog, or the
// remote machine's.
func (a *App) newChatEngines(nc *newChatState) []source.EngineInfo {
	if nc.Machine == "" {
		return a.engines
	}
	return nc.engines
}

func (a *App) newChatEngineInfo(nc *newChatState, id string) (source.EngineInfo, bool) {
	for _, e := range a.newChatEngines(nc) {
		if e.ID == id || e.Name == id {
			return e, true
		}
	}
	return source.EngineInfo{}, false
}

// newChatCatalogReady says whether the window has read the agent catalog it
// consults: this machine's engines, or the remote machine's own list. Until it
// has, an engine that is not in the list is missing because the answer has not
// arrived, not because the machine lacks the CLI.
func (a *App) newChatCatalogReady(nc *newChatState) bool {
	if nc.Machine == "" {
		return a.enginesLoaded
	}
	return nc.enginesLoaded
}

func (a *App) newChatCatalogErr(nc *newChatState) string {
	if nc.Machine == "" {
		return a.enginesErr
	}
	return nc.enginesErr
}

// sendPending starts the first message that was written before the catalog
// arrived. It runs from the loaders' success paths, once syncNewChat has
// validated the cloned engine, model and effort.
func (a *App) sendPending(nc *newChatState) {
	if nc == nil || !nc.pendingSend || a.newChat != nc || nc.sending || !a.newChatCatalogReady(nc) {
		return
	}
	nc.pendingSend = false
	a.createSession()
}

// loadEngines reads this machine's agent CLIs once. The window stays usable
// while the catalogs are read; the agent field fills in when they arrive.
func (a *App) loadEngines() {
	if a.enginesProbed || a.enginesLoading {
		return
	}
	// A catalog already in hand needs no read; this is the injected state the
	// tests set, and the state after a probe has answered.
	if a.enginesLoaded {
		a.enginesProbed = true
		return
	}
	// The last catalog is on disk, so the agent and model chips have choices
	// before the CLIs answer; the probe below replaces it when it finishes.
	if cached := a.src.CachedEngines(); len(cached) > 0 {
		a.engines, a.enginesLoaded = cached, true
		if a.newChat != nil {
			a.syncNewChat(a.newChat)
			a.sendPending(a.newChat)
		}
	}
	a.enginesProbed = true
	a.enginesLoading = true
	a.watching.Add(1)
	// Without a window this runs inline, so a test that asks for the engine
	// list sees it filled when the call returns, on the test's goroutine.
	a.background(func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		list, err := a.src.Engines(ctx)
		a.onMain(func() {
			a.enginesLoading = false
			if err != nil {
				a.enginesErr = "读取 agent 失败: " + err.Error()
				if a.newChat != nil && a.newChat.Machine == "" {
					a.newChat.pendingSend = false
				}
			} else {
				a.engines, a.enginesErr, a.enginesLoaded = list, "", true
				if a.newChat != nil {
					a.syncNewChat(a.newChat)
					a.sendPending(a.newChat)
				}
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	})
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
	engines := a.newChatEngines(nc)
	if nc.Engine == "" && len(engines) > 0 {
		nc.Engine = engines[0].ID
	}
	if info, ok := a.newChatEngineInfo(nc, nc.Engine); ok {
		if !nc.preserveSettings && nc.forkFrom == "" && nc.defaultsEngine != info.ID {
			defaults := a.src.AgentDefaults(nc.Machine, info.ID)
			nc.Model, nc.Effort = defaults.Model, defaults.Effort
			nc.defaultsEngine = info.ID
		}
		if nc.Model != "" && !contains(info.Models, nc.Model) {
			nc.Model = ""
		}
		if nc.Effort != "" && !contains(info.Efforts, nc.Effort) {
			nc.Effort = ""
		}
	}
	// A remote machine has its own registry, which this window does not read;
	// its conversations start from a directory.
	if nc.Machine != "" {
		nc.Workspace, nc.workspacePath = noWorkspace, ""
		return
	}
	if ws := strings.TrimSpace(nc.Workspace); ws != "" && ws != noWorkspace {
		switch path, ok := a.workspacePath(ws); {
		case !ok:
			nc.Workspace, nc.workspacePath = noWorkspace, ""
		case nc.workspacePath == "":
			nc.Dir, nc.workspacePath = path, path
			nc.workspaceAuto, nc.sameDir = false, false
		case a.workspaceAt(nc.Dir) == ws:
			nc.workspacePath = nc.Dir
		case nc.workspaceAuto && a.workspaceOwns(ws, nc.Dir):
			nc.workspacePath = nc.Dir
		default:
			nc.Workspace, nc.workspacePath = noWorkspace, ""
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

// newChatView is the right pane while a conversation is being composed. It
// is one large dialog, as the desktop clients open: the agent's mark and a
// question above, a roomy input card below it, and the directory, workspace,
// model and effort chosen in the card's own bar. The session does not exist
// until the first message is sent.
func (a *App) newChatView(c *ui.Context) {
	t := c.Theme()
	colors := a.colors(c)
	nc := a.newChat
	a.syncNewChat(nc)
	canAttach := nc.canAttach()
	barMode := a.newChatBarMode(c)
	// A narrower pane trades the dialog's generous margin for room for the
	// destination controls, as the conversation composer does.
	pagePad := a.newChatPagePad(c)

	// Esc backs out one layer at a time: an open picker closes first, then
	// the page itself. Focused fields (the directory editor, a slash query)
	// consume their own Esc before this sees it.
	if c.Shortcut(0, ui.KeyEscape) {
		if a.pickOpen != "" {
			a.pickOpen = ""
		} else {
			a.newChat = nil
			return
		}
	}

	// The page steps back so the dialog's white card is the one object on
	// it, the way the reference client's home screen puts the composer on
	// the canvas rather than on another pane.
	ui.Column(c).Fill().Background(colors.sidebar).Children(func() {
		ui.Row(c).FillWidth().Padding(12, 24).Justify(ui.End).Children(func() {
			if ui.Button(c, "取消").Clicked() {
				a.newChat = nil
			}
		})

		_, paneH := c.Size()
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			// The dialog sits in the middle of the pane while it fits, and
			// grows into a scrolling page when the window is short.
			ui.Column(c).FillWidth().MinHeight(paneH - 58).Justify(ui.Center).Children(func() {
				ui.Column(c).FillWidth().MaxWidth(newChatPageWidth).AlignSelf(ui.Center).
					Padding(40, pagePad, 40, pagePad).Gap(16).Children(func() {
					// The question is the page: which CLI answers it, and what
					// the task is. The controls stay under the input, not above.
					ui.Column(c).FillWidth().Center().Gap(12).Padding(0, 0, 8, 0).Children(func() {
						engineAvatar(c, nc.Engine, 46)
						title := "开始一个新对话"
						switch {
						case nc.forkKey != "":
							title = "从「" + nc.forkFrom + "」分支"
						case nc.forkFrom != "":
							title = "从这里分支"
						case nc.taskSource.Key != "":
							title = "发到其他工作区"
						default:
							if info, ok := a.newChatEngineInfo(nc, nc.Engine); ok {
								title = "需要 " + info.Name + " 帮你做些什么？"
							}
						}
						ui.Text(c, title).FontSize(25).FontWeight(650).LetterSpacing(-0.4).
							TextAlign(ui.Center)
						if nc.taskSource.Key != "" {
							ui.Text(c, "目标会收到这段任务说明，并使用所选目录里的文件。").
								FontSize(12).TextColor(t.TextMuted)
							if ui.Button(c, "带入上一条提问").Clicked() {
								if prompt, _ := a.sourceLastUserTurn(nc.taskSource); prompt != "" {
									if strings.TrimSpace(nc.Draft) != "" {
										nc.Draft += "\n\n上一条提问\n"
									}
									nc.Draft += prompt
								}
							}
						}
					})

					skills, agentName := a.newChatSkills(nc)
					commands := a.newChatSlashCommands(nc)
					items := slashItems(commands, skills)
					panel := composerPanel(c).MaxWidth(newChatCardWidth)
					panel.Children(func() {
						if len(nc.Attachments) > 0 {
							a.attachmentRowFor(c, &nc.Attachments)
						}
						ta := a.composerInput(c, &nc.Draft, nc.Engine, 7).
							Tooltip("Enter 创建并发送 · Shift+Enter 换行 · / 唤起指令与技能")
						if canAttach {
							ta = ta.Tooltip("Enter 创建并发送 · Shift+Enter 换行 · / 唤起指令与技能 · ⌘V 粘贴图片").OnPaste(func(string) bool {
								return a.takePasteInto(&nc.Attachments, &nc.Err)
							})
							c.OnShortcut(ui.Cmd, ui.KeyV, func() {
								a.takePasteInto(&nc.Attachments, &nc.Err)
							})
						}
						if nc.focus {
							ta = ta.AutoFocus()
							nc.focus = false
						}
						ta = ta.OnTextKey(func(k ui.TextKey) bool {
							if a.slashKey(k, items, &nc.Draft) {
								return true
							}
							if k.Key == ui.KeyEnter && k.Mods == 0 {
								// A complete window command runs here instead of
								// becoming the first message of the session. It
								// counts only at the start, like in a conversation.
								if command, args, ok := slashCommandAt(commands, k.Text()); ok {
									k.SetText("")
									nc.Draft = ""
									a.slash = slashState{}
									a.invalidate()
									command.run(args)
									return true
								}
								a.createSession()
								return true
							}
							return false
						})
						ta = a.applySlashCaret(ta)
						a.slashMenu(c, ta, agentName, items, &nc.Draft)
						a.quotaMenu(c, ta, nc.Engine)

						workspaceLabel := ""
						barGap := float32(6)
						if barMode == newChatBarOneLine {
							// One line spends its spare points on the controls:
							// a 4pt gap is what lets the destination chips sit
							// beside the actions in a 1180-point window.
							barGap = 4
						}
						bar := ui.Row(c).FillWidth().Gap(barGap).AlignItems(ui.Center)
						if barMode != newChatBarOneLine {
							// Each row below fills the bar, so the next one
							// wraps onto its own line; the send button is
							// never pushed out.
							bar.Wrap()
						}
						bar.Children(func() {
							if nc.forkFrom != "" {
								ui.Text(c, a.forkContext(nc)).FontSize(10.5).
									TextColor(t.TextMuted).SingleLine().Grow(1).MinWidth(0).Tooltip(nc.Dir)
								a.newChatSendButton(c, nc)
								return
							}
							selectors := func() {
								a.newChatMachineChip(c, nc)
								workspaceLabel = a.newChatWorkspaceChip(c, nc)
								a.newChatEngineChip(c, nc)
								a.newChatModelChip(c, nc)
							}
							actions := func() {
								if canAttach {
									a.attachButtonFor(c, nc)
									a.pasteImageButtonFor(c, nc)
								}
								a.newChatEffortChip(c, nc)
								a.newChatWorktreeChip(c, nc)
								ui.Spacer(c)
								a.newChatSendButton(c, nc)
							}
							switch barMode {
							case newChatBarNarrow:
								// Agent and model keep their full names on the
								// first line; the destination, effort,
								// attachments and worktree take the second, with
								// the send action pinned at its right edge.
								ui.Row(c).FillWidth().Gap(barGap).AlignItems(ui.Center).
									MinHeight(32).Children(func() {
									a.newChatEngineChip(c, nc)
									a.newChatModelChip(c, nc)
								})
								ui.Row(c).FillWidth().Gap(barGap).AlignItems(ui.Center).
									MinHeight(32).Children(func() {
									secondary := ui.Row(c).Grow(1).Shrink(1).
										MinWidth(0).Gap(barGap).AlignItems(ui.Center).Wrap()
									secondary.Children(func() {
										a.newChatMachineChip(c, nc)
										workspaceLabel = a.newChatWorkspaceChip(c, nc)
										if canAttach {
											a.attachButtonFor(c, nc)
											a.pasteImageButtonFor(c, nc)
										}
										a.newChatEffortChip(c, nc)
										a.newChatWorktreeChip(c, nc)
									})
									a.newChatSendButton(c, nc)
								})
							case newChatBarTwoLine:
								// All four selectors still fit one line; the
								// actions take the next, with the send at its end.
								ui.Row(c).FillWidth().Gap(barGap).AlignItems(ui.Center).
									MinHeight(32).Children(selectors)
								ui.Row(c).FillWidth().Gap(barGap).AlignItems(ui.Center).
									MinHeight(32).Children(actions)
							default:
								// The selectors take the room they need and the
								// actions sit at the end of one bar.
								ui.Row(c).Grow(1).Shrink(1).MinWidth(0).Gap(barGap).
									AlignItems(ui.Center).Children(selectors)
								ui.Row(c).Gap(barGap).AlignItems(ui.Center).MinHeight(32).Children(actions)
							}
						})

						if nc.forkFrom != "" {
							switch {
							case nc.forkKey == "":
								ui.Text(c, "这条消息之前没有内容，发送后会开一个新对话。").
									FontSize(10.5).TextColor(t.TextMuted)
							case nc.forkAt.Copy && nc.forkAt.Target.Kind == engine.ForkBefore:
								ui.Text(c, "新聊天将带上这条提问之前的对话、已保存的图片、思考记录和工具结果。").
									FontSize(10.5).TextColor(t.TextMuted)
							case nc.forkAt.Copy:
								ui.Text(c, "新聊天将带上截至这条回复的对话、已保存的图片、思考记录和工具结果。").
									FontSize(10.5).TextColor(t.TextMuted)
							case nc.forkAt.Target.Kind == engine.ForkBefore:
								ui.Text(c, "新聊天将保留这条提问之前的对话。").FontSize(10.5).TextColor(t.TextMuted)
							case nc.forkAt.Target.Kind != engine.ForkEnd:
								ui.Text(c, "新对话保留到这条消息为止，原对话不受影响。").
									FontSize(10.5).TextColor(t.TextMuted)
							default:
								ui.Text(c, "新聊天从会话末尾分支，保留整段对话。").
									FontSize(10.5).TextColor(t.TextMuted)
							}
						} else if nc.editingDir {
							a.newChatDirEditor(c, nc)
						} else {
							if nc.Dir != "" {
								location := nc.Dir
								if nc.Machine != "" {
									location = nc.Machine + " · " + nc.Dir
									if workspaceLabel != "" {
										location = nc.Machine + " · " + workspaceLabel + " · " + nc.Dir
									}
								}
								ui.Text(c, location).FontSize(10.5).TextColor(t.TextMuted).SingleLine().Tooltip(location)
							}
							if nc.Machine != "" && nc.editingWorkspace {
								a.newChatWorkspaceNameEditor(c, nc)
							}
							if nc.UseWorktree && nc.Machine == "" && isGitRepositoryDir(nc.Dir) {
								ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
									ui.TextInput(c, &nc.Worktree).Grow(1).Padding(4, 8).Radius(7).
										Border(1, t.Border).Background(t.Surface).
										Placeholder("Worktree / 分支名称（留空自动生成）")
								})
							}
						}

						if nc.Err != "" {
							ui.Text(c, nc.Err).FontSize(11).TextColor(t.Danger)
						} else if a.machineOffline(nc.Machine) {
							ui.Text(c, nc.Machine+" 已离线，草稿已保留。").FontSize(11).TextColor(t.TextMuted)
						}
						if nc.enginesLoading {
							ui.Text(c, "正在读取 "+nc.Machine+" 的 agent…").FontSize(11).TextColor(t.TextMuted)
						} else if nc.enginesErr != "" {
							ui.Text(c, nc.enginesErr).FontSize(11).TextColor(t.Danger)
						} else if nc.Machine == "" && a.enginesLoading {
							ui.Text(c, "正在检测本机的 agent…").FontSize(11).TextColor(t.TextMuted)
						}
						if nc.Machine == "" && a.enginesErr != "" {
							ui.Text(c, a.enginesErr).FontSize(11).TextColor(t.Danger)
						}
					})
					if canAttach {
						if files := panel.DroppedFiles(); len(files) > 0 {
							a.addAttachmentsTo(&nc.Attachments, files)
						}
					}
				})
			})
		})
	})
}

// The new-conversation dialog is wide enough on a large screen for the
// agent, model and thinking triggers to keep their full names on one line
// beside the actions. A narrower pane stacks the destination controls
// instead of clipping those names.
const (
	newChatPageWidth = 980
	newChatCardWidth = 900
)

// The toolbar's three arrangements. The triggers keep their full names in
// all of them: the destination chips join them on one line while the card
// has the room, sit on a line of their own when only the selectors fit, and
// leave the agent and model their own line in a narrow pane.
const (
	newChatBarOneLine = iota
	newChatBarTwoLine
	newChatBarNarrow
)

// newChatPagePad is the dialog's side margin: the generous 40 while the page
// can still reach its full width, and 14 when the pane is narrower than that,
// so the toolbar gets the difference instead of the margin.
func (a *App) newChatPagePad(c *ui.Context) float32 {
	if a.mainPaneWidth(c) < newChatPageWidth {
		return 14
	}
	return 40
}

// newChatCardInner is the width the card's toolbar has to work with.
func (a *App) newChatCardInner(c *ui.Context) float32 {
	page := min(a.mainPaneWidth(c), newChatPageWidth)
	return min(page-2*a.newChatPagePad(c), newChatCardWidth) - 28
}

// newChatBarMode picks the toolbar's arrangement from the room it has. The
// one-line bar spends 4pt between controls; the agent, its model and the
// effort need about 800 points for their full names, so a card that narrow
// is where the destination chips move to their own line. The 850-point rule
// this replaces treated a 1180-point window, whose card is wide enough, as
// if it were the 760-point one.
func (a *App) newChatBarMode(c *ui.Context) int {
	inner := a.newChatCardInner(c)
	switch {
	case inner >= 800:
		return newChatBarOneLine
	case inner >= 540:
		// The four selectors still fit one line together; the actions take
		// the next one instead of splitting the destination chips.
		return newChatBarTwoLine
	default:
		return newChatBarNarrow
	}
}

// forkContext names the agent and place a branch keeps from its source. The
// branch window has no pickers: the engine and directory are the ones the
// messages being kept belong to.
func (a *App) forkContext(nc *newChatState) string {
	name := nc.Engine
	if info, ok := a.newChatEngineInfo(nc, nc.Engine); ok {
		name = info.Name
	}
	parts := []string{name}
	if nc.Dir != "" {
		parts = append(parts, shortPath(nc.Dir))
	}
	if nc.Machine != "" {
		parts = append(parts, "远端 · "+nc.Machine)
	}
	return strings.Join(parts, " · ")
}

// newChatSendButton is the card's round send action. It waits for a message
// and a directory, as createSession does.
func (nc *newChatState) canAttach() bool {
	return nc != nil && nc.forkKey == "" && nc.taskSource.Key == ""
}

func (a *App) newChatSendButton(c *ui.Context, nc *newChatState) {
	t := c.Theme()
	hasContent := strings.TrimSpace(nc.Draft) != "" || (nc.canAttach() && len(nc.Attachments) > 0)
	canSend := !nc.sending && !a.machineOffline(nc.Machine) && hasContent &&
		(nc.workspacePath != "" || strings.TrimSpace(nc.Dir) != "")
	bg, fg := t.SurfaceHover, t.TextMuted
	if canSend {
		bg, fg = t.Text, t.Background
	}
	label := "创建并发送"
	if nc.forkKey != "" {
		label = "创建分支"
	}
	btn := ui.Row(c).Width(30).Height(30).Radius(15).
		Justify(ui.Center).AlignItems(ui.Center).
		Background(bg).Label(label).Tooltip(label)
	if canSend && btn.Hovered() {
		btn.Background(t.Text.Mix(t.Background, 0.18))
	}
	btn.Children(func() {
		ui.Icon(c, arrowUpMark).Size(14, 14).TextColor(fg)
	})
	if canSend && btn.Clicked() {
		a.createSession()
	}
}

// newChatEngineChip chooses the agent. Its panel names the installed CLIs,
// and the choice is the engine ID the session starts with.
func (a *App) newChatEngineChip(c *ui.Context, nc *newChatState) {
	label := "选择 agent"
	if info, ok := a.newChatEngineInfo(nc, nc.Engine); ok {
		label = info.Name
	}
	engines := a.newChatEngines(nc)
	opts := make([]pickOption, 0, len(engines))
	for _, e := range engines {
		opts = append(opts, pickOption{label: e.Name, value: e.ID, engine: e.ID, checked: e.ID == nc.Engine})
	}
	a.pickChip(c, "new-engine", label, "选择 Agent", pickSpec{
		large: true, engine: nc.Engine,
		min: 140, max: 260, triggerMax: 170,
		sections: []pickSection{{options: opts}},
	}, func(v string) { nc.Engine = v; a.syncNewChat(nc) })
}

// newChatModelChip shows the model the first turn asks for. An empty choice is
// the CLI's own default, whose name is the row's note when the catalog knows
// it; the panel is searchable like the conversation's model select.
func (a *App) newChatModelChip(c *ui.Context, nc *newChatState) {
	info, _ := a.newChatEngineInfo(nc, nc.Engine)
	a.startModelChip(c, "new-model", info, &nc.Model, true)
}

func (a *App) startModelChip(c *ui.Context, id string, info source.EngineInfo, choice *string, large bool) {
	label := "默认"
	if *choice != "" {
		label = *choice
	} else if info.DefaultModel != "" {
		label = "默认（" + info.DefaultModel + "）"
	} else if large {
		label = "模型 · 默认"
	}
	opts := []pickOption{{label: "默认", value: "", note: info.DefaultModel, checked: *choice == ""}}
	for _, model := range info.Models {
		opts = append(opts, pickOption{label: model, value: model, checked: model == *choice})
	}
	a.pickChip(c, id, label, "选择模型", pickSpec{
		search: true, placeholder: "搜索模型", large: large,
		min: 180, max: 320, triggerMax: 170,
		sections: []pickSection{{options: opts}},
	}, func(v string) { *choice = v })
}

// newChatEffortChip chooses the reasoning effort; an engine without efforts
// has no chip.
func (a *App) newChatEffortChip(c *ui.Context, nc *newChatState) {
	info, _ := a.newChatEngineInfo(nc, nc.Engine)
	a.startEffortChip(c, "new-effort", info.Efforts, &nc.Effort, true)
}

func (a *App) startEffortChip(c *ui.Context, id string, levels []string, choice *string, large bool) {
	if len(levels) == 0 {
		return
	}
	label := "默认"
	if *choice != "" {
		label = effortLabel(*choice)
	}
	opts := []pickOption{{label: "默认", value: "", checked: *choice == ""}}
	for _, level := range levels {
		opts = append(opts, pickOption{
			label: effortLabel(level), value: level, checked: level == *choice,
		})
	}
	display := label
	if id == "new-effort" {
		// The new-conversation card shows the model and effort defaults side
		// by side; naming the effort keeps them apart.
		display = "推理 · " + label
	}
	a.pickChip(c, id, display, "推理强度："+label, pickSpec{
		large: large, min: 96, max: 180, triggerMax: 120,
		sections: []pickSection{{options: opts}},
	}, func(v string) { *choice = v })
}

// pickNewChatDir opens the system directory panel. It blocks, so it runs off
// the window thread. A remote conversation stays on that machine's paths.
func (a *App) pickNewChatDir(nc *newChatState) {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:    a.win,
			Title:     "选择会话目录",
			Directory: true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		a.onMain(func() {
			if a.newChat != nc {
				return
			}
			nc.Dir = paths[0]
			nc.editingDir = false
			nc.workspaceAuto, nc.sameDir = false, false
			a.syncNewChat(nc)
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// newChatDirEditor replaces the directory select with a path field, for a
// directory that has no session and is not a registered workspace yet.
func (a *App) newChatDirEditor(c *ui.Context, nc *newChatState) {
	t := c.Theme()
	ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
		input := ui.TextInput(c, &nc.Dir).Grow(1).Padding(4, 8).Radius(7).
			Border(1, t.Border).Background(t.Surface).
			Placeholder("目录路径，如 ~/src/project").AutoFocus()
		input.OnTextKey(func(k ui.TextKey) bool {
			switch k.Key {
			case ui.KeyEnter:
				nc.editingDir = false
				nc.workspaceAuto, nc.sameDir = false, false
				if nc.Machine != "" {
					nc.CreateWorkspace, nc.editingWorkspace = "", false
				}
				a.syncNewChat(nc)
				return true
			case ui.KeyEscape:
				nc.editingDir = false
				return true
			}
			return false
		})
		if ui.Text(c, "完成").FontSize(10.5).TextColor(t.Text).
			Padding(4, 10).Radius(7).Background(t.SurfaceHover).Clicked() {
			nc.editingDir = false
			nc.workspaceAuto, nc.sameDir = false, false
			if nc.Machine != "" {
				nc.CreateWorkspace, nc.editingWorkspace = "", false
			}
			a.syncNewChat(nc)
		}
	})
}

// newChatWorkspaceChip lists the selected environment's workspaces and directories.
func (a *App) newChatWorkspaceChip(c *ui.Context, nc *newChatState) string {
	dir := strings.TrimSpace(nc.Dir)
	label, tip := "选择工作区", "选择当前环境的工作区或运行目录"
	if dir != "" {
		label, tip = filepath.Base(dir), dir
	}
	var workspaces []pickOption
	var directories []string
	if nc.Machine != "" {
		workspaces = a.remoteNewChatWorkspaces(nc)
		directories = a.directoryOptionsFor(nc.Machine)
	} else {
		for _, w := range a.workspaces {
			if nc.taskSource.Key != "" && a.sameTaskWorkspace(nc, w.Path) {
				continue
			}
			workspaces = append(workspaces, pickOption{
				label: w.Name, value: "workspace:" + w.Name, tip: w.Path, checked: w.Name == nc.Workspace,
			})
		}
		directories = a.directoryOptions()
	}
	registered := false
	workspacePaths := make(map[string]bool, len(workspaces))
	for i := range workspaces {
		option := &workspaces[i]
		if nc.Machine != "" {
			option.value = "dir:" + option.value
		}
		if option.tip != "" {
			workspacePaths[filepath.Clean(option.tip)] = true
		}
		if option.checked {
			label, registered = option.label, true
		}
	}
	if nc.CreateWorkspace != "" {
		label = nc.CreateWorkspace
	}

	var paths []pickOption
	for _, path := range directories {
		if workspacePaths[filepath.Clean(path)] || (nc.taskSource.Key != "" && a.sameTaskWorkspace(nc, path)) {
			continue
		}
		paths = append(paths, pickOption{
			label: shortPath(path), value: "dir:" + path, tip: path,
			checked: !registered && dir != "" && filepath.Clean(path) == filepath.Clean(dir),
		})
	}
	actions := []pickAction{{label: "输入目录路径…", run: func() { nc.editingDir = true }}}
	if nc.Machine == "" {
		actions = append(actions, pickAction{label: "在访达中选择目录…", run: func() { a.pickNewChatDir(nc) }})
	} else if dir != "" && !registered {
		actions = append(actions, pickAction{label: "登记当前目录为工作区…", run: func() {
			nc.sameDir, nc.workspaceAuto = false, false
			if nc.CreateWorkspace == "" {
				nc.CreateWorkspace = baseName(nc.Dir)
			}
			nc.editingWorkspace = true
		}})
	}
	a.pickChip(c, "workspace", label, tip, pickSpec{
		search: true, placeholder: "搜索工作区或目录", min: 190, max: 440, triggerMax: 112, compact: true,
		sections: []pickSection{{title: "工作区", options: workspaces}, {title: "目录", options: paths}},
		actions:  actions,
	}, func(choice string) {
		nc.editingDir = false
		nc.workspaceAuto, nc.sameDir = false, false
		nc.CreateWorkspace, nc.editingWorkspace = "", false
		if name, ok := strings.CutPrefix(choice, "workspace:"); ok {
			nc.Workspace, nc.workspacePath = name, ""
		} else if path, ok := strings.CutPrefix(choice, "dir:"); ok {
			nc.Dir = path
			if nc.Machine == "" {
				nc.Workspace, nc.workspacePath = noWorkspace, ""
				if name := a.workspaceAt(path); name != "" {
					nc.Workspace, nc.workspacePath = name, path
				}
			}
		}
		a.syncNewChat(nc)
	})
	if registered || nc.CreateWorkspace != "" {
		return label
	}
	return ""
}

// newChatWorkspaceNameEditor names the workspace the first message creates on
// the remote machine.
func (a *App) newChatWorkspaceNameEditor(c *ui.Context, nc *newChatState) {
	t := c.Theme()
	ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
		input := ui.TextInput(c, &nc.CreateWorkspace).Grow(1).Padding(4, 8).Radius(7).
			Border(1, t.Border).Background(t.Surface).
			Placeholder("workspace 名称").AutoFocus()
		input.OnTextKey(func(k ui.TextKey) bool {
			switch k.Key {
			case ui.KeyEnter:
				nc.editingWorkspace = false
				return true
			case ui.KeyEscape:
				nc.editingWorkspace = false
				return true
			}
			return false
		})
		if ui.Text(c, "完成").FontSize(10.5).TextColor(t.Text).
			Padding(4, 10).Radius(7).Background(t.SurfaceHover).Clicked() {
			nc.editingWorkspace = false
		}
		if ui.Text(c, "取消").FontSize(10.5).TextColor(t.TextMuted).
			Padding(4, 8).Radius(7).Clicked() {
			nc.CreateWorkspace, nc.editingWorkspace = "", false
		}
	})
}

func (a *App) newChatWorktreeChip(c *ui.Context, nc *newChatState) {
	if nc.Machine != "" || !isGitRepositoryDir(nc.Dir) {
		return
	}
	label := "共用目录"
	if nc.UseWorktree {
		label = "独立 Worktree"
	}
	opts := []pickOption{
		{label: "共用工作目录", value: "shared", checked: !nc.UseWorktree},
		{label: "新建独立 Worktree", value: "worktree", checked: nc.UseWorktree},
	}
	a.pickChip(c, "new-worktree", label, "在 Git 仓库中启用独立 Worktree 隔离改动", pickSpec{
		min: 150, max: 240, compact: true,
		sections: []pickSection{{options: opts}},
	}, func(v string) {
		nc.UseWorktree = v == "worktree"
		nc.workspaceAuto, nc.sameDir = false, false
	})
}

func isGitRepositoryDir(dir string) bool {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return false
	}
	cur := filepath.Clean(dir)
	for {
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

func defaultWorktreeName(prefix string) string {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		prefix = "wt"
	}
	return fmt.Sprintf("%s-%s", prefix, time.Now().Format("0102-150405"))
}

// directoryOptions are the directories this machine has sessions in, plus the
// registered workspaces' paths. The menu lists them; a path that is not
// listed can still be typed.
func (a *App) directoryOptions() []string {
	set := map[string]bool{}
	for _, s := range a.sessions {
		if s.Remote || s.CWD == "" {
			continue
		}
		set[filepath.Clean(s.CWD)] = true
	}
	for _, w := range a.workspaces {
		for _, path := range w.Directories() {
			if path != "" {
				set[filepath.Clean(path)] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for path := range set {
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

// directoryOptionsFor lists the directories a remote machine has sessions in;
// the local tree and workspace registry say nothing about it.
func (a *App) directoryOptionsFor(machine string) []string {
	set := map[string]bool{}
	for _, s := range a.sessions {
		if !s.Remote || s.Machine != machine || s.CWD == "" {
			continue
		}
		set[filepath.Clean(s.CWD)] = true
	}
	out := make([]string, 0, len(set))
	for path := range set {
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

func containsSession(sessions []model.Session, key string) bool {
	for _, s := range sessions {
		if s.Key == key {
			return true
		}
	}
	return false
}

// createSession starts the conversation from the new-chat window. The first
// message is the session's first turn; once the source returns the session,
// the right pane switches to it and the window closes.
func (a *App) createSession() bool {
	nc := a.newChat
	if nc == nil || nc.sending {
		return false
	}
	if a.machineOffline(nc.Machine) {
		nc.Err = nc.Machine + " 已离线，草稿已保留。"
		return false
	}
	text := strings.TrimSpace(nc.Draft)
	var images, files []string
	if nc.canAttach() {
		images, files = splitAttachments(nc.Attachments)
	}
	if nc.Machine != "" && len(files) > 0 {
		nc.Err = "发送到远端会话只支持上传图片。请移除其他本机附件。"
		return false
	}
	if text == "" && len(images) == 0 && len(files) == 0 {
		if nc.forkKey != "" {
			nc.Err = "写下分支之后要发送的消息"
		} else {
			nc.Err = "先写第一条消息"
		}
		return false
	}
	// Ask whether the catalog exists before looking in it. A remote machine's
	// CLIs are read after the window opens, so the loader may publish them
	// between the two checks; reading readiness first means that interleaving
	// waits for the catalog instead of reporting an agent that did arrive.
	if !a.newChatCatalogReady(nc) && a.newChatCatalogErr(nc) == "" {
		// The catalog may still be on its way. That is the normal case for a
		// remote machine, whose CLIs are read after the window opens: keep the
		// message and start the turn when they arrive, instead of failing and
		// leaving /new's prompt in a window that still looks new.
		nc.pendingSend, nc.Err = true, ""
		if a.win != nil {
			a.win.Invalidate()
		}
		return true
	}
	info, ok := a.newChatEngineInfo(nc, nc.Engine)
	if !ok {
		if err := a.newChatCatalogErr(nc); err != "" {
			nc.Err = err
		} else if nc.Machine != "" {
			nc.Err = nc.Machine + " 上没有 agent：" + nc.Engine
		} else {
			nc.Err = "本机没有 agent：" + nc.Engine
		}
		return false
	}
	nc.pendingSend = false
	text = hoistSkill(text, info.Skills)
	prompt := attachmentPrompt(text, images, files)
	dir := strings.TrimSpace(nc.Dir)
	ws := strings.TrimSpace(nc.Workspace)
	create := ""
	if nc.Machine != "" {
		create = strings.TrimSpace(nc.CreateWorkspace)
	}
	worktree := ""
	if nc.sameDir && !nc.UseWorktree && create == "" {
		// A same-directory launch starts at the exact directory it was
		// opened on. Its automatic workspace is only a label; sending the
		// workspace or a redirect could move the session if the registry
		// changes before the first message is sent.
		ws, create = "", ""
		if dir == "" {
			nc.Err = "选择目录或 workspace"
			return false
		}
	} else {
		if create != "" {
			// The new workspace is the location; it is registered at Dir.
			ws = ""
		} else if primary, ok := a.workspacePath(ws); ok && (dir == "" || filepath.Clean(primary) == filepath.Clean(dir)) {
			dir = ""
		} else {
			// An explicit secondary directory must reach the manager as CWD.
			ws = ""
		}
		if create != "" && dir == "" {
			nc.Err = "创建 workspace 需要一个目录"
			return false
		}
		if dir == "" && ws == "" {
			nc.Err = "选择目录或 workspace"
			return false
		}
		if nc.UseWorktree && (nc.Machine != "" || isGitRepositoryDir(nc.Dir)) {
			worktree = strings.TrimSpace(nc.Worktree)
			if worktree == "" {
				worktree = defaultWorktreeName(info.ID)
			}
		}
	}
	if nc.taskSource.Key != "" {
		targetDir := dir
		if targetDir == "" {
			targetDir = nc.Dir
		}
		if a.sameTaskWorkspace(nc, targetDir) {
			nc.Err = "请选择其他工作区，或在原对话中使用「交接任务」。"
			return false
		}
	}
	req := source.NewSessionRequest{
		Engine: info.ID, Machine: nc.Machine, Dir: dir, Workspace: ws,
		CreateWorkspace: create, Worktree: worktree, Text: prompt,
		Images: images, Model: nc.Model, Effort: nc.Effort,
	}
	req.RequestID = nc.imageSendID.request(req, images)
	nc.Err = ""
	// The session opens at once as a shell: its row and the first message are
	// on screen while the source starts the agent in the background.
	a.startSessionShell(nc, info, text, prompt, images, req)
	return true
}
