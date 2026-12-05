package view

import (
	"context"
	"strings"

	"github.com/AllenXu93/oneAgent/daemonapi"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

type actionForm struct {
	answers map[string]*string
	sending bool
	sent    bool
	err     string
}

type actionKey struct{ session, turn, id string }

var actionTitles = map[string]string{
	"command": "需要批准命令", "files": "需要批准文件修改", "network": "需要批准网络访问", "input": "需要补充信息",
}

var decisionLabels = map[string]string{
	"accept": "允许一次", "decline": "拒绝", "cancel": "停止本轮",
}

func (a *App) agentActions(c *ui.Context) {
	d := a.detail
	api, ok := a.src.(interface {
		ReplyAgentAction(context.Context, daemonapi.FleetActionReply) error
	})
	current := map[actionKey]*actionForm{}
	defer func() { a.actionForms = current }()
	if !ok || d.Session.ManagedID == "" || d.Session.Status != "in_progress" {
		return
	}
	for _, pending := range d.Actions {
		action := pending.Action
		title := actionTitles[action.Kind]
		if title == "" {
			continue
		}
		key := actionKey{d.Session.Key, pending.TurnID, action.ID}
		form := a.actionForms[key]
		if form == nil {
			form = &actionForm{answers: map[string]*string{}}
			for _, q := range action.Questions {
				form.answers[q.ID] = new(string)
			}
		}
		current[key] = form
		submit := func(answer engine.ActionReply) {
			form.sending, form.err = true, ""
			a.watching.Add(1)
			go func() {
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
			}()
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
				ui.Text(c, q.Question).FontSize(12).TextColor(t.Text)
				value := form.answers[q.ID]
				for _, option := range q.Options {
					label := option.Label
					if *value == label {
						label = "✓ " + label
					}
					if ui.Button(c, label).Tooltip(option.Description).Disabled(!canAnswer).Clicked() {
						*value = option.Label
					}
				}
				if canAnswer && (q.IsOther || len(q.Options) == 0) {
					ui.TextArea(c, value).Lines(1, 3).FillWidth().Placeholder("输入回答")
				}
			}
			ui.Row(c).Gap(8).Children(func() {
				if action.Kind == "input" {
					answers := make(map[string]string, len(form.answers))
					complete := true
					for id, value := range form.answers {
						answers[id] = strings.TrimSpace(*value)
						complete = complete && answers[id] != ""
					}
					if ui.Button(c, "提交回答").Disabled(!canAnswer || !complete).Clicked() {
						submit(engine.ActionReply{Answers: answers})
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
					case "accept":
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
				ui.Text(c, "已提交，等待 Codex 确认…").FontSize(11).TextColor(t.TextMuted)
			}
		})
	}
}
