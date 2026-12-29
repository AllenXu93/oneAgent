package view

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/memory"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type memoryPage struct {
	snap             memory.Snapshot
	enabled, busy    bool
	policy           memory.Policy
	message, failure string
	follow           bool
	filter           int
	query, confirm   string
	edit             *memory.Note
}

func (a *App) OpenMemory() {
	a.openSettings()
	a.settings.tab = 7
	a.loadMemory()
}

func (a *App) loadMemory() {
	s := a.settings
	if s.memory != nil {
		return
	}
	s.memory = &memoryPage{}
	a.memoryRequest(memory.Action{Kind: "read", Project: memory.GlobalScope})
}

func (a *App) memoryRequest(action memory.Action) {
	s := a.settings
	m := s.memory
	if m.busy {
		return
	}
	src, ok := a.src.(source.MemorySource)
	if !ok {
		m.failure = "请升级本机 oneAgent 服务以使用记忆功能"
		return
	}
	if action.Project == "" {
		action.Project = m.snap.Book.Project
	}
	m.busy, m.message, m.failure = true, "", ""
	a.background(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
		defer cancel()
		result, err := src.ProjectMemory(ctx, action)
		a.onMain(func() {
			if a.settings != s || s.memory != m {
				return
			}
			defer a.invalidate()
			m.busy = false
			if err != nil {
				m.failure = err.Error()
				return
			}
			if action.Kind == "read" || action.Kind == "configure" || action.Kind == "follow" {
				if m.snap.Book.Project != result.Book.Project {
					m.filter = 0
					m.query = ""
				}
				m.follow = result.Book.Follow
				m.enabled, m.policy = result.Book.Enabled, result.Settings
			}
			m.snap = result
			m.confirm, m.edit = "", nil
			m.message = map[string]string{"follow": "已恢复全局默认设置", "configure": "设置已保存，新会话将使用这些设置", "save": "记忆已保存", "forget": "已删除", "tidy": "整理完成", "pin": "已更新置顶状态"}[action.Kind]
		})
	})
}

func (a *App) memoryProject(c *ui.Context, m *memoryPage) {
	project := m.snap.Book.Project
	label, detail := "全局默认", "适用于未单独设置的工作空间"
	opts := []pickOption{{value: memory.GlobalScope, label: label, note: memoryStatus(m.snap.DefaultEnabled), checked: project == memory.GlobalScope}}
	for _, w := range m.snap.Spaces {
		state := memoryStatus(w.Enabled)
		if w.Follow {
			state += " · 跟随全局"
		}
		if project == w.Key {
			label, detail = w.Name, w.Path
		}
		opts = append(opts, pickOption{value: w.Key, label: w.Name, note: state, tip: w.Path, checked: project == w.Key})
	}
	for _, path := range m.snap.Projects {
		opts = append(opts, pickOption{value: path, label: filepath.Base(path), note: path, tip: path, checked: project == path})
	}
	if filepath.IsAbs(project) {
		label, detail = filepath.Base(project), project
	}
	selectPath := func(path string) { a.memoryRequest(memory.Action{Kind: "read", Project: path}) }
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		a.pickChip(c, "memory-project", label, "选择全局或工作空间", pickSpec{large: true, search: true, placeholder: "搜索工作空间", min: 240, max: 490, triggerMax: 180, sections: []pickSection{{options: opts}}}, selectPath)
		ui.Text(c, detail).FontSize(12).TextColor(c.Theme().TextMuted).Grow(1).MinWidth(0).SingleLine().Tooltip(detail)
		if ui.Button(c, "其他目录").Disabled(m.busy).Clicked() {
			go func() {
				paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.win, Title: "选择本机目录", Directory: true})
				if err == nil && len(paths) > 0 {
					a.onMain(func() {
						if a.settings != nil && a.settings.memory == m {
							selectPath(paths[0])
							a.invalidate()
						}
					})
				}
			}()
		}
		if ui.Button(c, "刷新").Disabled(m.busy).Clicked() {
			selectPath(project)
		}
	})
}

func memoryStatus(enabled bool) string {
	if enabled {
		return "已开启"
	}
	return "已关闭"
}

func (a *App) settingsMemory(c *ui.Context) {
	m := a.settings.memory
	if m == nil {
		return
	}
	a.memoryProject(c, m)
	t := c.Theme()
	if m.busy {
		ui.Spinner(c).Size(18, 18).Label("正在处理记忆")
		return
	}
	if m.failure != "" {
		ui.Text(c, m.failure).FontSize(13).TextColor(t.Danger).FillWidth()
	} else if m.message != "" && (a.settings.tab == 8 || (m.follow == m.snap.Book.Follow && m.enabled == m.snap.Book.Enabled && m.policy == m.snap.Settings)) {
		ui.Text(c, m.message).FontSize(13).TextColor(t.Success)
	}
	if m.snap.Book.Project == "" {
		ui.Text(c, "请选择全局默认或一个本机工作空间。").TextColor(t.TextMuted).FillWidth()
		return
	}
	if a.settings.tab == 8 {
		a.memoryList(c, m)
		return
	}
	p := &m.policy
	global := m.snap.Book.Project == memory.GlobalScope
	preferenceGroup(c, "使用范围", func() {
		if global {
			preferenceToggle(c, "全局启用记忆", "工作空间可单独开启或关闭。各空间独立保存，只有全局库中的记忆可以共享。", &m.enabled)
		} else {
			choice := 2
			if m.follow {
				choice = 0
			} else if m.enabled {
				choice = 1
			}
			old := choice
			preferenceRow(c, "当前工作空间", "全局默认"+memoryStatus(m.snap.DefaultEnabled)+"。同一空间内的目录共用记忆。", func() {
				a.lightTabs(c, &choice, "跟随全局", "开启", "关闭")
			})
			if choice != old {
				m.follow = choice == 0
				m.enabled = choice == 1
				if m.follow {
					m.enabled, m.policy = m.snap.DefaultEnabled, m.snap.Defaults
				}
			}
		}
		if !m.enabled {
			return
		}
		ui.Divider(c)
		if m.follow {
			preferenceRow(c, "沿用全局设置", "选择「开启」后可以单独调整。", func() {})
			return
		}
		preferenceToggle(c, "启动时注入核心记忆", "每个库最多 6 条，置顶优先。续聊时不自动检索。", &p.Recall)
		ui.Divider(c)
		preferenceToggle(c, "包含全局记忆", "允许读取全局库中的偏好，同名条目优先使用工作空间版本。", &p.Global)
	})
	if m.enabled && !m.follow {
		preferenceGroup(c, "Agent 与记忆", func() {
			ui.Column(c).FillWidth().Padding(12, 0).Gap(4).Children(func() {
				ui.Checkbox(c, &p.InjectSkill, "向 Agent 注入记忆 Skill")
				ui.Text(c, "Agent 通过 Shell 主动检索和更新当前工作空间的记忆，无需独立模型。").FontSize(12).TextColor(t.TextMuted).FillWidth()
			})
			if global {
				return
			}
			ui.Divider(c)
			var opts []pickOption
			var label, hint string
			current := p.Mode
			if p.ReviewDaily {
				current = "daily-" + p.Mode
			}
			for _, mode := range []struct{ id, title, detail string }{
				{"manual", "关闭", "不运行后台提取任务，仍可使用已勾选的 Skill 或手动保存。"},
				{"daily-local", "每日 · 本地模型", "仅收集开启后的用户原句，跳过问候、用量查询和简单确认。每天由本机 MLX 分批复盘。"},
				{"daily-cli", "每日 · CLI", "每天将筛选后的新增用户原句分批交给所选 CLI，可能发送至模型服务并产生费用。"},
				{"cli", "每轮 · CLI", "每轮完成后异步筛选用户消息，将候选句交给所选 CLI，可能发送至模型服务并产生费用。"},
				{"local", "每轮 · 本地模型", "每轮完成后用本机 MLX 模型异步筛选用户消息，离线运行。"},
			} {
				opt := pickOption{label: mode.title, value: mode.id, checked: current == mode.id, disabled: strings.HasSuffix(mode.id, "local") && !m.snap.LocalModel}
				if opt.disabled {
					opt.note = "未安装 MLX"
				}
				if opt.checked {
					label, hint = mode.title, mode.detail
				}
				opts = append(opts, opt)
			}
			preferenceRow(c, "对话记忆提取", hint, func() {
				a.pickChip(c, "memory-mode", label, "选择提取时间和方式", pickSpec{large: true, min: 204, max: 316, sections: []pickSection{{options: opts}}}, func(v string) {
					p.Mode, p.ReviewDaily = strings.CutPrefix(v, "daily-")
					if p.ReviewDaily {
						p.Daily = true
					}
				})
			})
			if p.Mode == "cli" {
				ui.Divider(c)
				a.memoryAgent(c, "提取 CLI", "只分析过滤后的用户原句，禁用工具。", &p.Engine, &p.Model, false)
			}
		})
		preferenceGroup(c, "定时整理", func() {
			if p.ReviewDaily {
				preferenceRow(c, "每日复盘与整理", "每天最多 4 批，每批最多 16 句。剩余内容顺延。切换对话记忆提取方式可停用复盘。", func() {})
			} else {
				preferenceToggle(c, "每天整理", "将重复或 90 天未更新的自动记忆移入休眠，再生成核心记忆。错过后补跑。", &p.Daily)
			}
			if p.Daily {
				ui.Divider(c)
				preferenceRow(c, "本机时间", "24 小时制，格式为 HH:MM", func() { ui.TextInput(c, &p.At).Label("每日整理时间").Width(90).Padding(8, 10) })
				ui.Divider(c)
				a.memoryAgent(c, "整理方式", "本地规则按更新时间筛选。可选 CLI 对活跃自动记忆做语义去重和筛选，可能产生费用。", &p.TidyEngine, &p.TidyModel, true)
			}
		})
	}
}

func (a *App) memoryFooter(c *ui.Context, m *memoryPage) {
	if m.busy || m.snap.Book.Project == "" {
		return
	}
	t := c.Theme()
	p := &m.policy
	b := m.snap.Book
	changed := m.follow != b.Follow || m.enabled != b.Enabled || *p != m.snap.Settings
	needsAgent := m.enabled && p.Mode == "cli" && p.Engine == ""
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		if ui.PrimaryButton(c, "保存设置").Disabled(needsAgent || !changed).Clicked() {
			if m.follow {
				a.memoryRequest(memory.Action{Kind: "follow"})
			} else {
				a.memoryRequest(memory.Action{Kind: "configure", Enabled: m.enabled, Policy: *p})
			}
		}
		if ui.Button(c, "立即整理").Disabled(!b.Enabled || changed).Clicked() {
			a.memoryRequest(memory.Action{Kind: "tidy"})
		}
		ui.Text(c, "").Grow(1)
		if ui.Button(c, fmt.Sprintf("管理记忆 · %d", len(b.Notes))).Clicked() {
			a.settings.tab = 8
		}
	})
	if needsAgent {
		ui.Text(c, "请选择用于提取的 CLI").TextColor(t.Warning).FontSize(12)
	} else if changed {
		ui.Text(c, "有未保存的设置").TextColor(t.TextMuted).FontSize(12)
	} else if b.Enabled {
		status := fmt.Sprintf("核心 %d 条  ·  最近整理 %s  ·  上次转入休眠 %d 条", len(b.CoreNotes()), memoryTime(b.LastTidy), b.LastRetired)
		if !b.AutoSince.IsZero() {
			status += fmt.Sprintf("  ·  待提取 %d", m.snap.Pending)
			if p.ReviewDaily && b.ReviewDate == time.Now().Format(time.DateOnly) {
				status += fmt.Sprintf("  ·  今日复盘 %d 轮", b.ReviewedTurns)
			}
		}
		ui.Text(c, status).Tooltip(m.snap.Index).TextColor(t.TextMuted).FontSize(12).FillWidth()
		if b.Failure != "" {
			ui.Text(c, b.Failure+"  ·  重试时间 "+memoryTime(b.RetryAt)).FontSize(12).TextColor(t.Warning).FillWidth()
		}
	}
}

func memoryTime(t time.Time) string {
	if t.IsZero() {
		return "暂无"
	}
	return t.Local().Format("01-02 15:04")
}

func (a *App) memoryAgent(c *ui.Context, title, hint string, id, model *string, tidy bool) {
	var opts []pickOption
	label := "选择 CLI"
	if tidy {
		opts = append(opts, pickOption{label: "本地规则", checked: *id == ""})
		label = "本地规则"
	}
	if *id != "" {
		label = *id
	}
	var current source.EngineInfo
	for _, machine := range a.settings.machines {
		if !machine.Local {
			continue
		}
		for _, info := range a.settings.agents[machine.Name] {
			d, err := engine.Lookup(info.ID)
			if err != nil || !d.Capabilities().NoTools {
				continue
			}
			opt := pickOption{label: info.Name, value: info.ID, engine: info.ID, checked: *id == info.ID, disabled: !info.Installed}
			if opt.disabled {
				opt.note = "未安装"
			}
			if opt.checked {
				current, label = info, info.Name
			}
			opts = append(opts, opt)
		}
	}
	preferenceRow(c, title, hint, func() {
		a.pickChip(c, "memory-"+title, label, title, pickSpec{large: true, min: 180, max: 300, sections: []pickSection{{options: opts}}}, func(v string) {
			if v != *id {
				*id, *model = v, ""
			}
		})
	})
	if current.ID != "" {
		ui.Divider(c)
		preferenceRow(c, "模型", "使用所选 CLI 的登录状态和模型目录。", func() { a.startModelChip(c, "memory-model-"+title, current, model, true) })
	}
}

func (a *App) memoryList(c *ui.Context, m *memoryPage) {
	t := c.Theme()

	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {

		ui.TextInput(c, &m.query).Label("搜索记忆").Placeholder("搜索名称或内容").Grow(1).MinWidth(0).Padding(8, 10)
		if ui.PrimaryButton(c, "添加记忆").Disabled(m.edit != nil).Clicked() {
			m.edit = &memory.Note{}
			m.confirm = ""
		}
	})
	global := m.snap.Book.Project == memory.GlobalScope
	notes := m.snap.Book.Notes
	core := map[string]bool{}
	for _, n := range m.snap.Book.CoreNotes() {
		core[n.Key] = true
	}
	if global {
		ui.Text(c, "启用「包含全局记忆」的工作空间可读取这里的内容。").TextColor(t.TextMuted).FontSize(12).FillWidth()
	}
	if n := m.edit; n != nil {
		title := "添加记忆"
		if !n.Updated.IsZero() {
			title = "编辑记忆 · " + n.Key
		}
		preferenceGroup(c, title, func() {
			ui.Column(c).FillWidth().Padding(12, 0).Gap(10).Children(func() {
				if n.Updated.IsZero() {
					ui.TextInput(c, &n.Key).Label("记忆名称").Placeholder("唯一名称，如 代码规范（不含空格）").FillWidth().Padding(8, 10)
				}
				ui.TextInput(c, &n.Text).Label("记忆内容").Placeholder("输入一条简短的偏好、项目约定或经验").FillWidth().Padding(8, 10)
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Switch(c, &n.Pinned).Label("置顶记忆")
					ui.Text(c, "置顶 · 最多 3 条").FontSize(12).TextColor(t.TextMuted).Grow(1)
					if ui.Button(c, "取消").Clicked() {
						m.edit = nil
					}
					if ui.PrimaryButton(c, "保存记忆").Disabled(strings.TrimSpace(n.Text) == "" || strings.TrimSpace(n.Key) == "").Clicked() {
						a.memoryRequest(memory.Action{Kind: "save", Note: *n, Global: global})
					}
				})
			})
		})
	}
	ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
		a.lightTabs(c, &m.filter, "全部", "核心", "置顶", "自动", "手动", "休眠")
		ui.Text(c, "").Grow(1)
		ui.Text(c, fmt.Sprintf("共 %d 条", len(notes))).FontSize(12).TextColor(t.TextMuted)
	})
	query := strings.ToLower(strings.TrimSpace(m.query))
	count := 0
	for _, n := range notes {
		if !strings.Contains(strings.ToLower(n.Key+" "+n.Text), query) {
			continue
		}
		if ![]bool{true, core[n.Key], n.Pinned, n.SourceTurn != "", n.SourceTurn == "", n.Dormant}[m.filter] {
			continue
		}
		count++
		a.memoryCard(c, m, n, global, core[n.Key])
	}
	if count == 0 {
		msg := "没有符合条件的记忆"
		if len(notes) == 0 {
			msg = "还没有记忆，可以先添加一条常用偏好。"
		}
		ui.Text(c, msg).FillWidth().Padding(28, 0).TextAlign(ui.Center).FontSize(13).TextColor(t.TextMuted)
	}
}

func (a *App) memoryCard(c *ui.Context, m *memoryPage, n memory.Note, global, core bool) {
	t := c.Theme()
	c.Key(n.Key)
	ui.Column(c).FillWidth().Border(1, t.Border).Radius(12).Padding(14, 16).Gap(9).Children(func() {
		kind := "手动"
		if n.SourceTurn != "" {
			kind = "自动"
		}
		if core {
			kind += " · 核心"
		}
		if n.Pinned {
			kind += " · 已置顶"
		} else if n.Dormant {
			kind += " · 休眠"
		}
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Text(c, n.Key).FontSize(13).FontWeight(600).Grow(1).MinWidth(0).SingleLine().Tooltip(n.Key)
			ui.Text(c, kind+"  ·  "+memoryTime(n.Updated)).FontSize(12).TextColor(t.TextMuted)
		})
		ui.Text(c, n.Text).FontSize(14).FillWidth()
		ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			if n.SourceSession != "" {
				key := ""
				for _, row := range a.sessions {
					if !row.Remote && row.ManagedID == n.SourceSession {
						key = row.Key
						break
					}
				}
				if ui.Button(c, "来源对话").Disabled(key == "").Tooltip(n.SourceSession + " / " + n.SourceTurn).Clicked() {
					a.settings = nil
					a.openSession(key)
				}
			}
			ui.Text(c, "").Grow(1)
			if m.confirm == n.Key {
				ui.Text(c, "删除这条记忆？").TextColor(t.Danger).FontSize(12)
				if ui.Button(c, "取消").Clicked() {
					m.confirm = ""
				}
				if ui.Button(c, "确认删除").Clicked() {
					a.memoryRequest(memory.Action{Kind: "forget", Note: n, Global: global})
				}
				return
			}
			pin := "置顶"
			if n.Pinned {
				pin = "取消置顶"
			}
			if ui.Button(c, pin).Disabled(m.edit != nil).Clicked() {
				a.memoryRequest(memory.Action{Kind: "pin", Note: n, Global: global})
			}
			if ui.Button(c, "编辑").Disabled(m.edit != nil).Clicked() {
				m.edit = &n
				m.confirm = ""
			}
			if ui.Button(c, "删除").Disabled(m.edit != nil).Clicked() {
				m.confirm = n.Key
			}
		})
	})
}
