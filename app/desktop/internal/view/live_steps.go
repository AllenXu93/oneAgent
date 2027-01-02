package view

import (
	"fmt"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/engine/driver/codex"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/egoist/mygo/ui"
)

func hasTool(blocks []*model.Block) bool {
	for _, b := range blocks {
		if b.Steps != nil || b.Kind == model.BlockTool && b.Tool != nil {
			return true
		}
	}
	return false
}

// Each visible message ends a group. Keep the original blocks, including
// polls and reasoning, so expanding a group shows the full ordered trace.
func (a *App) liveSteps(c *ui.Context, v transcriptView, turn *model.Turn, messages, hidden map[*model.Block]bool, running bool) {
	var group []*model.Block
	wait := turnWait(v.detail, turn)
	// Only the final activity group can own the turn's current wait.
	end := len(turn.Blocks) - 1
	for end >= 0 && turn.Blocks[end].Action != nil {
		end--
	}
	for i, b := range turn.Blocks {
		if b.Steps != nil {
			a.liveStepGroup(c, v, group, "")
			group = group[:0]
			label := ""
			if i == end {
				label, wait = wait, ""
			}
			a.summarySteps(c, v, turn, b, label)
		} else if messages[b] {
			a.liveStepGroup(c, v, group, "")
			group = group[:0]
			a.block(c, v, b)
		} else if hidden[b] {
			group = append(group, b)
		}
	}
	if wait != "" && !hasTool(group) {
		a.liveStepGroup(c, v, group, "")
		ui.Text(c, wait).FontSize(11.5).TextColor(c.Theme().Warning)
		return
	}
	a.liveStepGroup(c, v, group, wait)
	if !running || turnWait(v.detail, turn) != "" {
		return
	}
	last := turn.Blocks[len(turn.Blocks)-1]
	if last.Kind == model.BlockWriterWait {
		a.trace(c, v, turn, true, nil)
	} else if runningTool(turn) == nil && !(last.Kind == model.BlockAssistant && last.Streaming) {
		ui.Text(c, "正在思考").FontSize(11.5).TextColor(c.Theme().TextMuted).Tooltip(turnTitle(turn, true))
	}
}

func (a *App) liveStepGroup(c *ui.Context, v transcriptView, group []*model.Block, wait string) {
	var first *model.Tool
	var commands, other, failures, computer int
	var pending bool
	for _, b := range group {
		if b.Kind != model.BlockTool || b.Tool == nil {
			continue
		}
		tool := b.Tool
		if first == nil {
			first = tool
		}
		command, poll := codex.CommandActivity(tool.Name)
		switch {
		case tool.Kind == engine.ToolKindComputer:
			computer++
		case poll:
		case command || tool.Kind == model.ToolShell:
			commands++
		default:
			other++
		}
		pending = pending || tool.Status == "pending"
		if tool.Status == "failed" {
			failures++
		}
	}
	if first == nil {
		for _, b := range group {
			a.stepRow(c, v, b)
		}
		return
	}
	label := "已运行"
	if pending {
		label = "正在执行"
	}
	switch {
	case computer > 0:
		label = computerSteps(computer, commands, other, pending)
	case commands > 0 && other == 0:
		label += fmt.Sprintf(" %d 条命令", commands)
	case commands+other > 0:
		label += fmt.Sprintf(" %d 个操作", commands+other)
	case pending:
		label = "正在等待结果"
	default:
		label = "已等待结果"
	}
	tm := c.Theme()
	color, mark := tm.TextMuted, terminalMark
	if computer > 0 {
		mark = computerMark
	}
	if wait != "" {
		color = tm.Warning
		label = wait + " · " + fmt.Sprintf("%d 个工具", commands+other+computer)
	}
	row := ui.Row(c).Gap(6).AlignItems(ui.Center).AlignSelf(ui.Start).Padding(2, 0).
		Role(ui.RoleButton).Label(label)
	if row.Hovered() {
		row.Background(tm.SurfaceHover)
	}
	row.Children(func() {
		if pending && wait == "" {
			ui.Spinner(c).Size(11, 11)
		} else {
			ui.Icon(c, mark).Size(12, 12).TextColor(color)
		}
		ui.Text(c, label).FontSize(11.5).TextColor(color)
		if failures > 0 {
			ui.Text(c, fmt.Sprintf("· %d 次失败", failures)).FontSize(11.5).TextColor(tm.Danger)
		}
		arrow := chevronRightMark
		if first.Open {
			arrow = chevronDownMark
		}
		ui.Icon(c, arrow).Size(7, 7).TextColor(tm.TextMuted)
	})
	if row.Clicked() {
		first.Open = !first.Open
	}
	if first.Open {
		a.expandedSteps(c, v, group, &first.Open)
	}
}

func computerSteps(count, commands, other int, pending bool) string {
	label := fmt.Sprintf("%d 次电脑操作", count)
	if commands > 0 {
		label += fmt.Sprintf(" · %d 条命令", commands)
	}
	if other > 0 {
		label += fmt.Sprintf(" · %d 个其他工具", other)
	}
	if pending {
		return "正在执行 · " + label
	}
	return label
}

func stepGroupLabel(g *turnview.StepGroup, wait string) string {
	label := summaryFoldLabel(&model.Turn{ToolCount: g.Tools, ThinkingCount: g.Thinking})
	if wait != "" {
		return wait + " · " + label
	}
	if n := g.Kinds[engine.ToolKindComputer]; n > 0 {
		commands := g.Kinds[engine.ToolKindShell]
		return computerSteps(n, commands, g.Tools-n-commands, g.Pending > 0)
	}
	if g.ComputerTitle != "" && g.Tools == 0 {
		return oneLine(g.ComputerTitle, 60)
	}
	if g.Pending > 0 {
		return "正在执行 · " + label
	}
	return label
}

// The details stay separate from the visible message blocks. Multiple
// disclosures in the same turn reuse the same detail read.
func (a *App) summarySteps(c *ui.Context, v transcriptView, t *model.Turn, b *model.Block, wait string) {
	g := b.Steps
	label := stepGroupLabel(g, wait)
	if g.Failed > 0 {
		label += fmt.Sprintf(" · %d 次失败", g.Failed)
	}
	if g.DurationMS >= 50 {
		label += fmt.Sprintf(" · %.1f 秒", float64(g.DurationMS)/1000)
	}
	var full *model.Turn
	if feed := a.conversationFeed; feed != nil && feed.key == v.detail.Session.Key {
		full = feed.loadedTurns[t.Key]
	}
	if a.turnLoading(v.detail, t) {
		label += " · 加载中"
	}
	if a.turnLoadError(v.detail, t) != "" {
		label += " · 点击重试"
	}
	tm := c.Theme()
	color, mark := tm.TextMuted, terminalMark
	if g.Kinds[engine.ToolKindComputer] > 0 || g.ComputerTitle != "" {
		mark = computerMark
	}
	if wait != "" {
		color = tm.Warning
	}
	row := ui.Row(c).Gap(5).Padding(2, 0).AlignItems(ui.Center).AlignSelf(ui.Start).Role(ui.RoleButton).Label(label)
	if row.Hovered() {
		row.Background(tm.SurfaceHover)
	}
	row.Children(func() {
		ui.Icon(c, mark).Size(12, 12).TextColor(color)
		ui.Text(c, label).FontSize(11.5).TextColor(color)
		arrow := chevronRightMark
		if b.Open {
			arrow = chevronDownMark
		}
		ui.Icon(c, arrow).Size(7, 7).TextColor(tm.TextMuted)
	})
	if row.Clicked() {
		b.Open = !b.Open || a.turnLoadError(v.detail, t) != ""
		if b.Open && full == nil {
			a.loadSummaryTurn(v.detail.Session.Key, t)
		}
	}
	if b.Open && full != nil && g.From >= 0 && g.To <= len(full.Blocks) && g.From < g.To {
		if group, _ := turnview.Group(full.Blocks, g.From); group.To == g.To {
			a.expandedSteps(c, v, full.Blocks[g.From:g.To], &b.Open)
		}
	}
}
