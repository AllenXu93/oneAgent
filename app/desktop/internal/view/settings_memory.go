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
	scope, filter    int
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
	project := ""
	for _, row := range a.sessions {
		if !row.Remote && row.Key == a.selected && filepath.IsAbs(row.CWD) {
			project = row.CWD
			break
		}
	}
	a.memoryRequest(memory.Action{Kind: "read", Project: project})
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
			if action.Kind == "read" || action.Kind == "configure" {
				m.enabled, m.policy = result.Book.Enabled, result.Settings
			}
			m.snap = result
			m.confirm, m.edit = "", nil
			m.message = map[string]string{"configure": "设置已保存，新轮次将使用这些设置", "save": "记忆已保存", "forget": "已删除", "tidy": "整理完成", "pin": "已更新置顶状态"}[action.Kind]
		})
	})
}

func (a *App) memoryProject(c *ui.Context, m *memoryPage) {
	project := m.snap.Book.Project
	seen := map[string]bool{}
	var opts []pickOption
	add := func(path string) {
		if filepath.IsAbs(path) && !seen[path] {
			seen[path] = true
			opts = append(opts, pickOption{value: path, label: filepath.Base(path), note: path, tip: path, checked: path == project})
		}
	}
	add(project)
	for _, p := range m.snap.Projects {
		add(p)
	}
	for _, w := range a.settings.workspaces {
		add(w.Path)
	}
	for _, row := range a.sessions {
		if !row.Remote {
			add(row.CWD)
		}
	}
	selectPath := func(path string) { a.memoryRequest(memory.Action{Kind: "read", Project: path}) }
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		label := "选择项目"
		if project != "" {
			label = filepath.Base(project)
		}
		a.pickChip(c, "memory-project", label, "切换本机项目", pickSpec{large: true, search: true, placeholder: "搜索项目或目录", min: 240, max: 490, triggerMax: 180, sections: []pickSection{{options: opts}}}, selectPath)
		ui.Text(c, project).FontSize(12).TextColor(c.Theme().TextMuted).Grow(1).MinWidth(0).SingleLine().Tooltip(project)
		if ui.Button(c, "其他目录").Disabled(m.busy).Clicked() {
			go func() {
				paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.win, Title: "选择本机项目", Directory: true})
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
	} else if m.message != "" && (a.settings.tab == 8 || (m.enabled == m.snap.Book.Enabled && m.policy == m.snap.Settings)) {
		ui.Text(c, m.message).FontSize(13).TextColor(t.Success)
	}
	if m.snap.Book.Project == "" {
		ui.Text(c, "选择一个本机目录开始使用记忆。同一 Git 仓库的工作树共享项目记忆。").TextColor(t.TextMuted).FillWidth()
		return
	}
	if a.settings.tab == 8 {
		a.memoryList(c, m)
		return
	}
	p := &m.policy
	preferenceGroup(c, "项目记忆", func() {
		preferenceToggle(c, "启用记忆", "同一 Git 仓库的工作树共享记忆。关闭后保留已存内容。", &m.enabled)
		if !m.enabled {
			return
		}
		ui.Divider(c)
		preferenceToggle(c, "自动召回", "每轮开始时，向当前 Agent 提供置顶和相关记忆。", &p.Recall)
		ui.Divider(c)
		preferenceToggle(c, "包含全局记忆", "允许召回你在本机全局记忆库中添加的内容。", &p.Global)
	})
	if m.enabled {
		preferenceGroup(c, "记忆写入", func() {
			ui.Column(c).FillWidth().Padding(12, 0).Gap(4).Children(func() {
				ui.Checkbox(c, &p.InjectSkill, "向 Agent 注入记忆 Skill")
				ui.Text(c, "当前 Agent 可通过 Shell 按需检索和更新项目记忆，无需额外调用模型。").FontSize(12).TextColor(t.TextMuted).FillWidth()
			})
			ui.Divider(c)
			var opts []pickOption
			var label, hint string
			for _, mode := range []struct{ id, title, detail string }{
				{"manual", "关闭", "不运行后台提取任务，仍可使用已勾选的 Skill 或手动保存。"},
				{"cli", "独立 CLI", "每轮完成后异步筛选用户消息，将候选句交给所选 CLI，可能发送至模型服务并产生费用。"},
				{"local", "本地模型", "每轮完成后用本机 MLX 模型异步筛选用户消息，离线运行。"},
			} {
				opt := pickOption{label: mode.title, value: mode.id, checked: p.Mode == mode.id, disabled: mode.id == "local" && !m.snap.LocalModel}
				if opt.disabled {
					opt.note = "未安装 MLX"
				}
				if opt.checked {
					label, hint = mode.title, mode.detail
				}
				opts = append(opts, opt)
			}
			preferenceRow(c, "轮后自动提取", hint, func() {
				a.pickChip(c, "memory-mode", label, "选择轮后提取方式", pickSpec{large: true, min: 204, max: 316, sections: []pickSection{{options: opts}}}, func(v string) { p.Mode = v })
			})
			if p.Mode == "cli" {
				ui.Divider(c)
				a.memoryAgent(c, "提取 CLI", "只分析过滤后的用户原句，禁用工具。", &p.Engine, &p.Model, false)
			}
		})
		preferenceGroup(c, "定时整理", func() {
			preferenceToggle(c, "每天整理", "将重复或超过 90 天的自动记忆设为休眠。错过时间后本机服务会补跑。", &p.Daily)
			if p.Daily {
				ui.Divider(c)
				preferenceRow(c, "本机时间", "24 小时制，格式为 HH:MM", func() { ui.TextInput(c, &p.At).Label("每日整理时间").Width(90).Padding(8, 10) })
				ui.Divider(c)
				a.memoryAgent(c, "整理方式", "选择 CLI 会把未置顶的活跃自动记忆交给模型判断重复，可能产生费用。", &p.TidyEngine, &p.TidyModel, true)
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
	changed := m.enabled != b.Enabled || *p != m.snap.Settings
	needsAgent := m.enabled && p.Mode == "cli" && p.Engine == ""
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		if ui.PrimaryButton(c, "保存设置").Disabled(needsAgent || (!changed && b.Policy != nil)).Clicked() {
			a.memoryRequest(memory.Action{Kind: "configure", Enabled: m.enabled, Policy: *p})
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
		status := fmt.Sprintf("待处理 %d  ·  最近提取 %s  ·  最近整理 %s", m.snap.Pending, memoryTime(b.LastProcessed), memoryTime(b.LastTidy))
		ui.Text(c, status).TextColor(t.TextMuted).FontSize(12).FillWidth()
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
	old := m.scope
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		a.lightTabs(c, &m.scope, "项目", "全局")
		ui.TextInput(c, &m.query).Label("搜索记忆").Placeholder("搜索名称或内容").Grow(1).MinWidth(0).Padding(8, 10)
		if ui.PrimaryButton(c, "添加记忆").Disabled(m.edit != nil).Clicked() {
			m.edit = &memory.Note{}
			m.confirm = ""
		}
	})
	if old != m.scope {
		m.edit = nil
		m.confirm = ""
		m.filter = 0
		m.query = ""
		m.message = ""
		m.failure = ""
	}
	global := m.scope == 1
	notes := m.snap.Book.Notes
	if global {
		notes = m.snap.Global
		ui.Text(c, "仅开启「包含全局记忆」的项目可召回这里的内容。编辑会影响所有这些项目。").TextColor(t.TextMuted).FontSize(12).FillWidth()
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
		a.lightTabs(c, &m.filter, "全部", "置顶", "自动", "手动", "休眠")
		ui.Text(c, "").Grow(1)
		ui.Text(c, fmt.Sprintf("共 %d 条", len(notes))).FontSize(12).TextColor(t.TextMuted)
	})
	query := strings.ToLower(strings.TrimSpace(m.query))
	count := 0
	for _, n := range notes {
		if !strings.Contains(strings.ToLower(n.Key+" "+n.Text), query) {
			continue
		}
		if ![]bool{true, n.Pinned, n.SourceTurn != "", n.SourceTurn == "", n.Dormant}[m.filter] {
			continue
		}
		count++
		a.memoryCard(c, m, n, global)
	}
	if count == 0 {
		msg := "没有符合条件的记忆"
		if len(notes) == 0 {
			msg = "还没有记忆，可以先添加一条常用偏好。"
		}
		ui.Text(c, msg).FillWidth().Padding(28, 0).TextAlign(ui.Center).FontSize(13).TextColor(t.TextMuted)
	}
}

func (a *App) memoryCard(c *ui.Context, m *memoryPage, n memory.Note, global bool) {
	t := c.Theme()
	c.Key(n.Key)
	ui.Column(c).FillWidth().Border(1, t.Border).Radius(12).Padding(14, 16).Gap(9).Children(func() {
		kind := "手动"
		if n.SourceTurn != "" {
			kind = "自动"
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
