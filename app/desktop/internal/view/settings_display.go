package view

import (
	"math"
	"strconv"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

type displayPrefs interface {
	DisplayPreferences() source.DisplayPreferences
	SetDisplayPreferences(source.DisplayPreferences) error
}

// Only one write is in flight. Rapid stepper clicks collapse into the newest
// snapshot rather than allowing an older write to land last.
func (a *App) saveDisplay() {
	prefs, ok := a.src.(displayPrefs)
	if !ok || a.savingDisplay {
		return
	}
	next := a.display
	a.savingDisplay = true
	a.displayError = ""
	a.background(func() {
		err := prefs.SetDisplayPreferences(next)
		a.onMain(func() {
			a.savingDisplay = false
			if a.display != next {
				a.saveDisplay()
			} else if err != nil {
				a.displayError = "未能保存到本机，本次调整仍然有效"
			}
			a.invalidate()
		})
	})
}

func (a *App) chatWidth() float32 {
	switch a.display.Appearance.Width {
	case "wide":
		return 1160
	case "full":
		return max(a.layoutWidth, conversationWidth)
	default:
		return conversationWidth
	}
}

func applyAppearance(th *markdown.Theme, p source.ChatAppearance) {
	if p.FontSize >= 12 && p.FontSize <= 20 {
		th.FontSize = p.FontSize
	}
	if p.CodeSize >= 10 && p.CodeSize <= 20 {
		th.CodeSize = p.CodeSize / th.FontSize
	}
	if p.LineHeight >= 1.2 && p.LineHeight <= 2 {
		th.LineHeight = p.LineHeight
	}
	if p.Monospace {
		th.Font = "monospace"
	}
}

func (a *App) sendHint() string {
	if a.display.Behavior.PreferSteer {
		return "Enter 发送 · 运行时优先加入本轮 · Ctrl+Enter 排队 · Shift+Enter 换行 · / 唤起指令与技能 · ⌘V 粘贴图片"
	}
	return "Enter 发送 · Shift+Enter 换行 · Ctrl+Enter 加入本轮 · / 唤起指令与技能 · ⌘V 粘贴图片"
}

func preferenceGroup(c *ui.Context, title string, body func()) {
	ui.Column(c).FillWidth().Gap(10).Children(func() {
		ui.Text(c, title).FontSize(14).FontWeight(600)
		ui.Column(c).FillWidth().Border(1, c.Theme().Border).Radius(12).Padding(2, 18).Children(body)
	})
}

func preferenceRow(c *ui.Context, title, hint string, control func()) {
	ui.Row(c).FillWidth().Gap(14).AlignItems(ui.Center).Padding(12, 0).Children(func() {
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(3).Children(func() {
			ui.Text(c, title).FontSize(13.5).FontWeight(550)
			ui.Text(c, hint).FontSize(12).TextColor(c.Theme().TextMuted).FillWidth()
		})
		control()
	})
}

func preferenceToggle(c *ui.Context, title, hint string, value *bool) {
	preferenceRow(c, title, hint, func() { ui.Switch(c, value).Label("开关 · " + title) })
}

func preferenceNumber(c *ui.Context, title, hint string, value *float32, current, lo, hi, step float32, automatic bool) {
	preferenceRow(c, title, hint, func() {
		ui.Row(c).AlignItems(ui.Center).Gap(2).Padding(2).Border(1, c.Theme().Border).Radius(8).Shrink(0).Children(func() {
			if ui.Button(c, "−").Padding(0).Height(26).FontSize(15).Border(0, c.Theme().Surface).Background(tint(c.Theme().Text, .045)).Label("减小" + title).Disabled(current <= lo).Width(26).Clicked() {
				*value = max(lo, current-step)
			}
			label := strconv.FormatFloat(math.Round(float64(current)*100)/100, 'f', -1, 64)
			if automatic {
				label = "自动"
			}
			ui.Text(c, label).FontSize(12.5).Width(52).TextAlign(ui.Center)
			if ui.Button(c, "+").Padding(0).Height(26).FontSize(15).Border(0, c.Theme().Surface).Background(tint(c.Theme().Text, .045)).Label("增大" + title).Disabled(current >= hi).Width(26).Clicked() {
				*value = min(hi, current+step)
			}
		})
	})
}

// Miniature windows use the same palettes as the conversation view.
func (a *App) appearanceSettings(c *ui.Context) {
	t, ink := c.Theme(), a.colors(c).action
	preferenceGroup(c, "外观", func() {
		ui.Row(c).FillWidth().Gap(12).Padding(16, 0).Children(func() {
			for _, name := range []string{autoPalette, defaultPalette, "enconvo-dark", paperPalette} {
				label := appearanceLabel(name)
				selected := a.theme == name
				btn := ui.ButtonBase(c).Column().Grow(1).Basis(0).MinWidth(0).Gap(8).AlignItems(ui.Center).Label(label).Selected(selected).Background(c.Theme().Background)
				btn.Children(func() {
					edge := t.Border
					if selected {
						edge = ink
					} else if btn.Hovered() {
						edge = t.TextMuted
					}
					ui.Row(c).FillWidth().Height(78).Clip().Radius(8).Border(1.5, edge).Children(func() {
						p := colorsFor(name, false)
						ui.Column(c).WidthPercent(29).FillHeight().Background(p.sidebar).Gap(6).Padding(11, 6).Children(func() {
							for i := 0; i < 3; i++ {
								color := tint(p.muted, .22)
								if i == 1 {
									color = tint(p.action, .52)
								}
								ui.Box(c).FillWidth().Height(5).Radius(3).Background(color)
							}
						})
						if name == autoPalette {
							p = colorsFor(name, true)
						}
						ui.Column(c).Grow(1).FillHeight().Padding(10).Gap(5).Background(p.bg).Children(func() {
							ui.Box(c).WidthPercent(56).Height(9).Radius(5).Background(p.bubble).AlignSelf(ui.End)
							ui.Box(c).WidthPercent(86).Height(4).Radius(2).Background(tint(p.text, .38))
							ui.Box(c).WidthPercent(60).Height(4).Radius(2).Background(tint(p.text, .22))
							ui.Spacer(c)
							ui.Box(c).FillWidth().Height(12).Radius(4).Background(p.input).Border(1, p.border)
						})
					})
					ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
						if selected {
							ui.Icon(c, checkMark).Size(13, 13).TextColor(ink)
						}
						title := ui.Text(c, label).FontSize(12.5).SingleLine()
						if selected {
							title.TextColor(ink).FontWeight(600)
						}
					})
				})
				if btn.Clicked() {
					a.setTheme(name)
				}
			}
		})
		ui.Divider(c)
		preferenceRow(c, "用户气泡", "选择自己发送的消息背景色。", func() {
			idx := 0
			if a.bubbleStyle == "gray" {
				idx = 1
			}
			if ui.Segmented(c, &idx, "蓝色", "灰色").Changed() {
				a.setBubbleStyle([]string{"", "gray"}[idx])
			}
		})
	})
}

func (a *App) settingsConversation(c *ui.Context) {
	before := a.display
	p := &a.display.Appearance
	th := a.md.Theme
	preferenceGroup(c, "对话外观", func() {
		preferenceRow(c, "字体", "应用到消息正文和输入框。", func() {
			index := 0
			if p.Monospace {
				index = 1
			}
			if ui.Segmented(c, &index, "系统", "等宽").Changed() {
				p.Monospace = index == 1
			}
		})
		ui.Column(c).FillWidth().Background(tint(a.colors(c).action, .06)).Radius(9).Padding(12, 14).Margin(0, 0, 10, 0).Children(func() {
			a.settings.sample.Theme = th
			markdown.View(c, "检查 `git status` 的输出，确认工作区没有遗漏的改动。\n\n**下一步**　对比两个 Agent 的结论，再决定是否合并。", &a.settings.sample).FillWidth()
		})
		ui.Divider(c)
		preferenceNumber(c, "文字大小", "消息正文和输入框，默认 14.5。", &p.FontSize, th.FontSize, 12, 20, .5, false)
		ui.Divider(c)
		preferenceNumber(c, "代码大小", "行内代码和代码块，默认随正文缩放。", &p.CodeSize, float32(math.Round(float64(th.FontSize*th.CodeSize)*2)/2), 10, 20, .5, p.CodeSize == 0)
		ui.Divider(c)
		preferenceNumber(c, "行高", "调整消息正文的行距，默认 1.56。", &p.LineHeight, th.LineHeight, 1.2, 2, .1, false)
		ui.Divider(c)
		preferenceRow(c, "对话宽度", "限制宽窗口中的消息和输入框宽度。", func() {
			index := map[string]int{"wide": 1, "full": 2}[p.Width]
			if ui.Segmented(c, &index, "舒适", "宽", "全宽").Changed() {
				p.Width = []string{"", "wide", "full"}[index]
			}
		})
		ui.Divider(c)
		preferenceRow(c, "会话工具箱", "悬浮在消息区右上角，或收进标题栏。", func() {
			index := 0
			if p.ToolboxCollapsed {
				index = 1
			}
			if ui.Segmented(c, &index, "悬浮", "收起").Changed() {
				p.ToolboxCollapsed = index == 1
			}
		})
		ui.Divider(c)
		preferenceRow(c, "恢复默认外观", "保留主题、气泡颜色和对话行为。", func() {
			if ui.Button(c, "重置").Disabled(*p == (source.ChatAppearance{})).Clicked() {
				*p = source.ChatAppearance{}
			}
		})
	})
	b := &a.display.Behavior
	preferenceGroup(c, "发送与阅读", func() {
		queue := !b.PreferSteer
		preferenceToggle(c, "后续消息默认排队", "关闭后优先加入本轮。按 Ctrl+Enter 可临时切换发送方式，由原 Codex 窗口控制的轮次只能排队。", &queue)
		b.PreferSteer = !queue
		ui.Divider(c)
		preferenceToggle(c, "推荐下一句", "本机 Codex 和 Claude Code 回复后，在空输入框显示建议。Tab 采纳，Esc 忽略。可能额外消耗模型用量。", &b.PromptSuggestions)
		ui.Divider(c)
		follow := !b.KeepPosition
		preferenceToggle(c, "发送时跳到最新消息", "关闭后，向上翻阅时发送普通消息会保留阅读位置。", &follow)
		b.KeepPosition = !follow
		ui.Divider(c)
		history := !b.DisableHistory
		preferenceToggle(c, "方向键回看历史输入", "在空白输入框中按 ↑ 或 ↓ 浏览当前对话的历史提问。", &history)
		b.DisableHistory = !history
	})
	if before != a.display {
		a.saveDisplay()
		a.invalidate()
	}
}

func (a *App) settingsWorkspaceDisplay(c *ui.Context) {
	p := a.display.Workspace
	preferenceGroup(c, "侧栏", func() {
		preferenceRow(c, "启动视图", "下次打开桌面端时生效。", func() {
			index := 0
			if p.StartInWorkspaces {
				index = 1
			}
			if ui.Segmented(c, &index, "会话", "工作空间").Changed() {
				p.StartInWorkspaces = index == 1
			}
		})
		ui.Divider(c)
		preferenceToggle(c, "显示空工作空间", "没有会话的工作空间也会出现在侧栏。搜索或筛选时自动隐藏。", &p.ShowEmpty)
		ui.Divider(c)
		showSubagents := !p.HideSubagents
		preferenceToggle(c, "显示子 Agent", "关闭后，侧栏隐藏子 Agent，保留 BTW 侧聊。仍可从主会话查看子 Agent。", &showSubagents)
		p.HideSubagents = !showSubagents
	})
	if p != a.display.Workspace {
		if p.HideSubagents != a.display.Workspace.HideSubagents {
			a.sidebarHint = ""
		}
		a.display.Workspace = p
		a.treeCache.valid = false
		a.saveDisplay()
		a.invalidate()
	}
}
