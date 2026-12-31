package view

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/egoist/mygo/ui"
)

// settingsRemote configures the daemon's gateway client. Turning remote mode
// off keeps the server and token, so turning it back on needs no retyping.
func (a *App) settingsRemote(c *ui.Context) {
	t := c.Theme()
	s := a.settings
	if ui.Button(c, "助理设置 · 开关、模型与 API Key").Clicked() {
		a.openAssistant("settings")
		return
	}
	if _, ok := a.src.(source.RemoteConfigurer); !ok {
		ui.Text(c, "当前版本无法设置远程模式。").FontSize(11.5).TextColor(t.TextMuted)
		return
	}
	if s.remoteLoading {
		ui.Spinner(c).Label("正在读取网关设置")
		return
	}
	preferenceGroup(c, "远程访问", func() {
		preferenceRow(c, "远程模式", "开关只使用已保存的网关配置。关闭后仍保留配置。", func() {
			if s.remote.Enabled && s.remote.Connected {
				badge(c, "已连接", t.Success, tint(t.Success, .12))
			}
			if ui.Switch(c, &s.remoteOn).Label("远程模式").Disabled(s.remoteSaving).Changed() {
				a.writeRemoteSettings(true)
			}
		})
	})
	preferenceGroup(c, "网关连接", func() {
		for idx, item := range []struct {
			label, hint string
			value       *string
		}{
			{"网关地址", "https://gateway.example.com", &s.remoteURL},
			{"访问令牌", "网关的访问令牌", &s.remoteToken},
			{"CA 证书（可选）", "自签证书的 PEM 路径", &s.remoteCA},
		} {
			if idx > 0 {
				ui.Divider(c)
			}
			ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Padding(12, 0).Children(func() {
				ui.Text(c, item.label).FontSize(13).Width(112)
				field := ui.TextInput(c, item.value).Label(item.label).Grow(1).MinWidth(0).Padding(8, 10).Background(t.Background)
				hint := item.hint
				if item.value == &s.remoteToken {
					field.Password()
					if s.remote.TokenSet {
						hint = "已保存，使用原地址可留空"
					}
				}
				if field.Placeholder(hint).Changed() {
					s.remoteSaved, s.remoteErr = false, ""
				}
			})
		}
	})
	ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
		if s.remoteSaving {
			ui.Text(c, "正在保存…").FontSize(12).TextColor(t.TextMuted)
		} else if s.remoteErr != "" {
			ui.Text(c, s.remoteErr).FontSize(12).TextColor(t.Danger).MinWidth(0).Shrink(1).Tooltip(s.remoteErr)
		} else if s.remote.Error != "" {
			ui.Text(c, s.remote.Error).FontSize(12).TextColor(t.Danger).MinWidth(0).Shrink(1).Tooltip(s.remote.Error)
		} else if s.remoteDirty() {
			ui.Text(c, "网关配置尚未保存").FontSize(12).TextColor(t.TextMuted)
		} else if s.remoteSaved {
			ui.Text(c, "已保存").FontSize(12).TextColor(t.Success)
		}
		ui.Spacer(c)
		if ui.PrimaryButton(c, "保存").Disabled(s.remoteSaving).Clicked() {
			a.saveRemoteSettings()
		}
	})
}

// settingsMachineHead opens one machine's group on the Agent page: who it is,
// whether it is online, and how much it has collected. The agents under it are
// the ones that machine reported.
func (a *App) settingsMachineHead(c *ui.Context, m model.Machine) {
	t := c.Theme()
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Padding(4, 0, 0, 0).Children(func() {
		ui.Icon(c, machineMark).Size(13, 13).TextColor(t.TextMuted)
		ui.Text(c, m.Name).FontSize(13).FontWeight(700)
		if m.Local {
			badge(c, "本机", t.Success, tint(t.Success, 0.14))
		}
		ui.Spacer(c)
		ui.Text(c, fmt.Sprintf("%d 个会话", m.Sessions)).FontSize(10.5).TextColor(t.TextMuted)
		dot := t.TextMuted
		label := "离线"
		if m.Online {
			dot, label = t.Success, "在线"
		}
		ui.Row(c).Width(6).Height(6).Radius(3).Background(dot)
		ui.Text(c, label).FontSize(10.5).TextColor(dot)
		if !m.LastSeen.IsZero() {
			ui.Text(c, "最近心跳 "+relative(m.LastSeen)).FontSize(10.5).TextColor(t.TextMuted)
		} else if !m.Updated.IsZero() {
			ui.Text(c, "更新于 "+relative(m.Updated)).FontSize(10.5).TextColor(t.TextMuted)
		}
	})
}

func (a *App) settingsAgents(c *ui.Context) {
	t := c.Theme()
	s := a.settings
	if len(s.machines) == 0 {
		ui.Text(c, "还没有机器，无法读取 agent。").
			FontSize(11.5).TextColor(t.TextMuted)
		return
	}
	if s.defaultsErr != "" {
		ui.Text(c, s.defaultsErr).FontSize(11).TextColor(t.Danger)
	}
	// The subscription quota is part of an agent: it is the same answer
	// /usage gives in a conversation, so it lives beside the machines and
	// their CLIs rather than in the cost page.
	a.settingsQuotaOverview(c)
	for _, m := range s.machines {
		a.settingsMachineHead(c, m)
		if err := s.agentErrs[m.Name]; err != "" {
			ui.Text(c, "读取失败: "+err).FontSize(10.5).TextColor(t.Danger).SingleLine().Tooltip(err)
			continue
		}
		list := s.agents[m.Name]
		if len(list) == 0 {
			ui.Text(c, "没有上报 agent。").FontSize(10.5).TextColor(t.TextMuted)
			continue
		}
		ui.Column(c).FillWidth().Children(func() {
			for idx, e := range list {
				if idx > 0 {
					ui.Divider(c)
				}
				ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Start).
					Padding(13, 6).Children(func() {
					engineAvatar(c, e.ID, 22)
					ui.Column(c).Grow(1).MinWidth(0).Gap(6).Children(func() {
						ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Text(c, e.Name).FontSize(13.5).FontWeight(600).Shrink(1).MinWidth(0).SingleLine().Tooltip(e.Name)
							if e.Installed {
								badge(c, "已安装", t.Success, tint(t.Success, 0.14))
							} else {
								badge(c, "未安装", t.TextMuted, tint(t.Text, 0.06))
							}
							if e.Version != "" {
								ui.Text(c, e.Version).FontSize(11.5).Shrink(1).MinWidth(0).SingleLine().TextColor(t.TextMuted)
							}
							if m.Local && e.Installed {
								ui.Spacer(c)
								a.settingsModelSync(c, e)
							}
						})
						if e.Path != "" {
							ui.Text(c, shortPath(e.Path)).FontSize(11.5).TextColor(t.TextMuted).
								SingleLine().Tooltip(e.Path)
						}
						// The default model is the picker below, so this line only
						// names what the CLI reported.
						if line, tip := agentModelsLine(e.Models, e.Efforts); line != "" {
							ui.Text(c, line).FontSize(12).TextColor(t.TextMuted).
								SingleLine().Tooltip(tip)
						} else if e.Installed {
							ui.Text(c, "没有读到模型列表").FontSize(10.5).TextColor(t.TextMuted)
						}
						if e.Installed {
							a.settingsAgentDefaults(c, m.Name, e)
						}
					})
				})
			}
		})
	}
}

func (a *App) settingsModelSync(c *ui.Context, agent source.EngineInfo) {
	src, ok := a.src.(interface {
		SyncAgentModels(context.Context, string) (bool, error)
	})
	if !ok {
		return
	}
	s, t := a.settings, c.Theme()
	status := s.modelSync[agent.ID]
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		label := "同步 " + agent.Name + " 的模型"
		color := t.TextMuted
		if status.busy {
			label = agent.Name + " 正在同步模型"
			color = tint(color, 0.45)
		}
		button := ui.ButtonBase(c).Role(ui.RoleButton).Label(label).Tooltip(label).
			Size(24, 24).Radius(6).Background(tint(t.TextMuted, 0.08)).Disabled(status.busy)
		if !status.busy && button.Hovered() {
			button.Background(t.SurfaceHover)
		}
		button.Children(func() {
			ui.Icon(c, refreshMark).Size(12, 12).TextColor(color)
		})
		if button.Clicked() {
			s.modelSync[agent.ID] = modelSyncState{busy: true}
			a.background(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				updated, err := src.SyncAgentModels(ctx, agent.ID)
				a.onMain(func() {
					if a.settings != s {
						return
					}
					result := modelSyncState{success: updated}
					switch {
					case err != nil:
						result.err = err.Error()
					case !updated:
						result.err = "同步失败，已保留原有列表"
					}
					s.modelSync[agent.ID] = result
					a.reloadSettings()
				})
			})
		}
		if status.err != "" {
			ui.Text(c, status.err).FontSize(10.5).TextColor(t.Danger).SingleLine().Tooltip(status.err)
		}
		if status.success {
			ui.Text(c, "模型已同步").FontSize(10.5).TextColor(t.Success)
		}
	})
}

// agentModelsLine is the row's one line about the catalog: a few model names
// and how many there are, since a CLI can report dozens. The tooltip keeps
// them one per line.
func agentModelsLine(models, efforts []string) (line, tip string) {
	const shown = 3
	var parts []string
	if len(models) > 0 {
		list, more := models, ""
		if len(models) > shown {
			list, more = models[:shown], fmt.Sprintf(" … 共 %d 个模型", len(models))
		}
		parts = append(parts, "模型: "+strings.Join(list, ", ")+more)
		tip = strings.Join(models, "\n")
	}
	if len(efforts) > 0 {
		parts = append(parts, "思考: "+strings.Join(efforts, ", "))
		if tip != "" {
			tip += "\n\n"
		}
		tip += "思考: " + strings.Join(efforts, ", ")
	}
	return strings.Join(parts, " · "), tip
}
