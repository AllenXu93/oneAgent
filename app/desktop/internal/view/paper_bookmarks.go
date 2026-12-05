package view

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/egoist/mygo/ui"
)

type paperBookmarkPanel struct {
	open   bool
	editor source.PaperBookmark
}

func bookmarkIndex(list []source.PaperBookmark, place source.PaperPlace) int {
	return slices.IndexFunc(list, func(b source.PaperBookmark) bool { return b.Place == place })
}

func bookmarkExcerpt(b source.PaperBookmark) string {
	if b.Excerpt != "" {
		return b.Excerpt
	}
	return fmt.Sprintf("先前保存的书签 · 段落 %d", b.Place.Block)
}

func (a *App) writeBookmark(b source.PaperBookmark, remove bool) bool {
	key := a.selected
	m := a.paper.marks
	list := slices.Clone(m.Bookmarks[key])
	i := bookmarkIndex(list, b.Place)
	active := m.Places[key]
	switch {
	case remove:
		if i < 0 {
			return true
		}
		list = slices.Delete(list, i, i+1)
		if active == b.Place {
			active = source.PaperPlace{}
			if len(list) > 0 {
				active = list[len(list)-1].Place
			}
		}
	case i >= 0:
		list[i] = b
	default:
		list = append(list, b)
		active = b.Place
	}
	m.Bookmarks = maps.Clone(m.Bookmarks)
	if m.Bookmarks == nil {
		m.Bookmarks = map[string][]source.PaperBookmark{}
	}
	if len(list) == 0 {
		delete(m.Bookmarks, key)
	} else {
		m.Bookmarks[key] = list
	}
	m.Places = maps.Clone(m.Places)
	if m.Places == nil {
		m.Places = map[string]source.PaperPlace{}
	}
	if active.Message == "" {
		delete(m.Places, key)
	} else {
		m.Places[key] = active
	}
	return a.savePaper(m)
}

func (a *App) editBookmark(b source.PaperBookmark) {
	a.paper.panel = paperBookmarkPanel{open: true, editor: b}
}

func (a *App) bookmarkMenu(c *ui.Context, m *ui.Menu, b source.PaperBookmark) {
	list := a.paper.marks.Bookmarks[a.selected]
	if i := bookmarkIndex(list, b.Place); i >= 0 {
		saved := list[i]
		if saved.Excerpt == "" {
			saved.Excerpt = b.Excerpt
		}
		if m.Item("编辑书签备注").Chosen() {
			a.editBookmark(saved)
			c.AnimationFrame()
		}
		if m.Item("移除书签").Chosen() {
			a.writeBookmark(saved, true)
		}
		return
	}
	if m.Item("添加书签").Chosen() {
		a.editBookmark(b)
		c.AnimationFrame()
	}
}

func (a *App) chooseBookmark(place source.PaperPlace) {
	if a.setPaperPlace(a.selected, place) {
		a.paper.jump = a.selected
		a.paper.panel = paperBookmarkPanel{}
	}
}

func (a *App) paperBookmarkButton(c *ui.Context) {
	list := a.paper.marks.Bookmarks[a.selected]
	t := c.Theme()
	tip := "查看、备注或跳转到本会话的书签"
	if len(list) > 0 {
		tip = fmt.Sprintf("%d 个书签：查看、备注或跳转", len(list))
	}
	button := ui.Row(c).Size(26, 26).Justify(ui.Center).AlignItems(ui.Center).
		Radius(7).Background(tint(t.TextMuted, 0.08)).Tooltip(tip).Label("书签")
	if len(list) > 0 {
		fill := t.Selection
		if a.theme == paperPalette {
			fill = ui.Hex("#F5D6D3")
		}
		button.Background(fill)
	} else if button.Hovered() {
		button.Background(t.SurfaceHover)
	}
	button.Children(func() {
		ui.Icon(c, starMark).Size(13, 13).TextColor(t.TextMuted)
	})
	p := &a.paper.panel
	if button.Clicked() {
		*p = paperBookmarkPanel{open: !p.open}
	}
	if !p.open {
		return
	}
	width, height := c.Size()
	ui.PopoverBase(c, button, &p.open, func(panel ui.Element) {
		panel.Width(min(344, width-16)).Padding(14).Gap(9).Radius(12).Background(t.Surface).
			Border(1, t.Border).Shadow(0, 6, 18, 0, ui.RGBA(66, 38, 26, 0.14))
		panel.Children(func() {
			if p.editor.Place.Message != "" {
				ui.Text(c, "书签备注").FontSize(14).Bold()
				ui.Text(c, bookmarkExcerpt(p.editor)).FillWidth().FontSize(12).TextColor(t.TextMuted)
				ui.TextArea(c, &p.editor.Note).Lines(2, 4).FillWidth().AutoFocus().Label("书签备注内容").Placeholder("可选，留空时用原文作为书签标题")
				ui.Row(c).FillWidth().Justify(ui.End).Gap(6).Children(func() {
					if ui.Button(c, "取消").Clicked() {
						p.editor = source.PaperBookmark{}
					}
					if ui.PrimaryButton(c, "保存书签").Clicked() {
						b := p.editor
						b.Note = strings.TrimSpace(b.Note)
						if b.Place.Message != "" && a.writeBookmark(b, false) {
							p.editor = source.PaperBookmark{}
						}
					}
				})
				return
			}
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Text(c, "本会话书签").FontSize(14).Bold().Grow(1)
				add := ui.Button(c, "夹在当前段落").FontSize(11).Disabled(a.paper.candidate.Message == "" || a.paper.owner != a.selected)
				if add.Clicked() {
					b := source.PaperBookmark{Place: a.paper.candidate, Excerpt: a.paper.candidateExcerpt}
					b.Place.Pinned = true
					if i := bookmarkIndex(list, b.Place); i >= 0 {
						b.Note = list[i].Note
					}
					a.editBookmark(b)
				}
			})
			if len(list) == 0 {
				ui.Text(c, "也可以右键点正文，把书签夹在指定段落。").FontSize(12).TextColor(t.TextMuted)
			} else {
				ui.Scroll(c).FillWidth().MaxHeight(max(70, min(320, height-190))).Children(func() {
					ui.Column(c).FillWidth().Gap(4).Children(func() {
						for _, b := range slices.Backward(list) {
							a.paperBookmarkRow(c, b)
						}
					})
				})
			}
			if last := a.paper.marks.Places[a.selected]; last.Message != "" && !last.Pinned {
				if ui.Button(c, "回到上次阅读位置").FontSize(11).Clicked() {
					a.chooseBookmark(last)
				}
			}
		})
	}).AttachTo(button, ui.AnchorBottomEnd, ui.AnchorTopEnd).AttachEdgeMargin(8)
}

func (a *App) paperBookmarkRow(c *ui.Context, b source.PaperBookmark) {
	t := c.Theme()
	c.Key(b.Place)
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(4).Padding(5, 0).Children(func() {
		label := bookmarkExcerpt(b)
		if b.Note != "" {
			label = oneLine(b.Note, 64)
		}
		entry := ui.ButtonBase(c).Grow(1).MinWidth(0).Padding(5, 7).Radius(5).Label("跳转到：" + label).Tooltip(bookmarkExcerpt(b))
		if entry.Hovered() {
			entry.Background(t.SurfaceHover)
		}
		entry.Children(func() {
			ui.Column(c).FillWidth().Gap(2).Children(func() {
				ui.Text(c, label).FontSize(12).FontWeight(600).SingleLine().FillWidth()
				if b.Note != "" {
					ui.Text(c, bookmarkExcerpt(b)).FontSize(10.5).TextColor(t.TextMuted).SingleLine().FillWidth()
				}
			})
		})
		if entry.Clicked() {
			a.chooseBookmark(b.Place)
		}
		if ui.Button(c, "备注").FontSize(10.5).Padding(3, 5).Clicked() {
			a.editBookmark(b)
		}
		if ui.Button(c, "移除").FontSize(10.5).Padding(3, 5).Clicked() {
			a.writeBookmark(b, true)
		}
	})
}
