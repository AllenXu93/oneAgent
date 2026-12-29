package view

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

type contextPart struct {
	name   string
	tokens int64
}
type contextGroup struct {
	contextPart
	parts []contextPart
	names []string
	count int
}

func (g *contextGroup) add(name string, text string) {
	if text == "" {
		return
	}
	g.addTokens(name, engine.TextTokens(text))
}

func (g *contextGroup) addTokens(name string, n int64) {
	if n <= 0 {
		return
	}
	g.tokens += n
	for i, p := range g.parts {
		if p.name == name {
			g.parts[i].tokens += n
			return
		}
	}
	g.parts = append(g.parts, contextPart{name, n})
}

func (g *contextGroup) replaceMeasuredPart(label string, parts []engine.ContextPart) {
	if len(parts) == 0 {
		return
	}
	idx := slices.IndexFunc(g.parts, func(part contextPart) bool { return part.name == label })
	if idx < 0 {
		return
	}
	target := g.parts[idx].tokens
	if target <= 0 {
		return
	}
	var named contextGroup
	for _, part := range parts {
		named.addTokens(part.Name, part.Tokens)
	}
	if named.tokens <= 0 {
		return
	}
	if named.tokens > target {
		budget, weight := target, named.tokens
		named.tokens = 0
		for i, part := range named.parts {
			n := budget * part.tokens / weight
			weight -= part.tokens
			budget -= n
			named.parts[i].tokens = n
			named.tokens += n
		}
	} else if named.tokens < target {
		named.addTokens("其他", target-named.tokens)
	}
	g.parts = slices.Replace(g.parts, idx, idx+1, named.parts...)
	if len(g.names) > g.count {
		g.count = len(g.names)
	}
	g.names = slices.DeleteFunc(slices.Clone(g.names), func(name string) bool {
		return slices.ContainsFunc(parts, func(part engine.ContextPart) bool { return part.Name == name })
	})
}

// Join visible history since compaction with the native prompt inventory.
func estimateInventory(d *model.Detail, inv engine.ContextInventory, used int64, at time.Time) ([]contextGroup, []string) {
	// Agy's tool and instruction counts also belong to the measured call.
	if d.Session.Engine == "agy" && (!inv.At.Equal(at) || inv.Sample.Tokens != used) {
		inv = engine.ContextInventory{}
	}
	var groups [9]contextGroup
	var tools []string
	names := []string{"对话消息", "工具调用", "技能", "MCP 工具", "推理摘要", "系统提示", "系统工具", "指令文件", "子代理"}
	nativeText := inv.Text != (engine.ContextText{}) && (at.IsZero() || inv.At.Equal(at))
	for _, turn := range d.Turns {
		// Summary rows still carry the visible prompt and final reply.
		// Omitted tool output remains unclassified.
		for _, block := range turn.Blocks {
			// Connector history includes calls after the measured context.
			mcp := false
			if block.Kind == model.BlockTool && block.Tool != nil {
				name := strings.ToLower(block.Tool.Name)
				mcp = strings.HasPrefix(name, "mcp__") || strings.HasPrefix(name, "mcp.") || strings.HasPrefix(name, "mcp:")
				if mcp && !slices.Contains(tools, block.Tool.Name) {
					tools = append(tools, block.Tool.Name)
				}
			}
			if nativeText || block.Streaming || block.Time.Before(inv.CompactedAt) || (!at.IsZero() && block.Time.After(at)) {
				continue
			}
			switch block.Kind {
			case model.BlockCompact:
				groups = [9]contextGroup{}
			case model.BlockUser:
				groups[0].add("用户消息", block.Text)
			case model.BlockAssistant:
				groups[0].add("助手回复", block.Text)
			case model.BlockThinking:
				groups[4].add("可见推理", block.Text)
			case model.BlockTool:
				tool := block.Tool
				if tool == nil {
					continue
				}
				idx := 1
				name := strings.ToLower(tool.Name)
				if name == "skill" || strings.HasSuffix(strings.ToLower(tool.Path), "/skill.md") {
					idx = 2
				}
				if mcp {
					idx = 3
				}
				groups[idx].add("调用参数", tool.Input)
				groups[idx].add("工具输出", tool.Output)
			}
		}
	}
	// The local Codex log includes retained messages after compaction and
	// complete tool text even when the desktop has only loaded summary rows.
	if text := inv.Text; nativeText {
		groups[0].addTokens("用户消息", text.User)
		groups[0].addTokens("助手回复", text.Assistant)
		groups[1].addTokens("调用参数", text.Arguments)
		groups[1].addTokens("工具输出", text.Output)
		groups[5].addTokens("系统与开发者消息", text.Developer)
	}
	skillLabel := "技能清单 · 估算"
	if inv.SkillMeasured && (used <= 0 || inv.SkillTokens <= used) {
		skillLabel = "技能清单 · 实测"
	}
	groups[2].addTokens(skillLabel, inv.SkillTokens)
	groups[2].names = inv.Skills
	groups[3].addTokens("工具与服务说明", inv.MCPText)
	groups[3].names = inv.MCP
	groups[5].addTokens("系统提示文本", inv.SystemPrompt)
	groups[6].addTokens("工具定义", inv.ToolDefinitions)
	groups[6].names = inv.SystemTools
	groups[7].addTokens("加载的指令", inv.Instructions)
	groups[8].addTokens("代理清单", inv.AgentText)
	groups[8].names = inv.Agents
	// Only the measured skill inventory is fixed. The model can truncate
	// outputs and summaries, so apportion the remaining budget over estimates
	// if the visible text would otherwise exceed the measured sample.
	var total, fixed int64
	for _, g := range groups {
		total += g.tokens
	}
	if inv.SkillMeasured && inv.SkillTokens <= used {
		fixed = inv.SkillTokens
	}
	if used > 0 && total > used {
		budget, weight := used-fixed, total-fixed
		for i := range groups {
			g := &groups[i]
			g.tokens = 0
			for j, part := range g.parts {
				if i != 2 || part.name != skillLabel || fixed == 0 {
					n := budget * part.tokens / weight
					weight -= part.tokens
					budget -= n
					g.parts[j].tokens = n
				}
				g.tokens += g.parts[j].tokens
			}
		}
	}
	if d.Session.Engine == "agy" && inv.At.Equal(at) && inv.Sample.Tokens == used {
		parts := inv.AgyParts
		groups[2].replaceMeasuredPart(skillLabel, parts.Skills)
		groups[3].replaceMeasuredPart("工具与服务说明", parts.MCP)
		groups[5].replaceMeasuredPart("系统提示文本", parts.SystemPrompt)
		groups[6].replaceMeasuredPart("工具定义", parts.Tools)
		groups[7].replaceMeasuredPart("加载的指令", parts.Rules)
		groups[8].replaceMeasuredPart("代理清单", parts.Agents)
	}
	var out []contextGroup
	for i, g := range groups {
		if g.tokens == 0 && len(g.names) == 0 {
			continue
		}
		g.name = names[i]
		out = append(out, g)
	}
	if left := used - total; left > 0 {
		out = append(out, contextGroup{contextPart: contextPart{"未归类", left}})
	}
	return out, tools
}

func contextUsageColor(fraction float32) ui.Color {
	switch {
	case fraction >= .95:
		return ui.Hex("#E44950")
	case fraction >= .8:
		return ui.Hex("#E58A15")
	default:
		return ui.Hex("#2F80ED")
	}
}

func contextColor(name string) ui.Color {
	switch name {
	case "对话消息":
		return ui.Hex("#3684F6")
	case "工具调用":
		return ui.Hex("#0AB39B")
	case "技能":
		return ui.Hex("#FF8A32")
	case "MCP 工具":
		return ui.Hex("#9067EB")
	case "系统提示":
		return ui.Hex("#DE608C")
	case "系统工具":
		return ui.Hex("#4E64C7")
	case "指令文件":
		return ui.Hex("#87B539")
	case "子代理":
		return ui.Hex("#EB6444")
	case "推理摘要":
		return ui.Hex("#DBAB1B")
	default:
		return ui.Hex("#7DA9E6")
	}
}

func windowSizeLabel(limit int64) string {
	if limit >= 1_000_000 {
		return strconv.FormatFloat(float64(limit)/1e6, 'f', -1, 64) + "M"
	}
	return tokenCount(limit)
}

func (a *App) toolboxContext(c *ui.Context) {
	b, d, t := &a.toolbox, a.detail, c.Theme()
	sample, at, hint := b.contextSample(d)
	used, limit := sample.Tokens, sample.Window
	title, amount := "最近一次调用", ""
	if used == 0 && limit > 0 {
		amount = "窗口 " + windowSizeLabel(limit) + " tokens"
		if hint {
			amount = "≈" + amount
		}
	}
	if used > 0 {
		amount = fmt.Sprintf("%d tokens", used)
		if limit > 0 {
			title = fmt.Sprintf("%.0f%% 已用", 100*float64(used)/float64(limit))
			if hint {
				title = "≈" + title
			}
			amount = tokenCount(used) + " / " + windowSizeLabel(limit) + " tokens"
		}
	} else {
		title = "暂无上下文用量"
		if b.native != nil && b.native.cancel != nil {
			title = "正在读取上下文…"
		}
	}
	sections := b.sections
	ui.Column(c).FillWidth().Padding(8, 8, 10, 8).Gap(9).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Text(c, title).FontSize(16).Bold().Grow(1)
			label := ui.Text(c, amount).FontSize(12).TextColor(t.TextMuted)
			if used > 0 && limit > 0 {
				label.Tooltip(fmt.Sprintf("%d / %d tokens", used, limit))
			}
		})
		if used > 0 && limit > 0 {
			fraction := min(1, float32(used)/float32(limit))
			ui.Box(c).FillWidth().Height(8).Radius(4).Background(tint(t.TextMuted, .15)).DrawOver(func(p *ui.Painter, r ui.Rect) {
				start := r.X
				for _, g := range sections {
					w := r.W * fraction * float32(g.tokens) / float32(used)
					if w > 0 {
						p.Fill(ui.Rect{X: start, Y: r.Y, W: w, H: r.H}, contextColor(g.name), min(1.5, w/2))
					}
					start += w
				}
			})
		}
		if limit > 0 && used > 0 || !at.IsZero() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				if limit > 0 && used > 0 {
					ui.Text(c, "剩余 "+tokenCount(max(0, limit-used))+" tokens").FontSize(11.5).TextColor(t.TextMuted)
				}
				ui.Spacer(c)
				if !at.IsZero() {
					ui.Text(c, "更新于 "+at.Local().Format("01-02 15:04")).FontSize(11).TextColor(t.TextMuted)
				}
			})
		}
	})
	if used > 0 && limit == 0 {
		boxNote(c, engineLabel(d.Session.Engine)+" 记录了用量，但未提供窗口上限，无法计算占用比例。")
	}
	if hint {
		boxNote(c, "窗口按模型估算，实际可用长度以运行环境上报为准。")
	}

	if used == 0 && (b.native == nil || b.native.cancel == nil) {
		if d.Session.Remote {
			boxNote(c, "远端未上报单次用量，累计账单无法换算为当前占用。")
		} else {
			boxNote(c, "没有可用的单次调用记录，累计账单无法换算为当前占用。")
		}
	}
	if len(sections) > 0 {
		ui.Divider(c)
		ui.Row(c).FillWidth().Padding(9, 7, 5, 7).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "上下文组成").FontSize(12).FontWeight(600).Grow(1)
			ui.Text(c, "Tokens").FontSize(10.5).TextColor(t.TextMuted)
			if limit > 0 && used > 0 {
				ui.Text(c, "占窗口").FontSize(10.5).Width(58).TextAlign(ui.End).TextColor(t.TextMuted)
			}
			ui.Box(c).Width(18)
		})
		for _, g := range sections {
			c.Key(g.name)
			active := b.expanded[b.tab][g.name]
			expandable := len(g.parts) > 0 || len(g.names) > 0
			row := ui.Row(c).FillWidth().Padding(7).Radius(6).AlignItems(ui.Center).Gap(7)
			if expandable {
				row.Role(ui.RoleButton).Label(g.name)
				if active {
					row.Background(tint(contextColor(g.name), .1))
				} else if row.Hovered() {
					row.Background(t.SurfaceHover)
				}
			}
			row.Children(func() {
				ui.Box(c).Size(9, 9).Radius(3).Background(contextColor(g.name))
				ui.Text(c, g.name).FontSize(12)
				if badgeCount := max(g.count, len(g.names)); badgeCount > 0 {
					ui.Text(c, fmt.Sprintf("%d", badgeCount)).FontSize(10.5).TextColor(t.TextMuted).Padding(1, 4).Radius(4).Background(tint(t.TextMuted, .09))
				}
				ui.Spacer(c)
				contextAmount(c, g.tokens, limit)
				if expandable {
					arrow := chevronRightMark
					if active {
						arrow = chevronDownMark
					}
					ui.Icon(c, arrow).Size(11, 11).TextColor(t.TextMuted)
				} else {
					ui.Box(c).Width(11)
				}
			})
			if expandable && row.Clicked() {
				b.toggleSection(g.name)
				delete(b.shownNames, g.name)
			}
			if expandable && b.expanded[b.tab][g.name] {
				for _, part := range g.parts {
					ui.Row(c).FillWidth().Padding(3, 25).AlignItems(ui.Center).Gap(7).Children(func() {
						ui.Text(c, part.name).FontSize(11).Grow(1).TextColor(t.TextMuted)
						contextAmount(c, part.tokens, limit)
					})
				}
				if len(g.names) > 0 {
					ui.Column(c).FillWidth().Padding(4, 14, 6, 24).Gap(4).Children(func() {
						shown := min(len(g.names), max(6, b.shownNames[g.name]))
						for _, name := range g.names[:shown] {
							ui.Text(c, name).SingleLine().FontSize(11).FillWidth().TextColor(t.TextMuted).Tooltip(name)
						}
						if shown < len(g.names) {
							caption := fmt.Sprintf("显示更多 · 还有 %d 项", len(g.names)-shown)
							if resultAction(c, chevronDownMark, "显示更多"+g.name, caption, false).AlignSelf(ui.Start).Clicked() {
								if b.shownNames == nil {
									b.shownNames = map[string]int{}
								}
								b.shownNames[g.name] = shown + 12
							}
						}
					})
				}
			}
		}
	}
	driver, err := engine.Lookup(d.Session.Engine)
	canCompact := err == nil && driver.Capabilities().Compact && !completionOnly(d.Session)
	if canCompact || limit > 0 {
		ui.Divider(c)
		ui.Row(c).FillWidth().Padding(4, 7).AlignItems(ui.Center).Children(func() {
			caption := engineLabel(d.Session.Engine)
			if name := homeFirstText(sample.Model, d.Session.Model); name != "" {
				caption += " · " + name
			}
			ui.Text(c, caption).FontSize(11).TextColor(t.TextMuted).Grow(1).MinWidth(0).SingleLine()
			if canCompact {
				if fileButton(c, "压缩上下文", "填入 /compact，发送后执行").Clicked() {
					if a.draft != "" || len(a.attachments) > 0 || len(a.quotes) > 0 {
						c.Toast("请先处理当前草稿")
						return
					}
					a.draft = "/compact "
					b.focusDraft, b.open = true, false
				}
			} else if !hint {
				ui.Text(c, "实测窗口").FontSize(10).FontWeight(500).TextColor(ui.Hex("#2F80ED")).
					Padding(2, 6).Radius(4).Background(tint(ui.Hex("#2F80ED"), .09))
			}
		})
	}
}
func contextAmount(c *ui.Context, n, window int64) {
	if n == 0 {
		ui.Text(c, "—").FontSize(11.5)
		return
	}
	ui.Text(c, tokenCount(n)).FontSize(11.5).Tooltip(fmt.Sprintf("%d tokens", n))
	if window > 0 {
		percent := float64(n) * 100 / float64(window)
		label := fmt.Sprintf("%.1f%%", percent)
		if percent < 0.05 {
			label = "<0.1%"
		}
		ui.Text(c, label).FontSize(11).Width(51).TextAlign(ui.End).TextColor(c.Theme().TextMuted)
	}
}
