package view

import (
	"strings"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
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
		bubble := ui.Column(c).MaxWidthPercent(72).Padding(10, 15).Radius(16).Gap(6).
			Background(a.colors(c).bubble)
		prompt := ui.Local(bubble, "scheduled-prompt", func() scheduledPrompt { return scheduledPrompt{} })
		if prompt.source != task.Prompt {
			*prompt = prepareScheduledPrompt(task.Prompt)
		}
		bubble.Children(func() {
			if prompt.long && !t.PromptOpen {
				ui.Text(c, prompt.preview).FontSize(a.md.Theme.FontSize).LineHeight(a.md.Theme.LineHeight).MaxLines(2)
			} else {
				markdown.View(c, prompt.body, &markdown.Options{Theme: a.md.Theme, CodeBlock: scheduledCode}).FillWidth()
			}
			if prompt.long {
				label := "显示更多"
				if t.PromptOpen {
					label = "收起"
				}
				scheduleToggle(c, label, &t.PromptOpen, false)
			}
		})
	})
}

// The collapsed preview and the expanded Markdown are both derived from the
// original prompt. Preserve explicit line breaks in prose without touching code.
type scheduledPrompt struct {
	source, preview, body string
	long                  bool
}

func prepareScheduledPrompt(src string) scheduledPrompt {
	p := scheduledPrompt{source: src, long: utf8.RuneCountInString(src) > 60 || strings.Count(src, "\n") >= 2}
	doc := parser.Parse(src)
	var body strings.Builder
	var preview []string
	addLine := func(line string) {
		if line = strings.TrimSpace(line); line != "" {
			preview = append(preview, line)
		}
	}
	start := 0
	for i := 1; i < doc.Len(); i++ {
		in := doc.Inlines(i)
		line := 0
		for k, n := range in {
			if n.Kind == parser.SoftBreak {
				body.WriteString(src[start:n.Start])
				body.WriteString("  ")
				start = n.Start
			}
			if p.long && len(preview) < 2 && (n.Kind == parser.SoftBreak || n.Kind == parser.LineBreak) {
				addLine(parser.PlainText(in[line:k]))
				line = k + 1
			}
		}
		if p.long && len(preview) < 2 {
			switch doc.Block(i).Kind {
			case parser.CodeBlock, parser.MathBlock, parser.HTMLBlock:
				for k := 0; k < doc.LineCount(i) && len(preview) < 2; k++ {
					text, _ := doc.Line(i, k)
					addLine(text)
				}
			default:
				addLine(parser.PlainText(in[line:]))
			}
		}
	}
	p.preview = strings.Join(preview, "\n")
	p.body = src
	if start > 0 {
		body.WriteString(src[start:])
		p.body = body.String()
	}
	return p
}

func scheduledCode(c *ui.Context, b *markdown.CodeBlockView) {
	ui.Column(c).AlignSelf(ui.Stretch).Radius(10).Clip().Padding(6, 0, 0, 0).
		Background(c.Theme().Text.Alpha(0.08)).Children(func() { b.Body(c) })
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
