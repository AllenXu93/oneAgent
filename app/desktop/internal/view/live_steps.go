package view

import (
	"fmt"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine/driver/codex"
	"github.com/egoist/mygo/ui"
)

func hasTool(blocks []*model.Block) bool {
	for _, b := range blocks {
		if b.Kind == model.BlockTool && b.Tool != nil {
			return true
		}
	}
	return false
}

// Each visible message ends a group. Keep the original blocks, including
// polls and reasoning, so expanding a group shows the full ordered trace.
func (a *App) liveSteps(c *ui.Context, v transcriptView, turn *model.Turn, messages, hidden map[*model.Block]bool) {
	var group []*model.Block
	for _, b := range turn.Blocks {
		if messages[b] {
			a.liveStepGroup(c, v, group)
			group = group[:0]
			a.block(c, v, b)
		} else if hidden[b] {
			group = append(group, b)
		}
	}
	a.liveStepGroup(c, v, group)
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
