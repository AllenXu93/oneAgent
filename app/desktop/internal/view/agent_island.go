package view

import (
	"fmt"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type islandPrefs interface {
	AgentIsland() bool
	SetAgentIsland(bool) error
}

type agentIsland struct {
	enabled, saving, expanded bool
	panel                     *mygo.Window
	snapshot                  islandSnapshot
	list                      ui.ListState
	draftBlocked, closed      bool
	notch                     mygo.Rectangle
}

type islandItem struct {
	key, title, engine, state, location string
	column                              int
}
type islandSnapshot struct {
	counts [boardColumns]int
	items  []islandItem
}

// Use the live session feed even when the main view isn't painting. The
// island spans the fleet, independently of transient sidebar filters.
func islandSessions(rows []model.Session, now time.Time, expanded bool) islandSnapshot {
	var result islandSnapshot
	var groups [boardColumns][]*model.Session
	for i := range rows {
		s := &rows[i]
		col := boardColumn(*s, now)
		if col < 0 || col == boardDone && !showUnread(s) {
			continue
		}
		result.counts[col]++
		if expanded {
			groups[col] = append(groups[col], s)
		}
	}
	for col, group := range groups {
		slices.SortStableFunc(group, func(x, y *model.Session) int { return model.CompareSessionActivity(*x, *y) })
		for _, s := range group {
			title := tree.AgentLabel(*s)
			if title == "" {
				title = "未命名会话"
			}
			state := agentStateLabel(*s)
			if col == boardDone {
				state = "未读"
			}
			location := s.Workspace
			if s.Remote && s.Machine != "" {
				if location != "" {
					location = " · " + location
				}
				location = s.Machine + location
			}
			result.items = append(result.items, islandItem{key: s.Key, title: title, engine: s.Engine, state: state, location: location, column: col})
		}
	}
	return result
}

func (a *App) islandSetting(c *ui.Context) {
	prefs, ok := a.src.(islandPrefs)
	if !ok {
		return
	}
	i := &a.island
	enabled := i.enabled
	preferenceRow(c, "Agent 灵动岛", "在屏幕顶部显示任务状态，展开后可查看所有机器的会话标题。", func() {
		if ui.Switch(c, &enabled).Label("Agent 灵动岛").Disabled(i.saving).Changed() {
			i.saving = true
			a.background(func() {
				err := prefs.SetAgentIsland(enabled)
				a.onMain(func() {
					i.saving = false
					if err == nil {
						i.enabled = enabled
						a.syncIsland()
					}
					a.sidebarResult("保存灵动岛设置", err)
					a.invalidate()
				})
			})
		}
	})
}

func (a *App) attachIsland() {
	off := mygo.Screen.OnDisplaysChanged(func() { a.island.place() })
	a.win.OnClosed(func() {
		off()
		a.island.closed = true
		a.island.enabled = false
		a.island.close()
	})
	a.syncIsland()
}

func (i *agentIsland) close() {
	if w := i.panel; w != nil {
		i.panel = nil
		w.Close()
	}
	i.expanded = false
	i.snapshot = islandSnapshot{}
	i.list = ui.ListState{}
}

func islandBounds(area mygo.Rectangle, expanded bool, count int) mygo.Rectangle {
	w, h := 244, 34
	if expanded {
		w, h = 370, 52+max(1, min(6, count))*44
	}
	w, h = min(w, area.Width), min(h, area.Height-8)
	return mygo.Rectangle{X: area.X + (area.Width-w)/2, Y: area.Y + 6, Width: w, Height: h}
}

// Reserve the entire camera housing, including asymmetric safe areas. Only
// the two wings carry information; the top edge is flush with the screen.
func notchBounds(notch mygo.Rectangle, expanded bool, count int) mygo.Rectangle {
	wing := 74
	h := notch.Height
	if expanded {
		wing = max(wing, (380-notch.Width+1)/2)
		h += 50 + max(1, min(count, 6))*44
	}
	return mygo.Rectangle{X: notch.X - wing, Y: notch.Y, Width: notch.Width + wing*2, Height: h}
}

func (i *agentIsland) place() {
	if i.panel == nil {
		return
	}
	i.notch = islandNotch(i.panel)
	if i.notch.Width > 0 {
		i.panel.SetBounds(notchBounds(i.notch, i.expanded, len(i.snapshot.items)))
		return
	}
	area := mygo.Screen.PrimaryDisplay().WorkArea
	if area.Width > 0 && area.Height > 8 {
		i.panel.SetBounds(islandBounds(area, i.expanded, len(i.snapshot.items)))
	}
}

func (a *App) syncIsland() {
	i := &a.island
	if a.win == nil || i.closed {
		return
	}
	if !i.enabled {
		i.close()
		return
	}
	next := islandSessions(a.sessions, time.Now(), i.expanded)
	if i.panel != nil {
		if i.snapshot.counts == next.counts && slices.Equal(i.snapshot.items, next.items) {
			return
		}
		resize := i.expanded && len(i.snapshot.items) != len(next.items)
		i.snapshot = next
		if resize {
			i.place()
		}
		i.panel.Invalidate()
		return
	}
	i.snapshot = next
	w := mygo.NewWindow(mygo.WindowOptions{
		Title: "oneAgent · Agent 灵动岛", Panel: true, Frameless: true, Hidden: true, Transparent: true, DisableShadow: true,
		Width: 244, Height: 34, DisableMove: true, DisableResize: true, Content: ui.View(a.islandView),
	})
	i.panel = w
	w.SetContentProtection(a.display.IslandPrivacy)
	w.OnBlur(func() {
		if i.panel == w && i.expanded {
			i.expand(false)
		}
	})
	w.OnClosed(func() {
		if i.panel == w {
			i.panel = nil
			i.expanded = false
		}
	})
	i.place()
	w.ShowInactive()
}

func (i *agentIsland) expand(value bool) {
	i.expanded = value
	if value {
		i.list.ScrollTo(0, ui.Start)
	} else {
		i.snapshot.items = nil
		i.list.Key = nil
	}
	if i.panel != nil {
		i.place()
		i.panel.Invalidate()
		if value {
			i.panel.Focus()
		}
	}
}

// A panel can be drawn synchronously during a native resize. Defer the
// window operations until the current input frame has returned.
func (a *App) islandAction(key string) {
	i := &a.island
	w := i.panel
	a.onMain(func() {
		if i.panel != w {
			return
		}
		if key == "" {
			if !i.expanded {
				i.snapshot = islandSessions(a.sessions, time.Now(), true)
			}
			i.expand(!i.expanded)
			if !i.expanded && w != nil && w.IsFocused() {
				// Return the keyboard to the previously active window.
				w.Hide()
				w.ShowInactive()
			}
			return
		}
		if !slices.ContainsFunc(i.snapshot.items, func(row islandItem) bool { return row.key == key }) {
			return
		}
		i.expand(false)
		if n := a.newChat; n != nil && (n.Draft != "" || len(n.Attachments) > 0 || n.sending) {
			i.draftBlocked = true
		} else {
			a.closeBoard()
			a.pickOpen = ""
			a.openSession(key)
		}
		if a.win != nil {
			if a.win.IsMinimized() {
				a.win.Restore()
			}
			a.win.Show()
			a.win.Focus()
		}
	})
}

var islandInks = [boardColumns]ui.Color{ui.Hex("#FFC874"), ui.Hex("#7CE2D0"), ui.Hex("#A9BCFF")}
var islandLabels = [boardColumns]string{"待处理", "运行中", "未读"}

func (i *agentIsland) notchBar(c *ui.Context, label string) bool {
	counts := i.snapshot.counts
	summary := fmt.Sprintf("运行中 %d · 待处理 %d · 未读 %d", counts[boardRunning], counts[boardAttention], counts[boardDone])
	bar := ui.ButtonBase(c).FillWidth().Height(float32(i.notch.Height)).Padding(0).Gap(0).AlignItems(ui.Center).Label(label + " · " + summary).Tooltip(summary)
	metric := func(col int) {
		n := counts[col]
		ink := islandInks[col]
		if n == 0 {
			ink = ui.Hex("#84848C")
		}
		value := fmt.Sprint(n)
		if n > 99 {
			value = "99+"
		}
		ui.Row(c).AlignItems(ui.Center).Gap(3).Children(func() {
			ui.Box(c).Size(5, 5).Radius(3).Background(ink)
			ui.Text(c, value).FontSize(11.5).FontWeight(600).TextColor(ink).SingleLine()
		})
	}
	bar.Children(func() {
		ui.Row(c).Basis(0).Grow(1).Center().Gap(7).Children(func() {
			ui.Icon(c, boardMark).Size(14, 14).TextColor(ui.Hex("#FAFAFC"))
			metric(boardRunning)
		})
		ui.Box(c).Width(float32(i.notch.Width)).Shrink(0)
		ui.Row(c).Basis(0).Grow(1).Center().Gap(6).Children(func() { metric(boardAttention); metric(boardDone) })
	})
	return bar.Clicked()
}

func (a *App) islandView(c *ui.Context) {
	i := &a.island
	if c.Shortcut(0, ui.KeyEscape) {
		if i.expanded {
			a.islandAction("")
		}
	}
	white, muted := ui.Hex("#FAFAFC"), ui.Hex("#BCC1CB")
	root := ui.Column(c).Fill().Clip()
	if i.notch.Width > 0 {
		root.Radius(0, 0, 14, 14).Background(ui.Hex("#000000"))
	} else {
		root.Radius(17).Background(ui.Hex("#111216")).Border(1, ui.Hex("#323339"))
	}
	root.Children(func() {
		label := "展开灵动岛"
		arrow := chevronDownMark
		if i.expanded {
			label = "收起灵动岛"
			arrow = chevronUpMark
		}
		if i.notch.Width > 0 {
			if i.notchBar(c, label) {
				a.islandAction("")
				return
			}
			if !i.expanded {
				return
			}
		}
		bar := ui.ButtonBase(c).FillWidth().Height(34).Padding(0, 12).Gap(6).AlignItems(ui.Center).Label(label)
		bar.Children(func() {
			ui.Icon(c, boardMark).Size(15, 15).TextColor(white)
			for col, name := range islandLabels {
				color := islandInks[col]
				n := i.snapshot.counts[col]
				if n == 0 {
					color = muted
				}
				ui.Row(c).Grow(1).Gap(4).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					ui.Text(c, name).FontSize(11).SingleLine().TextColor(muted)
					count := fmt.Sprint(n)
					if !i.expanded && n > 99 {
						count = "99+"
					}
					ui.Text(c, count).FontSize(12).FontWeight(650).TextColor(color).SingleLine()
				})
			}
			ui.Icon(c, arrow).Size(10, 10).TextColor(muted)
		})
		if bar.Clicked() {
			a.islandAction("")
		}
		if !i.expanded {
			return
		}

		if len(i.snapshot.items) == 0 {
			ui.Text(c, "目前没有需要关注的会话").Height(44).FontSize(12).TextColor(muted).AlignSelf(ui.Center)
			return
		}
		items := i.snapshot.items
		i.list.Key = func(index int) any { return items[index].key }
		ui.List(c, &i.list, len(items), func(index int) {
			entry := items[index]
			row := ui.ButtonBase(c).FillWidth().Height(44).Padding(0, 10).Gap(9).Radius(9).AlignItems(ui.Center).Label("切换到 " + entry.title)
			if row.Hovered() {
				row.Background(ui.Hex("#282B31"))
			}
			row.Children(func() {
				engineAvatar(c, entry.engine, 17)
				ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(1).Children(func() {
					ui.Text(c, entry.title).FillWidth().FontSize(13).TextColor(white).SingleLine()
					if entry.location != "" {
						ui.Text(c, entry.location).FillWidth().FontSize(10.5).TextColor(muted).SingleLine()
					}
				})
				ink := islandInks[entry.column]
				if entry.state == "失败" {
					ink = ui.Hex("#FF9397")
				}
				ui.Text(c, entry.state).FontSize(11).TextColor(ink).SingleLine()
			})
			if row.Clicked() {
				a.islandAction(entry.key)
			}
		}).FillWidth().Grow(1).MinHeight(0).Padding(6, 8, 10, 8)
	})
}
