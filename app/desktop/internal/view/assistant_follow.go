package view

import (
	"strconv"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/egoist/mygo/ui"
)

func assistantDate(ms int64, now time.Time) string {
	if ms <= 0 {
		return ""
	}
	dt := time.UnixMilli(ms).In(now.Location())
	if dt.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return dt.Format("15:04")
	}
	if dt.Format(time.DateOnly) == now.AddDate(0, 0, -1).Format(time.DateOnly) {
		return "昨天 " + dt.Format("15:04")
	}
	if dt.Year() != now.Year() {
		return dt.Format("2006/01/02")
	}
	return dt.Format("01/02 15:04")
}

func assistantNeedsAction(th gatewayapi.AssistantThread) bool {
	return th.Attention > 0 || th.WaitingRuns > 0
}
func (st *assistantState) visibleThreads() []gatewayapi.AssistantThread {
	needle := strings.ToLower(strings.TrimSpace(st.search))
	var result []gatewayapi.AssistantThread
	for _, th := range st.data.Threads {
		if th.Archived != st.archived || (st.attentionOnly && !assistantNeedsAction(th)) {
			continue
		}
		if !strings.Contains(strings.ToLower(th.Title+" "+th.Preview), needle) {
			continue
		}
		result = append(result, th)
	}
	return result
}

func (a *App) assistantThreads(c *ui.Context, st *assistantState) {
	t := c.Theme()
	now := time.Now()
	needs := 0
	for _, th := range st.data.Threads {
		if !th.Archived && assistantNeedsAction(th) {
			needs++
		}
	}
	ui.Column(c).FillWidth().MaxWidth(assistantWidth).AlignSelf(ui.Center).Grow(1).Gap(12).Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "我的助理").FontSize(22).Bold()
			ui.Spacer(c)
			ui.TextInput(c, &st.search).Placeholder("搜索助理或最近回复").Width(216)
			if st.search != "" && ui.Button(c, "清除").Clicked() {
				st.search = ""
			}
		})
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
			if a.recapChip(c, "全部", !st.archived && !st.attentionOnly) {
				st.archived = false
				st.attentionOnly = false
			}
			if a.recapChip(c, "需处理 "+strconv.Itoa(needs), st.attentionOnly) {
				st.archived = false
				st.attentionOnly = true
			}
			if a.recapChip(c, "已归档", st.archived) {
				st.archived = true
				st.attentionOnly = false
			}
		})
		threads := st.visibleThreads()
		if len(threads) == 0 {
			msg := "点「创建助理」，为它设置角色和长期记忆。"
			switch {
			case st.search != "":
				msg = "没有匹配的助理，试试其他关键词。"
			case st.archived:
				msg = "还没有归档助理。"
			case st.attentionOnly:
				msg = "暂时没有需要你处理的任务。"
			}
			ui.Text(c, msg).TextColor(t.TextMuted).Padding(24, 0)
			return
		}
		ui.Scroll(c).FillWidth().Grow(1).Children(func() {
			ui.Column(c).FillWidth().Gap(4).Children(func() {
				for _, th := range threads {
					c.Key("assistant-thread-" + th.ID)
					row := ui.Row(c).FillWidth().AlignItems(ui.Center).Padding(14, 14).Gap(12).Radius(12)
					if row.Hovered() {
						row.Background(t.SurfaceHover)
					}
					row.Children(func() {
						botPortrait(c, th.Avatar, 38)
						ui.Column(c).MinWidth(0).Grow(1).Gap(7).Children(func() {
							ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
								title := th.Title
								if title == "" {
									title = "新助理"
								}
								ui.Text(c, title).SingleLine().FontSize(15).FontWeight(600).Grow(1).MinWidth(0).Tooltip(title)
								if assistantNeedsAction(th) {
									badge(c, "需处理", t.Warning, tint(t.Warning, .1))
								}
								if th.Pending {
									badge(c, "回复中", t.Accent, tint(t.Accent, .1))
								}
								ui.Text(c, assistantDate(th.Updated, now)).TextColor(t.TextMuted).FontSize(12)
							})
							if st.data.Host != nil {
								ui.Text(c, assistantLocation(st.data.Host, th)).SingleLine().FontSize(12).TextColor(t.TextMuted)
							}
							preview := th.Preview
							if draft := st.drafts[th.ID]; draft != nil && strings.TrimSpace(*draft) != "" {
								preview = "草稿 · " + strings.Join(strings.Fields(*draft), " ")
							}
							if preview == "" && th.Pending {
								preview = "正在处理你的消息…"
							}
							if preview != "" {
								ui.Text(c, preview).SingleLine().FillWidth().FontSize(13).TextColor(t.TextMuted)
							}
							var tags []string
							if s := assistantRunStatus(th); s != "" {
								tags = append(tags, s)
							}
							if th.TodoCount > 0 {
								tags = append(tags, strconv.Itoa(th.TodoCount)+" 项待办")
							}
							if th.WatchCount > 0 {
								tags = append(tags, "监听 "+strconv.Itoa(th.WatchCount)+" 个会话")
							}
							if th.NextAlarm > 0 {
								tags = append(tags, "下次提醒 "+assistantDate(th.NextAlarm, now))
							}
							if len(tags) > 0 {
								ui.Text(c, strings.Join(tags, "   ·   ")).SingleLine().FillWidth().TextColor(t.Accent).FontSize(12)
							}
						})
					})
					if row.Clicked() {
						a.askAssistant(gatewayapi.AssistantRequest{Op: "open", ThreadID: th.ID})
					}
					ui.Divider(c)
				}
			})
		})
	})
}

// Details live on the message, so browsing them never mutates the transcript.
func (st *assistantState) operationView(c *ui.Context, msg gatewayapi.AssistantMessage) {
	steps := msg.Operations
	if len(steps) == 0 {
		return
	}
	t := c.Theme()
	expanded := msg.Pending || st.traceID == msg.ID
	if !msg.Pending {
		label := "查看 " + strconv.Itoa(len(steps)) + " 步操作"
		if expanded {
			label = "收起操作"
		}
		color := t.TextMuted
		for _, s := range steps {
			if s.Status == "failed" {
				color = t.Warning
				if !expanded {
					label += " · 有未成功的操作"
				}
				break
			}
		}
		el := ui.Text(c, label).AlignSelf(ui.Start).FontSize(12).TextColor(color).Padding(4, 8).Radius(6).Background(tint(color, .07))
		if el.Clicked() {
			if expanded {
				st.traceID = ""
			} else {
				st.traceID = msg.ID
			}
		}
	}
	if !expanded {
		return
	}
	ui.Column(c).FillWidth().Gap(7).Padding(10, 12).Radius(10).Background(tint(t.Text, .035)).Children(func() {
		for _, step := range steps {
			ui.Row(c).FillWidth().Gap(9).AlignItems(ui.Center).Children(func() {
				switch step.Status {
				case "running":
					ui.Spinner(c).Label("执行中")
				case "failed":
					ui.Text(c, "!").TextColor(t.Warning).FontWeight(600)
				case "completed":
					ui.Text(c, "✓").TextColor(t.Success)
				default:
					ui.Text(c, "·").TextColor(t.TextMuted)
				}
				ui.Text(c, step.Label).MinWidth(0).Grow(1).SingleLine().Tooltip(step.Label).FontSize(13)
				if step.Detail != "" {
					ui.Text(c, step.Detail).FontSize(12).TextColor(t.TextMuted).SingleLine()
				}
			})
		}
	})
}
