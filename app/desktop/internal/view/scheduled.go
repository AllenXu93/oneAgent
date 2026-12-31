package view

import (
	"strings"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui"
)

var scheduledMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<circle cx="12" cy="12" r="9.5" fill="none" stroke="currentColor" stroke-width="1.7"/>
<path d="M12 6v6l-3 4" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round"/>
</svg>`))

func quietCheck(t *model.Turn, running bool) bool {
	return t.Scheduled.Quiet && !running && t.Status != "failed" && t.Status != "incomplete"
}

func (a *App) scheduledTask(c *ui.Context, t *model.Turn, running bool) {
	task := t.Scheduled
	muted := c.Theme().TextMuted
	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, scheduledMark).Size(14, 14).TextColor(muted)
		ui.Text(c, "已安排的任务 · "+task.Name).FontSize(13).TextColor(muted).SingleLine().Shrink(1).Tooltip(task.Name)
	})
	if quietCheck(t, running) {
		ui.Column(c).Gap(3).Children(func() {
			scheduleToggle(c, "1 次检查 · 无更新", &t.CheckOpen, true)
			ui.Text(c, clock(t.Started)).FontSize(11).TextColor(muted)
		})
	}
	if task.Prompt == "" {
		return
	}
	ui.Column(c).FillWidth().AlignItems(ui.End).Gap(5).Children(func() {
		ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, scheduledMark).Size(12, 12).TextColor(muted)
			ui.Text(c, "由定时任务发送").FontSize(11.5).TextColor(muted)
		})
		ui.Column(c).MaxWidthPercent(72).Padding(9, 13).Radius(14).Gap(6).
			Background(a.colors(c).bubble).Children(func() {
			long := utf8.RuneCountInString(task.Prompt) > 60 || strings.Count(task.Prompt, "\n") >= 2
			body := ui.Text(c, task.Prompt).FontSize(14)
			if long && !t.PromptOpen {
				body.MaxLines(2)
			}
			if long {
				label := "显示更多"
				if t.PromptOpen {
					label = "收起"
				}
				scheduleToggle(c, label, &t.PromptOpen, false)
			}
		})
	})
}

func scheduleToggle(c *ui.Context, label string, open *bool, check bool) {
	ink := c.Theme().Text
	if check {
		ink = c.Theme().TextMuted
	}
	button := ui.ButtonBase(c).Label(label).AlignSelf(ui.Start).Padding(2, 0).Gap(5).AlignItems(ui.Center)
	if button.Hovered() {
		ink = c.Theme().Text
	}
	button.Children(func() {
		if check {
			ui.Icon(c, scheduledMark).Size(14, 14).TextColor(ink)
		}
		ui.Text(c, label).FontSize(12.5).FontWeight(500).TextColor(ink)
		arrow := chevronDownMark
		if *open {
			arrow = chevronUpMark
		}
		ui.Icon(c, arrow).Size(9, 9).TextColor(ink)
	})
	if button.Clicked() {
		*open = !*open
	}
}
