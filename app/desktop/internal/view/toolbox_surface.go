package view

import (
	"fmt"
	"github.com/egoist/mygo/ui"
)

func toolboxAnchor(c *ui.Context, label, text, tip string, color ui.Color, fraction float32, collapsed, open, hasUsage bool) ui.Element {
	t := c.Theme()
	anchor := ui.ButtonBase(c).Shrink(0).Center().Label(label).Tooltip(tip).Radius(7).Background(t.Surface)
	if collapsed {
		anchor.Size(26, 26)
		if hasUsage {
			anchor.Tooltip(label + " · " + tip)
		}
	} else {
		anchor.Absolute().Right(19).Top(7).Height(28).Padding(0, 10).Gap(6).Radius(15).Border(1, t.Border).
			Shadow(0, 2, 6, 0, ui.RGBA(0, 0, 0, .08))
	}
	if anchor.Hovered() || open {
		anchor.Border(1, tint(t.Accent, .52))
	}
	anchor.Children(func() {
		if fraction > 0 {
			ui.Box(c).Size(17, 17).Radius(9).Center().ConicGradient(ui.ConicGradient{Stops: []ui.GradientStop{
				{At: 0, Color: color}, {At: fraction, Color: color}, {At: fraction, Color: t.Border}, {At: 1, Color: t.Border},
			}}).Children(func() { ui.Box(c).Size(11, 11).Radius(6).Background(t.Surface) })
		} else {
			ui.Icon(c, workspaceMark).Size(14, 14).TextColor(color)
		}
		if collapsed {
			return
		}
		ui.Text(c, text).FontSize(12).FontWeight(600).TextColor(color)
		arrow := chevronDownMark
		if open {
			arrow = chevronUpMark
		}
		ui.Icon(c, arrow).Size(10, 10).TextColor(t.TextMuted)
	})
	return anchor
}
func styleToolbox(c *ui.Context, panel ui.Element, width float32) {
	t := c.Theme()
	panel.Column().Width(min(380, width-20)).Radius(14).Border(1, t.Border).Background(t.Surface).
		Shadow(0, 8, 24, 0, ui.RGBA(0, 0, 0, .16)).Padding(0, 0, 8, 0)

}
func compactTab(c *ui.Context, group, label string, icon *ui.SVG, selected bool, changed int) ui.Element {
	t := c.Theme()
	btn := ui.ButtonBase(c).Label(group+" · "+label).Height(29).Padding(0, 8).Radius(7).AlignItems(ui.Center).Gap(5).Selected(selected)
	fg := t.TextMuted
	if selected {
		fg = t.Accent
		btn.Background(tint(t.Accent, .11))
	} else if btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		if icon != nil {
			ui.Icon(c, icon).Size(14, 14).TextColor(fg)
		}
		ui.Text(c, label).FontSize(12).FontWeight(550).TextColor(fg)
		if changed > 0 {
			ui.Text(c, fmt.Sprint(changed)).FontSize(10.5).FontWeight(600).TextColor(fg).Padding(1, 4).Radius(5).Background(tint(fg, .10))
		}
	})
	return btn
}
