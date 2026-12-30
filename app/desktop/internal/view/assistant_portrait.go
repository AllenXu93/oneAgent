package view

import (
	"github.com/egoist/mygo/ui"
	"math/rand/v2"
)

var dialogCloseGlyph = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M5 5L19 19M19 5L5 19" stroke="currentColor" stroke-width="2" stroke-linecap="round"/></svg>`))

func compactAction(c *ui.Context, icon *ui.SVG, label string) ui.Element {
	t := c.Theme()
	btn := ui.ButtonBase(c).Label(label).Tooltip(label).Size(28, 28).Shrink(0).Center().Radius(7)
	if btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() { ui.Icon(c, icon).Size(15, 15).TextColor(t.TextMuted) })
	return btn
}

var portraitColors = []ui.Color{ui.RGB(50, 112, 169), ui.RGB(22, 137, 124), ui.RGB(123, 91, 173), ui.RGB(187, 92, 51), ui.RGB(183, 78, 118), ui.RGB(74, 91, 119)}
var portraitIcons = []*ui.SVG{
	ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><path d="M5 10Q5 7 9 7H23Q27 7 27 11V22Q27 25 23 25H9Q5 25 5 22Z M16 7V3M14 3H18 M2 14V19 M30 14V19 M11 14V17 M21 14V17 M14 21H18" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"/></svg>`)),
	ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><path d="M4 19Q4 6 16 6Q28 6 28 19Q28 26 16 26Q4 26 4 19Z M10 7L7 3 M22 7L25 3 M10 15L12 17L10 19 M22 15L20 17L22 19" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"/></svg>`)),
	ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><path d="M6 11L11 6H21L26 11V22L22 26H10L6 22Z M2 11V17L6 20 M30 11V17L26 20 M10 15H22 M12 20H20" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"/></svg>`)),
	ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><path d="M6 13L4 4L13 9H19L28 4L26 13V21Q26 26 16 26Q6 26 6 21Z M10 16L12 14L14 16 M18 16L20 14L22 16 M14 20Q16 22 18 20" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"/></svg>`)),
	ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><path d="M5 11Q16 2 27 11V21Q16 31 5 21Z M5 15H2V21H5 M27 15H30V21H27 M11 14V18 M21 14V18 M15 20H17" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"/></svg>`)),
	ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><path d="M3 15Q3 8 10 8H22Q29 8 29 15V19Q29 25 22 25H10Q3 25 3 19Z M16 8V5L21 3 M9 17Q9 13 13 13H19Q23 13 23 17Q23 20 19 20H13Q9 20 9 17Z M16 15V18" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"/></svg>`)),
}

func randomPortrait(previous int) int {
	n := 1 + rand.IntN(36)
	if n == previous {
		return n%36 + 1
	}
	return n
}
func botPortrait(c *ui.Context, id int, size float32) {
	n := (max(1, id) - 1) % 36
	ui.Box(c).Size(size, size).Shrink(0).Radius(size * .34).Center().Background(portraitColors[n/6]).Children(func() {
		ui.Icon(c, portraitIcons[n%6]).Size(size*.8, size*.8).TextColor(ui.RGB(255, 255, 255))
	})
}
func portraitPicker(c *ui.Context, st *assistantState) {
	t := c.Theme()
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(16).Children(func() {
		botPortrait(c, st.avatar, 68)
		ui.Column(c).MinWidth(0).Grow(1).Gap(8).Children(func() {
			ui.Row(c).FillWidth().Gap(5).Wrap().Children(func() {
				for i, icon := range portraitIcons {
					b := compactAction(c, icon, "机器人 "+string(rune('1'+i)))
					if i == (st.avatar-1)%6 {
						b.Background(t.SurfaceHover).Border(1, t.Accent)
					}
					if b.Clicked() {
						st.avatar = 1 + (st.avatar-1)/6*6 + i
					}
				}
				if compactAction(c, refreshMark, "随机头像").Clicked() {
					st.avatar = randomPortrait(st.avatar)
				}
			})
			ui.Row(c).Gap(7).Children(func() {
				for i, color := range portraitColors {
					b := ui.ButtonBase(c).Size(23, 23).Center().Radius(12).Label("颜色 " + string(rune('1'+i)))
					if i == (st.avatar-1)/6 {
						b.Border(1, color)
					}
					b.Children(func() { ui.Box(c).Size(17, 17).Radius(9).Background(color) })
					if b.Clicked() {
						st.avatar = 1 + i*6 + (st.avatar-1)%6
					}
				}
			})
		})
	})
}
