package view

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/egoist/mygo/ui"
)

type actionForm struct {
	expanded bool
	answers  map[string]*string
	choices  map[string][]string
	sending  bool
	sent     bool
	err      string
}

type actionKey struct{ session, turn, id string }

var actionTitles = map[string]string{
	"confirm": "请确认", "permissions": "请求本轮权限", "tool": "需要批准工具调用",
	"command": "需要批准命令", "files": "需要批准文件修改", "network": "需要批准网络访问", "input": "需要补充信息",
}

var decisionLabels = map[string]string{
	"skip": "跳过", "grantTurn": "仅本轮允许", "accept": "允许一次", "decline": "拒绝", "cancel": "停止本轮",
}

func (a *App) agentActions(c *ui.Context) {
	d := a.detail
	api, ok := a.src.(interface {
		ReplyAgentAction(context.Context, daemonapi.FleetActionReply) error
	})
	current := map[actionKey]*actionForm{}
	defer func() { a.actionForms = current }()
	if !ok || d == nil || len(d.Actions) == 0 || d.Session.ManagedID == "" || d.Session.Status != "in_progress" {
		return
	}
	_, h := c.Size()
	ui.Scroll(c).FillWidth().MaxWidth(a.chatWidth()).AlignSelf(ui.Center).MaxHeight(max(160, min(400, h*.5))).Gap(6).Padding(0, 0, 8, 0).Children(func() {
		for _, pending := range d.Actions {
			action := pending.Action
			title := actionTitles[action.Kind]
			if title == "" {
				continue
			}
			key := actionKey{d.Session.Key, pending.TurnID, action.ID}
			form := a.actionForms[key]
			if form == nil {
				form = &actionForm{answers: map[string]*string{}, choices: map[string][]string{}}
				for _, q := range action.Questions {
					form.answers[q.ID] = new(q.Prefill)
				}
			}
			current[key] = form
			submit := func(answer engine.ActionReply) {
				if form.sending || form.sent {
					return
				}
				form.sending, form.err = true, ""
				a.watching.Add(1)
				a.background(func() {
					defer a.watching.Done()
					ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
					defer cancel()
					err := api.ReplyAgentAction(ctx, daemonapi.FleetActionReply{
						Key: key.session, TurnID: key.turn, ActionID: key.id, Answer: answer,
					})
					a.onMain(func() {
						form.sending, form.sent = false, err == nil
						if err != nil {
							form.err = err.Error()
						}
						if a.win != nil {
							a.win.Invalidate()
						}
					})
				})
			}
			t := c.Theme()
			ui.Column(c).FillWidth().Padding(12, 14).Gap(8).Background(t.Surface).Border(1, t.Border).Radius(14).Children(func() {
				actionDetails(c, title, d.Session.Engine, action, form)
				canAnswer := !form.sending && !form.sent
				for _, q := range action.Questions {
					if q.Header != "" {
						ui.Text(c, q.Header).FontSize(11).TextColor(t.TextMuted)
					}
					question := q.Question
					if q.MultiSelect {
						question += "（可多选）"
					}
					ui.Text(c, question).FontSize(13).Bold()
					value := form.answers[q.ID]
					for _, option := range q.Options {
						label := option.Label
						selected := *value == label && !q.MultiSelect || slices.Contains(form.choices[q.ID], label)
						if selected {
							label = "✓ " + label
						}
						if ui.Button(c, label).Disabled(!canAnswer).Clicked() {
							if !q.MultiSelect {
								*value = option.Label
							} else if selected {
								form.choices[q.ID] = slices.DeleteFunc(form.choices[q.ID], func(v string) bool { return v == option.Label })
							} else {
								form.choices[q.ID] = append(form.choices[q.ID], option.Label)
							}
						}
						if option.Description != "" {
							ui.Text(c, option.Description).TextColor(t.TextMuted).FontSize(11)
						}
					}
					if q.IsOther || len(q.Options) == 0 {
						placeholder := q.Placeholder
						if placeholder == "" {
							placeholder = "输入回答"
						}
						ui.TextArea(c, value).Lines(1, 4).FillWidth().Label(q.Question).Placeholder(placeholder).Disabled(!canAnswer)
					}
				}
				ui.Row(c).FillWidth().Wrap().Justify(ui.End).Gap(8).Children(func() {
					if action.Kind == "input" {
						reply := engine.ActionReply{Answers: map[string]string{}, Choices: map[string][]string{}}
						for id, value := range form.answers {
							reply.Answers[id] = *value
							if choices := form.choices[id]; len(choices) > 0 {
								reply.Choices[id] = slices.Clone(choices)
							}
						}
						if ui.PrimaryButton(c, "提交回答").Disabled(!canAnswer || action.Validate(reply) != nil).Clicked() {
							submit(reply)
						}
					}
					for _, decision := range action.Decisions {
						label := decisionLabels[decision]
						if label == "" {
							continue
						}
						// The three decisions are not equals: approving is the
						// action the card asks for, stopping the turn destroys
						// work in flight, and declining sits between them.
						var btn ui.Element
						switch decision {
						case "accept", "grantTurn":
							btn = ui.PrimaryButton(c, label)
						case "cancel":
							btn = ui.Button(c, label).TextColor(t.Danger).
								Tooltip("结束当前 turn；排队消息保留")
						default:
							btn = ui.Button(c, label)
						}
						if btn.Disabled(!canAnswer).Clicked() {
							submit(engine.ActionReply{Decision: decision})
						}
					}
				})
				switch {
				case form.err != "":
					ui.Text(c, form.err).FontSize(11).TextColor(t.Warning)
				case form.sending:
					ui.Text(c, "正在提交…").FontSize(11).TextColor(t.TextMuted)
				case form.sent:
					ui.Text(c, "已提交，等待智能体确认…").FontSize(11).TextColor(t.TextMuted)
				}
			})
		}
	})
}

// Keep the decision buttons in reach. A write's contents are untrusted
// plain text, including when the file itself contains Markdown.
func actionDetails(c *ui.Context, title, agent string, action engine.Action, form *actionForm) {
	t := c.Theme()
	write := action.Write
	if action.Kind == "files" && write != nil {
		title = "允许写入文件？"
		if write.Overwrite {
			title = "允许覆盖文件？"
		}
	}
	ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(7).Children(func() {
		if action.Kind == "files" {
			ui.Icon(c, pencilMark).Size(15, 15).TextColor(t.Warning)
		}
		ui.Text(c, title).Bold().FontSize(13).TextColor(t.Text)
		if agent != "" {
			ui.Text(c, agent).FontSize(11).TextColor(t.TextMuted).Background(t.SurfaceHover).Padding(2, 6).Radius(5)
		}
		if write != nil {
			ui.Text(c, fmt.Sprintf("%d 个字符", utf8.RuneCountInString(action.Command))).FontSize(11).TextColor(t.TextMuted)
		}
	})
	if write != nil {
		ui.Text(c, write.Path).FontSize(12).TextColor(t.Text).FillWidth()
	}
	if action.Reason != "" && (write == nil || action.Reason != write.Path) {
		ui.Text(c, action.Reason).FontSize(12).TextColor(t.Text).FillWidth()
	}
	if action.CWD != "" {
		ui.Text(c, action.CWD).FontSize(11).TextColor(t.TextMuted).FillWidth()
	}
	text := action.Command
	if text == "" && write == nil {
		return
	}
	if write != nil && text == "" {
		ui.Text(c, "将写入空文件").FontSize(12).TextColor(t.Warning)
		return
	}
	long := write != nil || len(text) > 240 || strings.Count(text, "\n") >= 3
	if long {
		label := "查看完整内容"
		if form.expanded {
			label = "收起内容"
		}
		if ui.Button(c, label).FontSize(12).TextColor(t.Accent).Clicked() {
			form.expanded = !form.expanded
		}
		if !form.expanded {
			if write == nil {
				ui.Text(c, oneLine(text, 100)).FontSize(12).MaxLines(2).TextColor(t.TextMuted).FillWidth()
			}
			return
		}
	}
	_, h := c.Size()
	ui.Scroll(c).FillWidth().MaxHeight(min(150, max(60, h*.5-184))).Background(t.SurfaceHover).Radius(8).Padding(8, 10).Children(func() {
		ui.Text(c, text).Font("monospace").FontSize(12).FillWidth().TextColor(t.Text)
	})
}
