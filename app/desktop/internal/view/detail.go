package view

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/resources"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
)

// mark is the app's face on the empty pane.
func (a *App) mark(c *ui.Context) {
	ui.Image(c, resources.AppIcon).Size(58, 58)
}

func (a *App) header(c *ui.Context) {
	t := c.Theme()
	d := a.detail
	s := d.Session

	ui.Column(c).Padding(22, 32, 16, 32).Gap(10).Children(func() {
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			engineAvatar(c, s.Engine, 28)
			ui.Text(c, s.Title).FontSize(20).FontWeight(700).LetterSpacing(-0.3).
				SingleLine().Grow(1)
			color := engineColor(t, s.Engine)
			badge(c, engineLabel(s.Engine), color, tint(color, 0.14))
			if s.Status != "" {
				color := statusColor(t, s.Status)
				badge(c, statusLabel(s.Status), color, tint(color, 0.14))
			}
		})

		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			ui.Text(c, shortPath(s.CWD)).FontSize(11.5).TextColor(t.TextMuted).SingleLine().Grow(1)
			if s.Workspace != "" {
				ui.Text(c, s.Workspace).FontSize(11.5).TextColor(t.TextMuted)
			}
			if s.Machine != "" {
				ui.Text(c, s.Machine).FontSize(11.5).TextColor(t.TextMuted)
			}
			ui.Text(c, "更新于 "+relative(s.Updated)).FontSize(11.5).TextColor(t.TextMuted)
		})

		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			// The estimate exists only because this session was opened in
			// this run; before that the row had no price.
			ui.Text(c, estimate(d.Cost)).FontSize(14).Bold()
			ui.Text(c, tokenLine(d.Cost)).FontSize(11.5).TextColor(t.TextMuted)
			if len(d.Cost.Unpriced) > 0 {
				ui.Text(c, "未定价: "+strings.Join(d.Cost.Unpriced, ", ")).
					FontSize(11.5).TextColor(t.Warning)
			}
			if s.Model != "" {
				ui.Text(c, s.Model).FontSize(11.5).TextColor(t.TextMuted)
				if rate := rateLabel(s.Model); rate != "" {
					ui.Text(c, rate).FontSize(10.5).TextColor(t.TextMuted).
						Tooltip("每百万 token 的标价；左侧估算按实际用量和计价档计算")
				}
			}
			ui.Spacer(c)
			turns := fmt.Sprintf("%d turns", len(d.Turns))
			if len(d.Turns) == 1 {
				turns = "1 turn"
			}
			ui.Text(c, turns).FontSize(11).TextColor(t.TextMuted)
		})
	})
}

func (a *App) tabBar(c *ui.Context) {
	ui.Row(c).Padding(10, 28).AlignItems(ui.Center).Gap(8).Children(func() {
		ui.Segmented(c, &a.tab, "对话", "活动", "文件", "原始")
	})
}

func (a *App) conversation(c *ui.Context) {
	d := a.detail
	a.chat.Key = func(i int) any {
		if i >= 0 && i < len(d.Turns) && d.Turns[i].ID != "" {
			return d.Turns[i].ID
		}
		return i
	}
	a.chat.FollowAnimation = &ui.Smooth
	if a.scrollToLast {
		// Opening a session starts at its newest message, not at the top of
		// its last turn: a long reply should show its end.
		a.chat.FollowEnd = true
		a.chat.ScrollToEnd()
		a.scrollToLast = false
	}

	list := ui.List(c, &a.chat, len(d.Turns), func(i int) {
		a.turn(c, d.Turns[i])
	}).Grow(1).Padding(24, 48).Gap(30)

	if len(d.Turns) == 0 {
		list.Children(func() {
			ui.Text(c, "这个 session 还没有事件").FontSize(12).TextColor(c.Theme().TextMuted)
		})
	}
	// Scrolling up leaves the list at the line the user is reading; this
	// brings it back to the newest one without hunting for the end.
	if !a.chat.FollowEnd {
		ui.Row(c).FillWidth().Justify(ui.End).Padding(0, 48, 6, 48).Children(func() {
			btn := ui.Text(c, "↓ 回到底部").FontSize(10).TextColor(c.Theme().Accent).
				Padding(3, 8).Radius(6).Background(tint(c.Theme().Accent, 0.12))
			if btn.Hovered() {
				btn.Background(tint(c.Theme().Accent, 0.2))
			}
			if btn.Clicked() {
				a.chat.FollowEnd = true
				a.chat.ScrollToEnd()
			}
		})
	}
}

func (a *App) turn(c *ui.Context, t *model.Turn) {
	prompt := userPrompt(t)
	// A turn is folded by default, running or not: the prompt, the status
	// line and the reply are the conversation; the working is on demand. A
	// turn left unfinished before a restart can be folded too, because its
	// state no longer decides whether the fold exists.
	running := turnRunning(t) && a.detail != nil && a.detail.Session.Active
	hidden := intermediateBlocks(t)

	ui.Column(c).FillWidth().MaxWidth(880).AlignSelf(ui.Center).Gap(13).Children(func() {
		for _, b := range t.Blocks {
			if b.Kind == model.BlockUser || b.Kind == model.BlockError {
				a.block(c, b, prompt)
			}
		}
		a.trace(c, t, running, hidden)
		if reply := finalReply(t); reply != nil {
			a.block(c, reply, prompt)
		}
	})
}

// trace is one disclosure: the status line is its header, and expanding it
// shows the work under the header, before the answer. The header, the list
// and the bottom-left collapse button all change the same state, so a turn
// cannot have half of its working open.
func (a *App) trace(c *ui.Context, t *model.Turn, running bool, hidden []*model.Block) {
	tm := c.Theme()
	elapsed := turnElapsed(t, running)
	foldable := len(hidden) > 0
	if elapsed == "" && !running && !foldable {
		return
	}
	row := ui.Row(c).Gap(7).AlignItems(ui.Center).AlignSelf(ui.Start).
		Padding(4, 10).Radius(9).Background(tint(tm.TextMuted, 0.06)).
		Tooltip(turnTitle(t))
	if foldable && row.Hovered() {
		row.Background(tm.SurfaceHover)
	}
	row.Children(func() {
		switch {
		case running:
			ui.Spinner(c).Size(11, 11)
			ui.Text(c, "正在执行…").FontSize(12).TextColor(tm.TextMuted)
			if tool := runningTool(t); tool != nil {
				if text := toolText(tool); text != "" {
					ui.Text(c, "· "+oneLine(text, 50)).FontSize(12).
						TextColor(tm.TextMuted).SingleLine().Tooltip(text)
				}
			}
			if elapsed != "" {
				ui.Text(c, "用时 "+elapsed).FontSize(12).TextColor(tm.TextMuted)
			}
		case elapsed != "":
			ui.Text(c, "用时 "+elapsed).FontSize(12).TextColor(tm.TextMuted)
		default:
			ui.Text(c, "运行步骤").FontSize(12).TextColor(tm.TextMuted)
		}
		// The turn's own estimate, so each exchange shows what it cost without
		// a hover. A turn with no usage yet has nothing to say.
		if t.Cost.CostUSD > 0 || len(t.Cost.Unpriced) > 0 {
			ui.Text(c, costLabel(t.Cost)).FontSize(11.5).TextColor(tm.TextMuted)
		}
		if foldable {
			arrow := chevronRightMark
			if t.Open {
				arrow = chevronDownMark
			}
			ui.Icon(c, arrow).Size(8, 8).TextColor(tm.TextMuted)
		}
	})
	if foldable && row.Clicked() {
		t.Open = !t.Open
	}
	if !foldable || !t.Open {
		return
	}

	ui.Column(c).FillWidth().Border(1, tm.Border).Radius(10).
		Background(tm.Surface).Clip().Children(func() {
		ui.Row(c).FillWidth().Padding(4, 9, 2, 9).Children(func() {
			ui.Text(c, stepsLabel(hidden)).FontSize(10.5).TextColor(tm.TextMuted).SingleLine()
		})
		ui.Scroll(c).MaxHeight(240).FillWidth().Padding(2, 4, 4, 4).Children(func() {
			ui.Column(c).FillWidth().Gap(1).Children(func() {
				for _, b := range hidden {
					a.stepRow(c, b)
				}
			})
		})
		ui.Divider(c)
		ui.Row(c).FillWidth().Padding(2, 8).Children(func() {
			btn := ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(2, 6).Radius(5).
				Tooltip("收起运行步骤")
			if btn.Hovered() {
				btn.Background(tm.SurfaceHover)
			}
			btn.Children(func() {
				ui.Icon(c, chevronUpMark).Size(8, 8).TextColor(tm.TextMuted)
				ui.Text(c, "收起").FontSize(10.5).TextColor(tm.TextMuted)
			})
			if btn.Clicked() {
				t.Open = false
			}
		})
	})
}

// stepsLabel names what the fold holds, the way the desktop clients do:
// "运行了命令、已搜索网页" rather than a count of opaque items.
func stepsLabel(hidden []*model.Block) string {
	var parts []string
	seen := map[string]bool{}
	tools := 0
	for _, b := range hidden {
		if b.Kind != model.BlockTool || b.Tool == nil {
			continue
		}
		tools++
		if seen[b.Tool.Kind] {
			continue
		}
		seen[b.Tool.Kind] = true
		parts = append(parts, stepKindLabel(b.Tool.Kind))
	}
	if tools == 0 {
		return fmt.Sprintf("中间步骤 · %d 项", len(hidden))
	}
	return strings.Join(parts, "、")
}

func stepKindLabel(kind string) string {
	switch kind {
	case model.ToolShell:
		return "运行了命令"
	case model.ToolRead:
		return "读取了文件"
	case model.ToolWrite:
		return "写入了文件"
	case model.ToolEdit:
		return "修改了文件"
	case model.ToolSearch:
		return "搜索了文件"
	case model.ToolWeb:
		return "已搜索网页"
	case model.ToolTask:
		return "运行了任务"
	default:
		return "调用了工具"
	}
}

// stepRow is one line of the activity log: what ran, and the command or path
// it ran on. Clicking the line shows its details under it.
func (a *App) stepRow(c *ui.Context, b *model.Block) {
	tm := c.Theme()
	ui.Column(c).FillWidth().Children(func() {
		row := ui.Row(c).FillWidth().Gap(7).AlignItems(ui.Center).Padding(3, 6).Radius(6)
		if row.Hovered() {
			row.Background(tm.SurfaceHover)
		}
		row.Children(func() {
			mark, label, text, color := stepFace(tm, b)
			if mark != nil {
				ui.Icon(c, mark).Size(12, 12).TextColor(tm.TextMuted)
			}
			ui.Text(c, label).FontSize(11).TextColor(color).SingleLine()
			if text != "" {
				ui.Text(c, text).FontSize(11.5).TextColor(tm.TextMuted).SingleLine().
					Grow(1).Tooltip(text)
			}
		})
		if row.Clicked() {
			b.Open = !b.Open
		}
		if b.Open {
			a.stepDetails(c, b)
		}
	})
}

// stepFace is a log row's mark, its word, the line it shows, and the word's
// color. A failed step says so; a pending one is still running.
func stepFace(tm *ui.Theme, b *model.Block) (*ui.SVG, string, string, ui.Color) {
	switch b.Kind {
	case model.BlockTool:
		if b.Tool == nil {
			return dotMark, "工具", "", tm.TextMuted
		}
		mark, label := stepKindFace(b.Tool.Kind)
		switch b.Tool.Status {
		case "pending":
			return mark, "运行中…", toolText(b.Tool), tm.Warning
		case "failed":
			return mark, "失败", toolText(b.Tool), tm.Danger
		default:
			return mark, label, toolText(b.Tool), tm.TextMuted
		}
	case model.BlockThinking:
		label := "思考"
		if b.Streaming {
			label = "思考中…"
		}
		return dotMark, label, oneLine(b.Text, 80), tm.TextMuted
	case model.BlockAssistant:
		return dotMark, "回复", oneLine(b.Text, 80), tm.TextMuted
	case model.BlockNotice:
		return dotMark, "提示", oneLine(b.Text, 80), tm.TextMuted
	}
	return dotMark, "", "", tm.TextMuted
}

func stepKindFace(kind string) (*ui.SVG, string) {
	switch kind {
	case model.ToolShell:
		return terminalMark, "已运行"
	case model.ToolRead:
		return fileMark, "已读取"
	case model.ToolWrite:
		return pencilMark, "已写入"
	case model.ToolEdit:
		return pencilMark, "已编辑"
	case model.ToolSearch:
		return searchMark, "已搜索"
	case model.ToolWeb:
		return globeMark, "已搜索网页"
	case model.ToolTask:
		return listMark, "已运行任务"
	default:
		return dotMark, "已调用"
	}
}

// toolText is the one line a log row shows for a call.
func toolText(tool *model.Tool) string {
	for _, s := range []string{tool.Summary, tool.Command, tool.Path, tool.Pattern, tool.Name} {
		if strings.TrimSpace(s) != "" {
			return oneLine(s, 160)
		}
	}
	return ""
}

func (a *App) stepDetails(c *ui.Context, b *model.Block) {
	tm := c.Theme()
	ui.Column(c).FillWidth().Padding(0, 6, 6, 26).Children(func() {
		switch b.Kind {
		case model.BlockTool:
			if b.Tool != nil {
				a.toolDetails(c, b.Tool)
			}
		case model.BlockAssistant:
			markdown.View(c, b.Text, &a.md).FillWidth()
		case model.BlockThinking, model.BlockNotice:
			ui.Text(c, b.Text).FontSize(11.5).TextColor(tm.TextMuted).FillWidth()
		}
	})
}

// intermediateBlocks are the blocks a finished turn folds away: thinking,
// tools, notices, and assistant text that is not the final reply.
func intermediateBlocks(t *model.Turn) []*model.Block {
	final := finalReply(t)
	var out []*model.Block
	for _, b := range t.Blocks {
		if b.Kind == model.BlockUser || b.Kind == model.BlockError || b == final {
			continue
		}
		out = append(out, b)
	}
	return out
}

// finalReply is the last assistant message a turn produced.
func finalReply(t *model.Turn) *model.Block {
	for i := len(t.Blocks) - 1; i >= 0; i-- {
		if t.Blocks[i].Kind == model.BlockAssistant {
			return t.Blocks[i]
		}
	}
	return nil
}

// turnRunning keeps a live turn open: while something is pending or
// streaming there is no final reply to fold up to yet.
func turnRunning(t *model.Turn) bool {
	if t.Status == "running" {
		return true
	}
	for _, b := range t.Blocks {
		if b.Streaming {
			return true
		}
		if b.Kind == model.BlockTool && b.Tool != nil && b.Tool.Status == "pending" {
			return true
		}
	}
	return false
}

func runningTool(t *model.Turn) *model.Tool {
	for i := len(t.Blocks) - 1; i >= 0; i-- {
		b := t.Blocks[i]
		if b.Kind == model.BlockTool && b.Tool != nil && b.Tool.Status == "pending" {
			return b.Tool
		}
	}
	return nil
}

// messageMeta shows the time of a message and the two things one does with
// it: copy the text, or branch the conversation there. It is always there,
// under the message, so hovering cannot move the conversation under the
// pointer as a row that comes and goes would.
func (a *App) messageMeta(c *ui.Context, b *model.Block, prompt string, alignEnd bool, text string) {
	tm := c.Theme()
	row := ui.Row(c).Gap(2).AlignItems(ui.Center)
	if alignEnd {
		row.Justify(ui.End)
	} else {
		row.AlignSelf(ui.Start)
	}
	row.Children(func() {
		ui.Text(c, clock(b.Time)).FontSize(9.5).TextColor(tm.TextMuted).Padding(0, 3, 0, 0)
		a.iconAction(c, copyMark, "复制", func() {
			c.WriteClipboard(text)
			a.receipt = "已复制"
		})
		if prompt != "" {
			a.iconAction(c, branchMark, "分支到新对话", func() {
				a.forkMessage(prompt)
			})
		}
	})
}

// iconAction is a small icon button whose name is its tooltip, so the
// conversation stays text and the actions are still discoverable.
func (a *App) iconAction(c *ui.Context, mark *ui.SVG, tip string, run func()) {
	tm := c.Theme()
	el := ui.Row(c).AlignItems(ui.Center).Justify(ui.Center).
		Padding(2, 3).Radius(4).Tooltip(tip)
	if el.Hovered() {
		el.Background(tm.SurfaceHover)
	}
	el.Children(func() {
		color := tm.TextMuted
		if el.Hovered() {
			color = tm.Text
		}
		ui.Icon(c, mark).Size(10, 10).TextColor(color)
	})
	if el.Clicked() {
		run()
	}
}

// userPrompt is the prompt a turn answers. A fork starts from that message,
// without the harness's note about the picture files.
func userPrompt(t *model.Turn) string {
	for _, b := range t.Blocks {
		if b.Kind != model.BlockUser {
			continue
		}
		body, _ := splitImageFiles(b.Text)
		body, _ = splitFileAttachments(body)
		if strings.TrimSpace(body) != "" {
			return body
		}
	}
	return ""
}

// splitImageFiles separates the harness's picture note from what the user
// typed: a "Local image files, to read with the Read tool:" line and the
// paths under it are metadata, and the pictures are shown instead.
func splitImageFiles(text string) (string, []string) {
	return splitPathNote(text, "Local image files, to read with the Read tool:")
}

// messageImages shows the pictures a message came with, as thumbnails. A file
// that is gone by now falls back to its name, so the message still says what
// was attached.
func (a *App) messageImages(c *ui.Context, paths []string) {
	if len(paths) == 0 {
		return
	}
	tm := c.Theme()
	// A message rarely carries more than a few pictures; more would run past
	// the bubble, so the rest are counted.
	const maxShown = 3
	shown := paths
	if len(shown) > maxShown {
		shown = shown[:maxShown]
	}
	ui.Row(c).Wrap().Gap(6).AlignItems(ui.Center).Children(func() {
		for _, path := range shown {
			var src ui.ImageSource
			if a.detail == nil || !a.detail.Session.Remote {
				src = a.loadImage(path)
			}
			if src == nil {
				chip := ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(4, 8).Radius(6).
					Background(tm.SurfaceHover).Tooltip(path).Children(func() {
					ui.Icon(c, fileMark).Size(11, 11).TextColor(tm.TextMuted)
					ui.Text(c, filepath.Base(path)).FontSize(10).
						TextColor(tm.TextMuted).SingleLine()
				})
				if chip.Clicked() {
					a.openFile(path)
				}
				continue
			}
			w, h := ui.ImageSize(src)
			const maxW, maxH = 200, 140
			scale := float32(1)
			if w > maxW {
				scale = maxW / w
			}
			if h*scale > maxH {
				scale = maxH / h
			}
			width, height := w*scale, h*scale
			thumb := ui.Column(c).Width(width).Height(height).Radius(7).Clip().
				Background(tm.SurfaceHover).Tooltip(filepath.Base(path)).Children(func() {
				ui.Image(c, src).Width(width).Height(height).Fit(ui.Contain)
			})
			if thumb.Clicked() {
				a.openFile(path)
			}
		}
		if rest := len(paths) - len(shown); rest > 0 {
			more := ui.Row(c).Padding(4, 8).Radius(6).Background(tm.SurfaceHover).
				Tooltip(strings.Join(paths[maxShown:], "\n")).Children(func() {
				ui.Text(c, fmt.Sprintf("+%d", rest)).FontSize(11).
					TextColor(tm.TextMuted)
			})
			if more.Clicked() {
				a.tab = 2
			}
		}
	})
}

// loadImage decodes a picture once and keeps it; a transcript is rebuilt on
// every refresh, and decoding on each build would be felt.
func (a *App) loadImage(path string) ui.ImageSource {
	if src, ok := a.images[path]; ok {
		return src
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	src, err := ui.DecodeImage(data)
	if err != nil {
		return nil
	}
	a.images[path] = src
	return src
}

func (a *App) block(c *ui.Context, b *model.Block, prompt string) {
	t := c.Theme()
	switch b.Kind {
	case model.BlockUser:
		// The prompt sits on the right, as in a chat; the agent's answer
		// stays on the left and spans the column, so the two never look
		// alike. Pictures take the place of the paths the CLI records for
		// them. The message's time and actions show while it is hovered.
		body, images := splitImageFiles(b.Text)
		body, files := splitFileAttachments(body)
		col := ui.Column(c).FillWidth().Gap(3)
		col.Children(func() {
			ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
				ui.Column(c).MaxWidthPercent(72).Padding(12, 16).Radius(16).
					Background(tint(t.Accent, 0.12)).Gap(7).Children(func() {
					a.messageImages(c, images)
					for _, path := range files {
						if ui.Button(c, filepath.Base(path)).Tooltip(path).Clicked() {
							a.openFile(path)
						}
					}
					if strings.TrimSpace(body) != "" {
						markdown.View(c, body, &a.md)
					}
				})
			})
			if !b.Streaming {
				a.messageMeta(c, b, prompt, true, body)
			}
		})

	case model.BlockAssistant:
		// The answer sits directly on the pane, as prose rather than as a
		// boxed sheet: the conversation is the reading surface, and only the
		// prompt and the composer are raised off it.
		col := ui.Column(c).FillWidth().Gap(3)
		col.Children(func() {
			var el ui.Element
			if b.Streaming {
				el = markdown.Stream(c, b.Text, &a.md)
			} else {
				el = markdown.View(c, b.Text, &a.md)
			}
			el.FillWidth()
			if b.Streaming {
				ui.Text(c, "生成中…").FontSize(10).TextColor(t.TextMuted).Padding(2, 0)
			}
			if !b.Streaming {
				a.messageMeta(c, b, prompt, false, b.Text)
			}
		})

	case model.BlockThinking:
		ui.Collapsible(c, "思考过程", &b.Open, func() {
			ui.Text(c, b.Text).FontSize(12).TextColor(t.TextMuted).FillWidth()
		}).MaxWidthPercent(84).AlignSelf(ui.Start)

	case model.BlockTool:
		a.toolBlock(c, b)

	case model.BlockNotice:
		ui.Row(c).FillWidth().Gap(8).Padding(6, 10).Radius(6).Background(t.Surface).Children(func() {
			ui.Text(c, "提示").FontSize(10).Bold().TextColor(t.TextMuted)
			ui.Text(c, b.Text).FontSize(12).TextColor(t.TextMuted).Grow(1)
		})

	case model.BlockError:
		// A writer conflict is a send that did not start, not a broken turn: show
		// it as a warning so the session still reads as usable.
		color, label := t.Danger, "错误"
		if engine.IsWriterConflict(b.Text) {
			color, label = t.Warning, "未发送"
		}
		ui.Column(c).FillWidth().Gap(4).Padding(8, 10).Radius(6).
			Border(1, color).Children(func() {
			ui.Text(c, label).FontSize(10).Bold().TextColor(color)
			ui.Text(c, b.Text).FontSize(12).TextColor(color).FillWidth()
			if hint := errorHint(b.Text); hint != "" {
				ui.Text(c, hint).FontSize(11).TextColor(t.TextMuted).FillWidth()
			}
		})
	}
}

func (a *App) toolBlock(c *ui.Context, b *model.Block) {
	t := c.Theme()
	tool := b.Tool
	if tool == nil {
		return
	}

	ui.Column(c).MaxWidthPercent(84).AlignSelf(ui.Start).
		Border(1, t.Border).Radius(8).Background(t.Surface).Clip().
		Children(func() {
			head := ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Padding(7, 10)
			if head.Hovered() {
				head.Background(t.SurfaceHover)
			}
			head.Children(func() {
				ui.Text(c, toolKindLabel(tool.Kind)).FontSize(9).Bold().
					TextColor(toolKindColor(t, tool.Kind)).Width(48)
				ui.Text(c, tool.Summary).FontSize(12).SingleLine().Grow(1)
				switch tool.Status {
				case "pending":
					ui.Text(c, "运行中…").FontSize(10).TextColor(t.Warning)
				case "failed":
					ui.Text(c, "失败").FontSize(10).TextColor(t.Danger)
				}
				action := "展开"
				if tool.Open {
					action = "收起"
				}
				ui.Text(c, action).FontSize(10).TextColor(t.TextMuted).Width(28).TextAlign(ui.End)
			})
			if head.Clicked() {
				tool.Open = !tool.Open
			}
			if tool.Open {
				a.toolDetails(c, tool)
			}
		})
}

func (a *App) toolDetails(c *ui.Context, tool *model.Tool) {
	t := c.Theme()
	ui.Divider(c)
	ui.Column(c).Padding(10).Gap(8).Children(func() {
		if tool.Command != "" {
			a.code(c, "$ "+tool.Command)
		}
		if tool.Path != "" {
			ui.Text(c, shortPath(tool.Path)).FontSize(11).TextColor(t.TextMuted).SingleLine()
		}
		if tool.Pattern != "" {
			ui.Text(c, "pattern  "+tool.Pattern).FontSize(11).TextColor(t.TextMuted).SingleLine()
		}

		if tool.HasDiff() {
			ui.Text(c, "变更").FontSize(10).Bold().TextColor(t.TextMuted)
			editor.DiffView(c, a.diffState(tool)).FillWidth().Clip()
		} else if tool.Input != "" && tool.Command == "" {
			ui.Text(c, "参数").FontSize(10).Bold().TextColor(t.TextMuted)
			a.code(c, tool.Input)
		}

		switch {
		case tool.Output != "":
			ui.Text(c, "输出").FontSize(10).Bold().TextColor(t.TextMuted)
			a.code(c, clipLines(tool.Output, 80))
			if tool.OutputBytes > len(tool.Output) {
				ui.Text(c, fmt.Sprintf("共 %d 字节，已截断", tool.OutputBytes)).
					FontSize(10).TextColor(t.TextMuted)
			}
		case tool.Status == "pending":
			ui.Text(c, "等待输出…").FontSize(11).TextColor(t.TextMuted)
		}
	})
}

// code shows a command, JSON input or tool output in the monospace face.
func (a *App) code(c *ui.Context, text string) {
	t := c.Theme()
	ui.Column(c).FillWidth().Padding(8).Radius(6).Background(t.Background).
		Border(1, t.Border).Children(func() {
		ui.Text(c, text).Font("SF Mono, Menlo, monospace").FontSize(11).
			TextColor(t.Text).FillWidth()
	})
}

func (a *App) diffState(tool *model.Tool) *editor.DiffState {
	key := a.selected + "|" + tool.CallID + "|" + tool.Path
	if d, ok := a.diffs[key]; ok {
		return d
	}
	oldBuf := editor.NewBuffer(tool.OldText)
	newBuf := editor.NewBuffer(tool.NewText)
	if lang := editor.LanguageFor(tool.Path); lang != nil {
		oldBuf.SetLanguage(lang)
		newBuf.SetLanguage(lang)
	}
	d := &editor.DiffState{
		Old:          oldBuf,
		New:          newBuf,
		Layout:       editor.DiffUnified,
		ContextLines: 3,
		FitContent:   true,
	}
	a.diffs[key] = d
	return d
}

func (a *App) activityView(c *ui.Context) {
	t := c.Theme()
	d := a.detail
	ui.Scroll(c).TrackScroll(&a.activity).Grow(1).Padding(14, 24).Children(func() {
		ui.Column(c).FillWidth().Gap(10).Children(func() {
			n := 0
			for _, turn := range d.Turns {
				tools := 0
				for _, b := range turn.Blocks {
					if b.Kind == model.BlockTool && b.Tool != nil {
						tools++
					}
				}
				if tools == 0 {
					continue
				}
				label := fmt.Sprintf("TURN %d · %s · %d tools", turn.Index, relative(turn.Started), tools)
				if tools == 1 {
					label = fmt.Sprintf("TURN %d · %s · 1 tool", turn.Index, relative(turn.Started))
				}
				ui.Text(c, label).FontSize(10).Bold().TextColor(t.TextMuted).Padding(0, 0, 2, 0)
				for _, b := range turn.Blocks {
					if b.Kind != model.BlockTool || b.Tool == nil {
						continue
					}
					n++
					a.toolBlock(c, b)
				}
			}
			if n == 0 {
				ui.Text(c, "这个 session 没有工具调用").FontSize(12).TextColor(t.TextMuted)
			}
		})
	})
}

func (a *App) rawView(c *ui.Context) {
	ui.TextArea(c, &a.rawText).ReadOnly(true).Grow(1).FillWidth().
		Font("SF Mono, Menlo, monospace").FontSize(11).Padding(12, 16)
}

func (a *App) composer(c *ui.Context) {
	t := c.Theme()
	colors := a.colors(c)
	s := a.detail.Session
	sending := a.sending[s.Key]
	inflight := a.inflight[s.Key]

	ui.Column(c).Padding(14, 36, 22, 36).Children(func() {
		// One floating card holds the text and its actions, as the desktop
		// clients do: the input has no look of its own, and the border and
		// soft shadow are the card's. Its fill is a shade of its own, so the
		// place to type is not mistaken for a message or the pane.
		// The composer is as wide as the transcript column it answers, and
		// centered on it, so the eye stays on one measure instead of
		// spanning the whole pane.
		panel := ui.Column(c).FillWidth().MaxWidth(880).AlignSelf(ui.Center).
			Padding(12, 14, 12, 12).Gap(8).
			Radius(18).Background(colors.input).Border(1, t.Border).
			Shadow(0, 10, 28, 0, tint(t.Accent, 0.12))
		panel.Children(func() {
			for _, p := range a.pendings(s.Key) {
				a.queuedRow(c, p)
			}
			if len(a.attachments) > 0 {
				a.attachmentRow(c)
			}
			if a.sendErr != "" {
				ui.Text(c, a.sendErr).FontSize(10).TextColor(t.Danger).SingleLine().
					Tooltip(a.sendErr)
			}

			// Typing stays possible while a send is on its way: the request
			// may wait for another process, and the next message can be
			// written in the meantime. Only the send action waits.
			ta := ui.TextArea(c, &a.draft).Lines(1, 7).FillWidth().
				MinHeight(0).Padding(4, 4).Background(colors.input).Border(0, colors.input).
				Placeholder("输入消息…  Enter 发送 · Shift+Enter 换行 · Ctrl+Enter 并入当前 turn")
			ta = ta.OnPaste(a.takePaste)
			// Typing and clicking inside the input are not key events; the frame
			// compares the draft and the caret with what history put there.
			if from, to := ta.TextSelection(); true {
				a.settleHistory(s.Key, from, to)
			}
			ta = ta.OnTextKey(func(k ui.TextKey) bool {
				if k.Key == ui.KeyEnter && (k.Mods == 0 || k.Mods == ui.Ctrl) {
					// Ctrl+Enter sends the message and steers it into the
					// running turn. Keep the text when the send cannot start
					// (another request is still on its way), so the keystroke
					// never silently loses a message.
					text := k.Text()
					if a.sendWith(text, k.Mods == ui.Ctrl) {
						k.SetText("")
					}
					return true
				}
				// Moving the caret is a decision to edit rather than browse:
				// the arrows go back to line navigation, and the composer
				// stays in edit mode until it is fresh again.
				switch k.Key {
				case ui.KeyLeft, ui.KeyRight, ui.KeyHome, ui.KeyEnd, ui.KeyPageUp, ui.KeyPageDown:
					a.endHistory(a.selected)
				}
				// Up and Down recall earlier messages, as the CLI composers do,
				// but only while the input is fresh and untouched. Once someone
				// has typed or moved the caret, the arrows move the caret;
				// replacing a draft they are writing is never what they meant.
				// Browsing itself keeps working through multi-line prompts.
				if k.Mods == 0 {
					switch k.Key {
					case ui.KeyUp:
						if a.browsingHistory(a.selected) || a.canBrowseHistory(a.selected) {
							if text, ok := a.recallPrompt(a.selected, k.Text(), -1); ok {
								k.SetText(text)
								return true
							}
						}
					case ui.KeyDown:
						if a.browsingHistory(a.selected) {
							if text, ok := a.recallPrompt(a.selected, k.Text(), 1); ok {
								k.SetText(text)
								return true
							}
						}
					}
				}
				return false
			})

			canSend := !inflight && (strings.TrimSpace(a.draft) != "" || len(a.attachments) > 0)
			running := sending || s.Active
			// With nothing typed, the round button stops the running turn
			// instead of sending: there is nothing to send, and stopping is the
			// action that means something then.
			stopping := !canSend && !inflight && running &&
				strings.TrimSpace(a.draft) == "" && len(a.attachments) == 0
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Height(30).Children(func() {
				a.attachButton(c)
				if a.receipt != "" {
					ui.Text(c, a.receipt).FontSize(10).TextColor(t.TextMuted).SingleLine()
				}
				ui.Spacer(c)
				a.modelChip(c)
				a.effortChip(c)
				if stopping {
					a.stopButton(c, s.Key)
				} else {
					a.sendButton(c, canSend)
				}
			})
		})
		// Files dropped on the composer join the attachments, just as the
		// window-level drop does; this keeps the drop inside the conversation
		// area working even when another element takes the drag first.
		if files := panel.DroppedFiles(); len(files) > 0 {
			a.addAttachments(files)
		}
	})
}

// attachButton opens the file picker; dropping and pasting work too.
func (a *App) attachButton(c *ui.Context) {
	t := c.Theme()
	btn := ui.Row(c).Width(26).Height(26).Radius(13).
		Justify(ui.Center).AlignItems(ui.Center).
		Tooltip("添加附件：选择文件、拖入窗口或粘贴")
	if btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		color := t.TextMuted
		if btn.Hovered() {
			color = t.Text
		}
		ui.Icon(c, plusMark).Size(14, 14).TextColor(color)
	})
	if btn.Clicked() {
		a.pickAttachments()
	}
}

// stopButton ends the running turn. It takes the send button's place while
// the composer is empty: with nothing to send, stopping is the useful action.
func (a *App) stopButton(c *ui.Context, key string) {
	t := c.Theme()
	busy := a.stopping[key]
	btn := ui.Row(c).Width(28).Height(28).Radius(14).
		Justify(ui.Center).AlignItems(ui.Center).Background(t.SurfaceHover).
		Tooltip("停止当前 turn；排队的消息会继续发送")
	if btn.Hovered() && !busy {
		btn.Background(t.Border)
	}
	btn.Children(func() {
		if busy {
			ui.Spinner(c).Size(12, 12)
			return
		}
		ui.Icon(c, stopMark).Size(11, 11).TextColor(t.Text)
	})
	if !busy && btn.Clicked() {
		a.stopTurn()
	}
}

// sendButton is the round arrow at the composer's right. It is the only
// control that waits while a request is on its way.
func (a *App) sendButton(c *ui.Context, canSend bool) {
	t := c.Theme()
	bg, fg := t.SurfaceHover, t.TextMuted
	if canSend {
		bg, fg = t.Accent, t.AccentText
	}
	btn := ui.Row(c).Width(28).Height(28).Radius(14).
		Justify(ui.Center).AlignItems(ui.Center).
		Background(bg).Tooltip("发送")
	if canSend && btn.Hovered() {
		btn.Background(t.Accent.Mix(t.Text, 0.15))
	}
	btn.Children(func() {
		ui.Icon(c, arrowUpMark).Size(13, 13).TextColor(fg)
	})
	if canSend && btn.Clicked() {
		a.send(a.draft)
	}
}

// modelChip shows the model the next turn uses and opens the model menu. It
// reads like the desktop clients' model control: a bolt, the name, and a
// chevron, with no form field around it.
func (a *App) modelChip(c *ui.Context) {
	t := c.Theme()
	model := a.modelChoice
	if model == "" {
		model = "默认"
	}

	chip := ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(3, 7).Radius(7).
		Tooltip("选择模型")
	if chip.Hovered() {
		chip.Background(t.SurfaceHover)
	}
	chip.Children(func() {
		ui.Icon(c, boltMark).Size(11, 11).TextColor(t.Accent)
		ui.Text(c, model).FontSize(11).TextColor(t.TextMuted).SingleLine()
		ui.Icon(c, chevronDownMark).Size(8, 8).TextColor(t.TextMuted)
	})
	chip.Menu(func(m *ui.Menu) {
		for _, opt := range a.modelOptions() {
			if m.Item(opt).Radio(opt == model).Chosen() {
				a.modelChoice = opt
			}
		}
	})
}

// effortChip is the reasoning effort's own control, next to the model's: the
// current level is visible (or "推理强度" until one is chosen), and its menu
// lists the levels the session's engine accepts. It has no counterpart on an
// engine that does not reason.
func (a *App) effortChip(c *ui.Context) {
	options := a.effortOptions()
	if len(options) <= 1 {
		return
	}
	t := c.Theme()
	effort := a.effortChoice
	if effort == "" {
		effort = "默认"
	}
	label := "推理强度"
	if effort != "默认" {
		label += " · " + effortLabel(effort)
	}

	chip := ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(3, 7).Radius(7).
		Tooltip("选择推理强度")
	if chip.Hovered() {
		chip.Background(t.SurfaceHover)
	}
	chip.Children(func() {
		ui.Text(c, label).FontSize(11).TextColor(t.TextMuted).SingleLine()
		ui.Icon(c, chevronDownMark).Size(8, 8).TextColor(t.TextMuted)
	})
	chip.Menu(func(m *ui.Menu) {
		for _, opt := range options {
			if m.Item(effortLabel(opt)).Radio(opt == effort).Chosen() {
				a.effortChoice = opt
			}
		}
	})
}

// queuedRow is one message waiting behind the running turn: it can move into
// that turn, go back to the composer for editing, or be deleted. Several
// messages can wait at once, and each row acts on its own message.
func (a *App) queuedRow(c *ui.Context, p pendingSend) {
	t := c.Theme()
	label := oneLine(p.Text, 60)
	if label == "" {
		label = fmt.Sprintf("附件 · %d", len(p.Attachments))
	}
	ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Padding(6, 10).Radius(7).
		Background(t.Surface).Children(func() {
		ui.Text(c, "已排队").FontSize(10).FontWeight(600).TextColor(t.TextMuted)
		ui.Text(c, label).FontSize(11).SingleLine().Grow(1).Tooltip(p.Text)
		if a.steering == p.TurnID || a.pendingBusy == p.TurnID {
			ui.Text(c, "处理中…").FontSize(10).TextColor(t.TextMuted)
			return
		}
		a.queueIcon(c, pencilMark, "编辑", t.TextMuted, func() { a.editPending(p) })
		a.queueIcon(c, trashMark, "删除", t.Danger, func() { a.deletePending(p) })
		a.steerButton(c, p)
	})
}

// queueIcon is one of a queued message's small icon actions.
func (a *App) queueIcon(c *ui.Context, mark *ui.SVG, tip string, color ui.Color, run func()) {
	el := ui.Row(c).AlignItems(ui.Center).Justify(ui.Center).
		Padding(3, 4).Radius(5).Tooltip(tip)
	if el.Hovered() {
		el.Background(c.Theme().SurfaceHover)
	}
	el.Children(func() {
		ui.Icon(c, mark).Size(11, 11).TextColor(color)
	})
	if el.Clicked() {
		run()
	}
}

// steerButton moves the message into the running turn. A message that belongs
// to its own turn — a picture, or a model or effort change — cannot join the
// process already running, so its button says why instead of failing.
func (a *App) steerButton(c *ui.Context, p pendingSend) {
	t := c.Theme()
	if !p.Steerable {
		ui.Text(c, "steer").FontSize(10).FontWeight(600).TextColor(t.TextMuted).
			Padding(2, 6).Radius(5).Background(t.SurfaceHover).
			Tooltip("带图片或改了模型/强度的消息需要单独一轮，不能 steer")
		return
	}
	btn := ui.Text(c, "steer").FontSize(10).FontWeight(600).TextColor(t.Accent).
		Padding(2, 6).Radius(5).Background(tint(t.Accent, 0.12)).
		Tooltip("把这条消息加入正在运行的 turn")
	if btn.Hovered() {
		btn.Background(tint(t.Accent, 0.2))
	}
	if btn.Clicked() {
		a.steerPending(p)
	}
}

func (a *App) modelOptions() []string {
	options := []string{
		"默认",
		"claude-opus-5.5",
		"claude-sonnet-5",
		"gpt-5.6-sol",
		"gemini-3-pro",
		"deepseek-v4-pro",
		"kimi-k3",
	}
	if a.modelChoice != "" && !contains(options, a.modelChoice) {
		options = append([]string{a.modelChoice}, options...)
	}
	for _, s := range a.sessions {
		if s.Model != "" && !contains(options, s.Model) {
			options = append(options, s.Model)
		}
	}
	return options
}

// effortOptions is the unified scale limited to what this session's engine
// accepts: codex has no off or max, for instance, and offering a level the
// engine refuses would turn a choice into a failed send.
func (a *App) effortOptions() []string {
	accepted := engine.Efforts
	if a.detail != nil {
		if d, err := engine.Lookup(a.detail.Session.Engine); err == nil {
			accepted = d.Capabilities().Efforts
		}
	}
	options := []string{"默认"}
	for _, level := range engine.Efforts {
		if contains(accepted, level) {
			options = append(options, level)
		}
	}
	if a.effortChoice != "" && a.effortChoice != "默认" && !contains(options, a.effortChoice) {
		options = append(options, a.effortChoice)
	}
	return options
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
