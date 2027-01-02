package view

import (
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

// Freeze the order for this invocation. A streaming update must not move
// another session under Enter while the user is choosing.
func (a *App) startSessionSwitch() {
	if a.newChat != nil {
		a.newChat.cancelWaiting()
	}
	a.chooseSessionFor(switchHere)
}

func (a *App) sessionSwitcher(c *ui.Context) {
	if a.pickOpen != "switch-session" {
		a.stopMessageSearch()
		a.switchRows = nil
		return
	}
	open := true
	t := c.Theme()
	width, height := c.Size()
	ui.DialogBase(c, &open, func(back, panel ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, .22))
		panel.Column().Width(min(660, width-36)).Height(min(540, height-48)).Padding(16).Gap(10).Background(t.Surface).Radius(14).Children(func() {
			changed := false
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
				title := [...]string{"搜索", "在新标签页打开", "在右侧分屏打开"}[a.tabs.target]
				ui.Text(c, title).Role(ui.RoleHeading).FontSize(15).FontWeight(600)
				ui.Spacer(c)
				if a.tabs.target == switchHere {
					if a.tabsAvailable() && width >= minSessionPair {
						index := 0
						if a.tabs.searchInTab {
							index = 1
						}
						if ui.Segmented(c, &index, "右侧分屏", "新标签页").FontSize(12).Tooltip("选择搜索结果的打开方式").Changed() {
							a.tabs.searchInTab = index == 1
							changed = true
						}
					}
					changed = a.searchCheckbox(c) || changed
				}
			})
			placeholder := "搜索标题、Agent 或目录"
			if a.includeMessages {
				placeholder = "搜索标题、Agent、目录或消息内容"
			}
			input := a.pickerInput(c, placeholder)
			if changed {
				input.Focus()
			}
			a.syncMessageSearch()
			a.switchResults(c, input)
			if a.messageSearch == nil {
				ui.Text(c, "↑ ↓ 选择    Enter 打开    Esc 关闭").Padding(0, 5).FontSize(11).TextColor(t.TextMuted)
			}
		})
	})
	if !open || a.pickOpen != "switch-session" {
		a.stopMessageSearch()
		a.switchRows = nil
		a.pickOpen, a.pickQuery = "", ""
		a.invalidate()
	}
}

func (a *App) searchCheckbox(c *ui.Context) bool {
	t := c.Theme()
	const label = "同时搜索消息内容"
	control := ui.CheckboxBase(c, &a.includeMessages).Label(label).Height(26).AlignItems(ui.Center).Gap(6).Tooltip("搜索提问和回复，默认只查本机。可在侧栏指定远端机器")
	ink := t.TextMuted
	if control.Hovered() || a.includeMessages {
		ink = a.colors(c).action
	}
	control.Children(func() {
		box := ui.Row(c).Size(14, 14).Radius(4).Center().Border(1, tint(ink, .56))
		if a.includeMessages {
			box.Background(ink).Children(func() {
				ui.Icon(c, checkMark).Size(11, 11).TextColor(t.Surface)
			})
		}
		ui.Text(c, label).FontSize(12).TextColor(ink)
	})
	return control.Changed()
}

// Session matches stay above the asynchronously appended excerpts. Both
// kinds of results share one scroll position and one keyboard selection.
func (a *App) switchResults(c *ui.Context, input ui.Element) {
	query := strings.ToLower(strings.TrimSpace(a.pickQuery))
	var rows []*model.Session
	for i := range a.switchRows {
		frozen := a.switchRows[i]
		current, ok := a.listedSession(frozen.Key)
		if !ok || !sameSearchSession(frozen, current) {
			continue
		}
		s := &current
		if query != "" && !matches(*s, query) && !strings.Contains(strings.ToLower(tree.AgentLabel(*s)), query) {
			continue
		}
		rows = append(rows, s)
		if len(rows) == 30 {
			break
		}
	}
	search := a.messageSearch
	n := len(rows)
	if search != nil {
		n += len(search.hits)
	}
	if a.pickIndexQuery != a.pickQuery || a.pickIndex >= n && a.pickIndex != 0 {
		a.pickIndexQuery, a.pickIndex = a.pickQuery, 0
		a.switchList.ScrollTo(0, ui.Start)
	}
	choose := func(i int) {
		if a.pickOpen != "switch-session" || a.messageSearch != search || i < 0 || i >= n || (i >= len(rows) && i-len(rows) >= len(search.hits)) {
			return
		}
		var row model.Session
		var hit *messageHit
		if i < len(rows) {
			row = *rows[i]
		} else {
			h := search.hits[i-len(rows)]
			row = search.scope[h.key]
			hit = &h
		}
		now, ok := a.listedSession(row.Key)
		if !ok || !sameSearchSession(row, now) {
			c.Toast("该会话已不在列表中")
			return
		}
		a.pickOpen, a.pickQuery = "", ""
		a.stopMessageSearch()
		switch a.tabs.target {
		case switchHere:
			destination := switchBeside
			if a.tabs.searchInTab || a.layoutWidth < minSessionPair {
				destination = switchNewTab
			}
			if a.openTabAt(row.Key, destination, hit) {
				break
			}
			if hit != nil {
				a.openMessageHit(*hit)
			} else if row.Key != a.selected || !a.tabsAvailable() {
				a.openSession(row.Key)
			}
		default:
			a.openTab(row.Key, a.tabs.target)
		}
		a.invalidate()
	}
	input.OnTextKey(func(k ui.TextKey) bool {
		if n == 0 || k.Mods != 0 || k.Text() != a.pickIndexQuery {
			return false
		}
		switch k.Key {
		case ui.KeyDown:
			a.pickIndex = min(a.pickIndex+1, n-1)
		case ui.KeyUp:
			a.pickIndex = max(a.pickIndex-1, 0)
		case ui.KeyEnter:
			choose(a.pickIndex)
			return true
		default:
			return false
		}
		a.switchList.ScrollIntoView(a.pickIndex)
		a.invalidate()
		return true
	})
	if n == 0 {
		text := "没有匹配的会话"
		if search != nil {
			switch {
			case search.cancel != nil:
				text = "正在搜索消息…"
			case len(search.pages) > 0:
				text = "本批没有匹配的消息，可以继续搜索更早的记录"
			case search.skipped > 0:
				text = "部分消息未能读取"
			default:
				text = "没有匹配的会话或消息"
			}
		}
		ui.Column(c).Grow(1).FillWidth().Center().Children(func() { ui.Text(c, text).FontSize(13).TextColor(c.Theme().TextMuted) })
	} else {
		ui.List(c, &a.switchList, n, func(i int) {
			if i < len(rows) {
				if a.switchSessionRow(c, rows[i], a.pickIndex == i) {
					choose(i)
				}
				return
			}
			if i == len(rows) && i > 0 {
				ui.Text(c, "消息内容").FontSize(11.5).FontWeight(550).TextColor(c.Theme().TextMuted).Padding(10, 10, 5, 10)
			}
			if a.messageHitRow(c, search, search.hits[i-len(rows)], a.pickIndex == i) {
				choose(i)
			}
		}).Grow(1).MinHeight(0).FillWidth()
	}
	if search != nil {
		a.messageSearchStatus(c, search)
	}
}

func (a *App) switchSessionRow(c *ui.Context, s *model.Session, selected bool) bool {
	t := c.Theme()
	var details []string
	if s.Key == a.selected {
		details = append(details, "当前")
	}
	if s.Remote && s.Machine != "" {
		details = append(details, s.Machine)
	}
	if place := sessionPrefix(*s); place != "" && (!s.IsWorktree || s.Workspace != "") {
		details = append(details, place)
	}
	label := boardTitle(*s)
	row := ui.Row(c).FillWidth().Height(51).Gap(9).AlignItems(ui.Center).Padding(0, 10).Radius(7).Role(ui.RoleButton).Label(label)
	if selected {
		row.Background(tint(a.colors(c).action, .09))
	} else if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		engineAvatar(c, s.Engine, 18)
		ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(3).Children(func() {
			ui.Row(c).FillWidth().Gap(7).AlignItems(ui.Center).Children(func() {
				ui.Text(c, label).FontSize(13).FontWeight(550).SingleLine().Grow(1).MinWidth(0).Tooltip(a.sessionTip(s))
				a.sessionStateMark(c, s)
				searchResultTime(c, time.Time{}, *s)
			})
			if len(details) > 0 {
				ui.Text(c, strings.Join(details, " · ")).FillWidth().FontSize(11.5).TextColor(t.TextMuted).SingleLine()
			}
		})
	})
	return row.Clicked()
}

func sameSearchSession(row, now model.Session) bool {
	return row.Key == now.Key && row.Machine == now.Machine && row.NativeID == now.NativeID && row.Engine == now.Engine && row.Remote == now.Remote && row.Archived == now.Archived
}

func searchResultTime(c *ui.Context, at time.Time, s model.Session) {
	prefix := "发送于 "
	if at.IsZero() {
		at = s.Updated
		prefix = "更新于 "
	}
	if at.IsZero() {
		at = s.Started
		prefix = "开始于 "
	}
	label, tip := "—", "时间未知"
	if !at.IsZero() {
		label = clock(at)
		tip = prefix + at.Local().Format("2006-01-02 15:04:05")
	}
	ui.Text(c, label).FontSize(11).TextColor(c.Theme().TextMuted).SingleLine().Tooltip(tip)
}
