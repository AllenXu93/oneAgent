package view

import (
	"fmt"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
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
	for _, b := range turn.Blocks {
		if b.Steps != nil {
			a.liveStepGroup(c, v, group)
			group = group[:0]
			a.summarySteps(c, v, turn, b)
		} else if messages[b] {
			a.liveStepGroup(c, v, group)
			group = group[:0]
			a.block(c, v, b)
		} else if hidden[b] {
			group = append(group, b)
		}
	}
	a.liveStepGroup(c, v, group)
	if !running || len(v.detail.Actions) != 0 {
		return
	}
	last := turn.Blocks[len(turn.Blocks)-1]
	if last.Kind == model.BlockWriterWait {
		a.trace(c, v, turn, true, nil)
	} else if runningTool(turn) == nil && !(last.Kind == model.BlockAssistant && last.Streaming) {
		ui.Text(c, "正在思考").FontSize(11.5).TextColor(c.Theme().TextMuted).Tooltip(turnTitle(turn, true))
	}
}

func (a *App) liveStepGroup(c *ui.Context, v transcriptView, group []*model.Block) {
	var first *model.Tool
	var commands, other, failures int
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
	row := ui.Row(c).Gap(6).AlignItems(ui.Center).AlignSelf(ui.Start).Padding(2, 0).
		Role(ui.RoleButton).Label(label)
	if row.Hovered() {
		row.Background(tm.SurfaceHover)
	}
	row.Children(func() {
		if pending {
			ui.Spinner(c).Size(11, 11)
		} else {
			ui.Icon(c, terminalMark).Size(12, 12).TextColor(tm.TextMuted)
		}
		ui.Text(c, label).FontSize(11.5).TextColor(tm.TextMuted)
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

// The details stay separate from the visible message blocks. Multiple
// disclosures in the same turn reuse the same detail read.
func (a *App) summarySteps(c *ui.Context, v transcriptView, t *model.Turn, b *model.Block) {
	g := b.Steps
	label := summaryFoldLabel(&model.Turn{ToolCount: g.Tools, ThinkingCount: g.Thinking})
	if g.Pending > 0 {
		label = "正在执行 · " + label
	}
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
	row := ui.Row(c).Gap(5).Padding(2, 0).AlignItems(ui.Center).AlignSelf(ui.Start).Role(ui.RoleButton).Label(label)
	if row.Hovered() {
		row.Background(tm.SurfaceHover)
	}
	row.Children(func() {
		ui.Icon(c, terminalMark).Size(12, 12).TextColor(tm.TextMuted)
		ui.Text(c, label).FontSize(11.5).TextColor(tm.TextMuted)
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
