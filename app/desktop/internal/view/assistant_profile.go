package view

import (
	"strings"

	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/egoist/mygo/ui"
)

func sameAssistantProfile(x, y *gatewayapi.AssistantProfile) bool {
	return x == y || x != nil && y != nil && *x == *y
}
func (a *App) openAssistantProfile(file string) {
	st := a.assistant
	st.overviewTab = ""
	a.askAssistant(gatewayapi.AssistantRequest{Op: "profile", ThreadID: st.data.ThreadID, Profile: &gatewayapi.AssistantProfile{File: file}})
}
func (a *App) assistantEditorHeader(c *ui.Context, st *assistantState) {
	title, action := "编辑助理", "保存"
	memory := st.profile != nil && st.profile.File == "memory.md"
	if memory {
		title = "编辑长期记忆"
	} else if st.templates != nil {
		title, action = "创建助理", "创建"
	}
	ui.Text(c, title).FontSize(15).FontWeight(600).Grow(1).MinWidth(0).SingleLine()
	if ui.Button(c, "取消").Height(27).Padding(3, 9).FontSize(12).Disabled(st.busy).Clicked() {
		st.profile = nil
		st.newName = ""
		st.templates = nil
		st.directory = nil
		a.askAssistant(st.refresh())
		return
	}
	if ui.PrimaryButton(c, action).Height(27).Padding(3, 11).FontSize(12).Disabled(st.busy || st.templates != nil && (!st.data.Enabled || st.directory != nil || st.hostID != "" && st.data.Host == nil) || !memory && strings.TrimSpace(st.newName) == "").Clicked() {
		p := gatewayapi.AssistantProfile{File: "agent.md"}
		req := gatewayapi.AssistantRequest{Op: "create", Profile: &p}
		if st.profile != nil {
			p = *st.profile
			req.Op = "save_profile"
			req.ThreadID = st.data.ThreadID
		} else {
			p.Body = st.templates[st.template].Body
		}
		if !memory {
			req.Text = strings.TrimSpace(st.newName)
			req.Avatar = st.avatar
		}
		a.askAssistant(req)
	}
}
func (a *App) assistantEditor(c *ui.Context, st *assistantState) {
	t := c.Theme()
	ui.Scroll(c).FillWidth().Grow(1).Children(func() {
		ui.Column(c).FillWidth().MaxWidth(560).AlignSelf(ui.Center).Gap(11).Padding(24, 14).Children(func() {
			memory := st.profile != nil && st.profile.File == "memory.md"
			var body *string
			if st.profile != nil {
				body = &st.profile.Body
			} else {
				a.assistantHosts(c, st, true)
				if st.hostID != "" {
					a.assistantWorkspace(c, st)
				}
				ui.Text(c, "角色模板").FontSize(13).FontWeight(600)
				ui.Row(c).FillWidth().Wrap().Gap(4).Children(func() {
					for i, option := range st.templates {
						if compactTab(c, "角色模板", option.Label, nil, i == st.template, 0).Disabled(st.busy).Clicked() && i != st.template {
							if strings.TrimSpace(st.newName) == "" || st.newName == st.templates[st.template].Name {
								st.newName = option.Name
							}
							st.template = i
						}
					}
				})
				body = &st.templates[st.template].Body
			}
			if !memory {
				ui.Text(c, "头像").FontSize(13).FontWeight(600)
				portraitPicker(c, st)
				ui.Text(c, "助理名称").Padding(10, 0, 0, 0).FontSize(13).FontWeight(600)
				ui.TextInput(c, &st.newName).FillWidth().AutoFocus().Disabled(st.busy).Placeholder("例如，项目跟进助理")
				ui.Text(c, "系统提示词 · agent.md").Padding(10, 0, 0, 0).FontSize(13).FontWeight(600)
			} else {
				ui.Text(c, "长期记忆 · memory.md").FontSize(13).Bold()
			}
			ui.TextArea(c.Key(st.template), body).Lines(8, 18).FillWidth().Disabled(st.busy).Placeholder("写下这位助理的职责、关注范围或回复偏好…")
			hint := "保存后从下一轮开始生效。角色和记忆会发送给模型，请勿填写密钥。"
			if st.templates != nil {
				hint = "留空使用默认角色。创建后，在对话中指定要跟进的会话或提醒时间。"
				if example := st.templates[st.template].Example; example != "" {
					hint = "创建后可以说「" + example + "」"
				}
			}
			ui.Text(c, hint).FillWidth().FontSize(12).TextColor(t.TextMuted)
		})
	})
}
