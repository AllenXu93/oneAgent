package view

import (
	"context"
	"slices"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/egoist/mygo/ui"
)

type actionForm struct {
	answers map[string]*string
	choices map[string][]string
	sending bool
	sent    bool
	err     string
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
	ui.Scroll(c).FillWidth().MaxHeight(max(140, min(360, h*.42))).Gap(6).Children(func() {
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
			ui.Column(c).FillWidth().Padding(10, 12).Gap(6).Border(1, t.Warning).Radius(8).Children(func() {
				ui.Text(c, title).Bold().TextColor(t.Text)
				for _, text := range []string{action.Reason, action.Command, action.CWD} {
					if text != "" {
						ui.Text(c, text).FontSize(12).TextColor(t.Text)
					}
				}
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
				ui.Row(c).FillWidth().Wrap().Gap(8).Children(func() {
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
