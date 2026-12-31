package view

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/memory"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type memoryPage struct {
	snap               memory.Snapshot
	enabled, busy      bool
	policy             memory.Policy
	message, failure   string
	selected           []string
	loaded             bool
	filter             int
	query, confirm     string
	edit               *memory.Note
	noteType, lifetime int
	deadline           string
	overlay            bool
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
			if m.snap.Book.Project != result.Book.Project {
				m.filter = 0
				m.query = ""
			}
			if !m.loaded || action.Kind == "rules" || action.Kind == "configure" {
				m.enabled, m.policy = result.DefaultEnabled, result.Defaults
				m.selected = slices.Clone(result.Selected)
				m.loaded = true
			}
			m.snap = result
			m.confirm, m.edit = "", nil
			m.message = map[string]string{"rules": "统一设置已保存", "configure": "设置已保存，新会话将使用这些设置", "save": "记忆已保存", "convert": "有效期已更新", "forget": "已删除", "tidy": "整理完成", "pin": "已更新置顶状态"}[action.Kind]
		})
	})
}

func (a *App) memoryProject(c *ui.Context, m *memoryPage) {
	project := m.snap.Book.Project
	label, detail := "全局记忆库", "与已开启的工作空间共享手动记忆"
	opts := []pickOption{{value: memory.GlobalScope, label: label, note: "共享偏好", checked: project == memory.GlobalScope}}
	for _, w := range m.snap.Spaces {
		state := memoryStatus(w.Enabled)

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
	if a.settings.tab == 8 {
		a.memoryProject(c, m)
	}
	t := c.Theme()
	if m.busy {
		ui.Spinner(c).Size(18, 18).Label("正在处理记忆")
		return
	}
	if m.failure != "" {
		ui.Text(c, m.failure).FontSize(13).TextColor(t.Danger).FillWidth()
	} else if m.message != "" && (a.settings.tab == 8 || !m.changed()) {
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
	preferenceGroup(c, "使用范围", func() {
		preferenceToggle(c, "全局启用记忆", "开启后适用于所有本机工作空间。各空间独立存储，共用下方规则。", &m.enabled)
		if !m.enabled {
			ui.Divider(c)
			var opts []pickOption
			var names []string
			add := func(id, name, path string) {
				checked := slices.Contains(m.selected, id)
				if checked {
					names = append(names, name)
				}
				opts = append(opts, pickOption{label: name, value: id, note: path, tip: path, checked: checked})
			}
			for _, w := range m.snap.Spaces {
				add(w.Key, w.Name, w.Path)
			}
			for _, path := range m.snap.Projects {
				add(path, filepath.Base(path), path)
			}
			hint := "未选择工作空间，记忆已关闭。"
			if len(names) > 0 {
				hint = "已启用 · " + strings.Join(names, "、")
			}
			preferenceRow(c, "指定工作空间", hint, func() {
				a.pickChip(c, "memory-spaces", fmt.Sprintf("选择工作空间 · %d", len(names)), "勾选要启用的工作空间", pickSpec{multi: true, large: true, search: true, placeholder: "搜索工作空间", min: 300, max: 490, sections: []pickSection{{options: opts}}}, func(key string) {
					if i := slices.Index(m.selected, key); i >= 0 {
						m.selected = slices.Delete(m.selected, i, i+1)
					} else {
						m.selected = append(m.selected, key)
						slices.Sort(m.selected)
					}
				})
			})
		}
	})
	if !m.enabled && len(m.selected) == 0 {
		return
	}
	preferenceGroup(c, "会话记忆", func() {
		preferenceToggle(c, "启动时注入核心记忆", "每个库最多 6 条，置顶优先。续聊时不自动检索。", &p.Recall)
		ui.Divider(c)
		preferenceToggle(c, "向 Agent 注入记忆 Skill", "新会话启动时注入一次，续聊由 Agent 按需检索和更新。", &p.InjectSkill)
		ui.Divider(c)
		preferenceToggle(c, "读取全局记忆库", "共享手动添加的通用偏好，同名条目优先采用工作空间版本。", &p.Global)
	})
	preferenceGroup(c, "空闲复盘", func() {
		on := p.IdleMinutes > 0
		preferenceToggle(c, "由原 Agent 分叉复盘", "原会话空闲后 fork，结合上下文提取解决办法和验证依据。禁用工具，可能产生模型费用。", &on)
		if on && p.IdleMinutes == 0 {
			p.IdleMinutes = 120
			p.ArchiveFork = true
		}
		if !on {
			p.IdleMinutes = 0
			return
		}
		ui.Divider(c)
		preferenceRow(c, "空闲时间", "收到新消息后重新计时。", func() {
			var opts []pickOption
			format := func(n int) string {
				if n%60 == 0 {
					return fmt.Sprintf("%d 小时", n/60)
				}
				return fmt.Sprintf("%d 分钟", n)
			}
			for _, n := range []int{15, 30, 60, 120, 240, 480, 720, 1440} {
				opts = append(opts, pickOption{value: strconv.Itoa(n), label: format(n), checked: p.IdleMinutes == n})
			}
			a.pickChip(c, "idle-memory", format(p.IdleMinutes), "调整空闲时间", pickSpec{large: true, min: 160, max: 220, sections: []pickSection{{options: opts}}}, func(v string) { p.IdleMinutes, _ = strconv.Atoi(v) })
		})
		ui.Divider(c)
		preferenceToggle(c, "自动归档复盘分支", "保留原对话。Codex 分支同步归档，其他引擎仅在 oneAgent 归档。", &p.ArchiveFork)
	})
	preferenceGroup(c, "每日复盘", func() {
		preferenceToggle(c, "每天定时整理", "按本机时间处理新增内容，去重并更新核心记忆。错过后自动补跑。", &p.Daily)
		if !p.Daily && p.ReviewDaily {
			p.ReviewDaily = false
			p.Mode = "manual"
		}
		if p.Daily {
			ui.Divider(c)
			preferenceRow(c, "本机时间", "24 小时制，格式为 HH:MM", func() { ui.TextInput(c, &p.At).Label("每日整理时间").Width(90).Padding(8, 10) })
		}
		ui.Divider(c)
		current := p.Mode
		if p.ReviewDaily {
			current = "daily-" + current
		}
		var opts []pickOption
		var label, hint string
		for _, mode := range []struct{ id, title, detail string }{
			{"manual", "关闭", "只整理已经保存的记忆。"},
			{"daily-local", "每日 · 本地模型", "每天由本机 MLX 从新增对话中提取记忆。每天最多 4 批，每批最多 16 条。"},
			{"daily-cli", "每日 · CLI", "每天将筛选后的新增内容交给所选 CLI，可能发送至模型服务并产生费用。"},
			{"cli", "每轮 · CLI", "每轮后将用户候选句交给所选 CLI，可能产生费用。"},
			{"local", "每轮 · 本地模型", "每轮后在本机筛选用户原句。"},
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
			a.pickChip(c, "memory-mode", label, "选择提取时间和方式", pickSpec{large: true, min: 210, max: 316, sections: []pickSection{{options: opts}}}, func(v string) {
				p.Mode, p.ReviewDaily = strings.CutPrefix(v, "daily-")
				p.ReviewReplies = p.ReviewDaily && p.Mode == "local"
				if p.ReviewDaily {
					p.Daily = true
				}
			})
		})
		if p.ReviewDaily {
			ui.Divider(c)
			preferenceToggle(c, "结合 Agent 最终回复", "同时提交筛选后的用户问题和含验证结果的回复片段。选择 CLI 后内容可能离开本机。", &p.ReviewReplies)
		}
		if p.Mode == "cli" {
			ui.Divider(c)
			a.memoryAgent(c, "提取 CLI", "禁用工具，只返回选中的条目编号。", &p.Engine, &p.Model, false)
		}
		if p.Daily {
			ui.Divider(c)
			a.memoryAgent(c, "记忆整理方式", "本地规则按更新时间筛选。可选 CLI 对活跃自动记忆做语义去重和筛选，可能产生费用。", &p.TidyEngine, &p.TidyModel, true)
		}
	})
}

func (m *memoryPage) changed() bool {
	return m.enabled != m.snap.DefaultEnabled || m.policy != m.snap.Defaults || !slices.Equal(m.selected, m.snap.Selected)
}

func (a *App) memoryFooter(c *ui.Context, m *memoryPage) {
	if m.busy || !m.loaded {
		return
	}
	changed := m.changed()
	needsAgent := (m.enabled || len(m.selected) > 0) && m.policy.Mode == "cli" && m.policy.Engine == ""
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		if ui.PrimaryButton(c, "保存设置").Disabled(needsAgent || !changed).Clicked() {
			a.memoryRequest(memory.Action{Kind: "rules", Project: memory.GlobalScope, Selected: slices.Clone(m.selected), Enabled: m.enabled, Policy: m.policy})
		}
		hint := "所有已启用的工作空间共用这套规则"
		if changed {
			hint = "有未保存的设置"
		}
		if needsAgent {
			hint = "请选择用于提取的 CLI"
		}
		ui.Text(c, hint).TextColor(c.Theme().TextMuted).FontSize(12).Grow(1)
		if ui.Button(c, "管理记忆").Clicked() {
			a.settings.tab = 8
			if len(m.snap.Selected) == 1 && !m.snap.DefaultEnabled {
				a.memoryRequest(memory.Action{Kind: "read", Project: m.snap.Selected[0]})
			}
		}
	})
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
	b := m.snap.Book
	if b.Enabled {
		status := fmt.Sprintf("核心 %d 条 · 最近整理 %s · 待提取 %d · 待分叉 %d", len(b.CoreNotes()), memoryTime(b.LastTidy), m.snap.Pending, len(b.PendingForks))
		if !b.LastFork.IsZero() {
			status += fmt.Sprintf(" · 最近分叉 %s · 缓存读取 %d tokens", memoryTime(b.LastFork), b.CacheRead)
		}
		ui.Text(c, status).FontSize(12).TextColor(t.TextMuted).FillWidth().Tooltip(m.snap.Index)
		if b.ForkFailure != "" {
			ui.Text(c, b.ForkFailure).FontSize(12).TextColor(t.Warning).FillWidth()
		}
		if b.Failure != "" {
			ui.Text(c, b.Failure+" · 重试 "+memoryTime(b.RetryAt)).FontSize(12).TextColor(t.Warning).FillWidth()
		}
	}
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		if ui.Button(c, "立即整理").Disabled(!b.Enabled || m.edit != nil).Clicked() {
			a.memoryRequest(memory.Action{Kind: "tidy"})
		}
		ui.TextInput(c, &m.query).Label("搜索记忆").Placeholder("搜索名称或内容").Grow(1).MinWidth(0).Padding(8, 10)
		if ui.PrimaryButton(c, "添加记忆").Disabled(m.edit != nil).Clicked() {
			m.beginEdit(memory.Note{}, false)
		}
	})
	global := m.snap.Book.Project == memory.GlobalScope
	notes := b.AllNotes()
	now := time.Now()
	core := map[string]bool{}
	for _, n := range m.snap.Book.CoreNotes() {
		core[memoryCardID(n)] = true
	}
	if global {
		ui.Text(c, "启用「读取全局记忆库」的工作空间可读取这里的内容。").TextColor(t.TextMuted).FontSize(12).FillWidth()
	}
	if n := m.edit; n != nil {
		title := "添加记忆"
		if m.overlay {
			title = "临时覆盖 · " + n.Key
		} else if !n.Updated.IsZero() {
			title = "编辑记忆 · " + n.Key
		}
		preferenceGroup(c, title, func() {
			ui.Column(c).FillWidth().Padding(12, 0).Gap(10).Children(func() {
				if n.Updated.IsZero() && !m.overlay {
					ui.TextInput(c, &n.Key).Label("记忆名称").Placeholder("唯一名称，如 代码规范（不含空格）").FillWidth().Padding(8, 10)
				}
				ui.TextInput(c, &n.Text).Label("记忆内容").Placeholder("输入一条简短的偏好、项目约定或经验").FillWidth().Padding(8, 10)
				action, err := a.memoryValidity(c, m, global)
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Switch(c, &n.Pinned).Label("置顶记忆")
					ui.Text(c, "置顶 · 最多 3 条").FontSize(12).TextColor(t.TextMuted).Grow(1)
					if ui.Button(c, "取消").Clicked() {
						m.edit = nil
					}
					if ui.PrimaryButton(c, "保存记忆").Disabled(err != nil || strings.TrimSpace(n.Text) == "" || strings.TrimSpace(n.Key) == "").Clicked() {
						a.memoryRequest(action)
					}
				})
			})
		})
	}
	ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
		a.lightTabs(c, &m.filter, "全部", "核心", "事实", "偏好", "临时", "已过期", "置顶", "自动", "手动", "休眠")
		ui.Text(c, "").Grow(1)
		ui.Text(c, fmt.Sprintf("共 %d 条", len(notes))).FontSize(12).TextColor(t.TextMuted)
	})
	query := strings.ToLower(strings.TrimSpace(m.query))
	count := 0
	for _, n := range notes {
		if !strings.Contains(strings.ToLower(n.Key+" "+n.Text), query) {
			continue
		}
		if ![]bool{true, core[memoryCardID(n)], n.Type() == memory.Fact, n.Type() == memory.Preference, n.Temporary() && !n.Expired(now), n.Expired(now), n.Pinned, n.SourceTurn != "", n.SourceTurn == "", n.Dormant}[m.filter] {
			continue
		}
		count++
		a.memoryCard(c, m, n, global, core[memoryCardID(n)])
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
	id := memoryCardID(n)
	c.Key(id)
	now := time.Now()
	active := slices.ContainsFunc(m.snap.Book.Temporary, func(other memory.Note) bool { return other.Key == n.Key && !other.Expired(now) })
	base := slices.ContainsFunc(m.snap.Book.Notes, func(other memory.Note) bool { return other.Key == n.Key && !other.Dormant })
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
		label := "事实"
		if n.Type() == memory.Preference {
			label = "偏好"
		}
		color := t.TextMuted
		switch {
		case n.Expired(now):
			label += " · 已过期 · " + n.ExpiresAt.Local().Format("2006-01-02 15:04")
		case n.Temporary():
			label += " · 临时 · 至 " + n.ExpiresAt.Local().Format("2006-01-02 15:04")
			if base {
				label += " · 到期恢复原值"
			}
			color = t.Warning
		case n.SourceTurn != "" && !n.Pinned:
			label += " · 自动整理"
		default:
			label += " · 永久"
		}
		if !n.Temporary() && active {
			label += " · 临时覆盖中"
		}
		ui.Text(c, label).FontSize(12).TextColor(color).FillWidth()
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
			if m.confirm == id {
				ui.Text(c, "删除这条记忆？").TextColor(t.Danger).FontSize(12)
				if ui.Button(c, "取消").Clicked() {
					m.confirm = ""
				}
				if ui.Button(c, "确认删除").Clicked() {
					a.memoryRequest(memory.Action{Kind: "forget", Note: n, Global: global})
				}
				return
			}
			if !n.Temporary() && !active && !n.Dormant && ui.Button(c, "临时覆盖").Disabled(m.edit != nil).Clicked() {
				m.beginEdit(n, true)
			}
			pin := "置顶"
			if n.Pinned {
				pin = "取消置顶"
			}
			if ui.Button(c, pin).Disabled(m.edit != nil).Clicked() {
				a.memoryRequest(memory.Action{Kind: "pin", Note: n, Global: global})
			}
			if ui.Button(c, "编辑").Disabled(m.edit != nil).Clicked() {
				m.beginEdit(n, false)
			}
			if ui.Button(c, "删除").Disabled(m.edit != nil).Clicked() {
				m.confirm = id
			}
		})
	})
}

func memoryCardID(n memory.Note) string {
	if n.Temporary() {
		return "temporary/" + n.Key
	}
	return "base/" + n.Key
}

func (m *memoryPage) beginEdit(n memory.Note, overlay bool) {
	m.confirm, m.overlay = "", overlay
	m.noteType, m.lifetime = 0, 0
	m.deadline = time.Now().Add(2 * time.Hour).Format("2006-01-02 15:04")
	if n.Type() == memory.Preference {
		m.noteType = 1
	}
	if overlay {
		// Renew an expired override in place without replacing the baseline.
		n = memory.Note{Key: n.Key, Kind: n.Type()}
		for _, old := range m.snap.Book.Temporary {
			if old.Key == n.Key {
				n.Updated = old.Updated
				n.ExpiresAt = old.ExpiresAt
			}
		}
		m.lifetime = 1
	} else if n.Temporary() {
		m.deadline = n.ExpiresAt.Local().Format("2006-01-02 15:04")
		m.lifetime = 3
	}
	m.edit = &n
}

func (m *memoryPage) saveAction(global bool, now time.Time) (memory.Action, error) {
	n := *m.edit
	n.Kind = []string{memory.Fact, memory.Preference}[m.noteType]
	value := []string{"", "today", "week", strings.TrimSpace(m.deadline)}[m.lifetime]
	if m.lifetime == 3 && value == "" {
		return memory.Action{}, fmt.Errorf("请填写截止时间")
	}
	until, err := memory.Deadline(value, now)
	if err != nil {
		return memory.Action{}, err
	}
	if m.lifetime == 3 && n.Temporary() && !n.Expired(now) && n.ExpiresAt.Local().Format("2006-01-02 15:04") == value {
		until = n.ExpiresAt
	}
	n.ExpiresAt = until
	kind := "save"
	if !n.Updated.IsZero() && m.edit.Temporary() != n.Temporary() {
		kind = "convert"
	}
	return memory.Action{Kind: kind, Note: n, Global: global}, nil
}

func (a *App) memoryValidity(c *ui.Context, m *memoryPage, global bool) (memory.Action, error) {
	t := c.Theme()
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		ui.Text(c, "类型").FontSize(12).TextColor(t.TextMuted)
		a.lightTabs(c, &m.noteType, "事实", "偏好")
		ui.Text(c, "有效期").FontSize(12).TextColor(t.TextMuted)
		if m.overlay {
			a.lightTabsOf(c, &m.lifetime, []sideTab{{"今天", 1}, {"本周", 2}, {"自定义", 3}})
		} else {
			a.lightTabs(c, &m.lifetime, "永久", "今天", "本周", "自定义")
		}
	})
	if m.lifetime == 3 {
		ui.TextInput(c, &m.deadline).Label("截止时间").Placeholder("本地时间 YYYY-MM-DD HH:MM").FillWidth().Padding(8, 10)
	}
	action, err := m.saveAction(global, time.Now())
	if err != nil {
		ui.Text(c, err.Error()).FontSize(12).TextColor(t.Danger).FillWidth()
	} else if m.lifetime != 0 {
		hint := "到期后停止使用"
		if m.overlay || action.Kind != "convert" && slices.ContainsFunc(m.snap.Book.Notes, func(n memory.Note) bool { return n.Key == m.edit.Key && !n.Dormant }) {
			hint = "到期后恢复同名原值"
		}
		ui.Text(c, "截至本地时间 "+action.Note.ExpiresAt.Local().Format("2006-01-02 15:04")+" · "+hint).FontSize(12).TextColor(t.TextMuted).FillWidth()
	}
	return action, err
}
