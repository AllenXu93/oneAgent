package view

import (
	"os"
	"path/filepath"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

type documentViewer struct {
	groups       [2][]toolboxDocument
	scope        int
	selection    [2]int
	list, reader ui.ScrollState
	renderer     markdown.Options
}

func (b *sessionToolbox) openDocument(name string) {
	b.document, b.dialog = name, true
	b.viewer = documentViewer{}
	v := &b.viewer
	if name == "记忆" {
		v.groups[0] = b.local.memory
	} else {
		for _, doc := range b.local.rules {
			scope := 0
			if doc.label == "全局指令" {
				scope = 1
			}
			v.groups[scope] = append(v.groups[scope], doc)
		}
		if len(v.groups[0]) == 0 {
			v.scope = 1
		}
	}
}

func (v *documentViewer) resetPage() {
	v.reader = ui.ScrollState{}
	v.renderer = markdown.Options{}
}

func (a *App) showDocument(c *ui.Context) {
	b := &a.toolbox
	v := &b.viewer
	t := c.Theme()
	width, height := c.Size()
	ui.DialogBase(c, &b.dialog, func(back, panel ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, .34))
		panel.Column().Width(min(820, width-40)).Height(min(640, height-58)).Background(t.Surface).Radius(16).Clip().Children(func() {
			ui.Row(c).FillWidth().Padding(12, 16).AlignItems(ui.Center).Gap(9).Children(func() {
				ui.Icon(c, fileMark).Size(17, 17).TextColor(t.Accent)
				ui.Text(c, b.document).FontSize(15).Bold()
				ui.Spacer(c)
				if b.document == "指令" {
					ui.Row(c).Padding(3).Radius(9).Background(tint(t.Text, .055)).Children(func() {
						for i, name := range []string{"项目指令", "全局指令"} {
							btn := ui.ButtonBase(c).Label(name).Selected(i == v.scope).Padding(5, 14).Radius(7)
							fg := t.TextMuted
							if i == v.scope {
								btn.Background(t.Surface).Shadow(0, 1, 3, 0, ui.RGBA(0, 0, 0, .1))
								fg = t.Text
							} else if btn.Hovered() {
								btn.Background(t.SurfaceHover)
							}
							btn.Children(func() { ui.Text(c, name).FontSize(12.5).FontWeight(550).TextColor(fg) })
							if btn.Clicked() && i != v.scope {
								v.scope = i
								v.list = ui.ScrollState{}
								v.resetPage()
							}
						}
					})
				}
				ui.Spacer(c)
				if a.headerGlyph(c, xMark, "关闭详情", t.TextMuted, false).Tooltip("关闭（Esc）").Clicked() {
					b.dialog = false
				}
			})
			ui.Divider(c)
			docs := v.groups[v.scope]
			if len(docs) == 0 {
				ui.Column(c).Grow(1).FillWidth().Center().Gap(10).Children(func() {
					ui.Icon(c, fileMark).Size(26, 26).TextColor(t.TextMuted)
					ui.Text(c, []string{"未找到项目指令", "未找到全局指令"}[v.scope]).FontSize(13).TextColor(t.TextMuted)
				})
				return
			}
			ui.Row(c).FillWidth().Grow(1).MinHeight(0).Children(func() {
				if len(docs) > 1 {
					c.Key(v.scope)
					ui.Scroll(c).Width(min(188, width*.27)).FillHeight().Background(tint(t.Text, .026)).TrackScroll(&v.list).Children(func() {
						ui.Column(c).FillWidth().Padding(12, 9).Gap(4).Children(func() {
							for i, doc := range docs {
								name, hint := filepath.Base(doc.path), filepath.Dir(doc.path)
								if doc.label == "工作区指令" {
									name, hint = doc.label, doc.path
								}

								btn := ui.ButtonBase(c).Column().FillWidth().AlignItems(ui.Start).Label(doc.label+" · "+doc.path).Gap(4).Padding(10, 11).Radius(8).Tooltip(doc.path)
								fg := t.Text
								if i == v.selection[v.scope] {
									btn.Background(tint(t.Accent, .115))
									fg = t.Accent
								} else if btn.Hovered() {
									btn.Background(t.SurfaceHover)
								}
								btn.Children(func() {
									ui.Text(c, name).FontSize(12.5).FontWeight(600).TextColor(fg).SingleLine().TruncateMiddle().FillWidth()
									ui.Text(c, hint).FontSize(10.5).TextColor(t.TextMuted).SingleLine().TruncateMiddle().FillWidth()
								})
								if btn.Clicked() && i != v.selection[v.scope] {
									v.selection[v.scope] = i
									v.resetPage()
								}
							}
						})
					})
				}
				doc := docs[v.selection[v.scope]]
				ui.Column(c).Grow(1).MinWidth(0).FillHeight().Children(func() {
					ui.Row(c).FillWidth().Padding(9, 18).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, doc.path).FontSize(11.5).TextColor(t.TextMuted).Grow(1).MinWidth(0).SingleLine().TruncateMiddle().Tooltip(doc.path)
						a.copyIcon(c, doc.text, "复制正文")
					})
					ui.Divider(c)
					v.renderer.Theme = a.md.Theme
					v.renderer.ShareSelection = true
					v.renderer.LoadImage = func(string) (ui.ImageSource, error) { return nil, os.ErrNotExist }
					c.Key(doc.label + doc.path)
					ui.Scroll(c).FillWidth().Grow(1).MinHeight(0).TrackScroll(&v.reader).Children(func() {
						ui.Column(c).FillWidth().Padding(18, 24, 28, 24).Children(func() {
							markdown.View(c, doc.text, &v.renderer).FillWidth()
						})
					})
				})
			})
		})
	})
}
