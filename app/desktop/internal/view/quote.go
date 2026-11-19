package view

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// markdownMessage shows one message and keeps its text selectable with the
// conversation's other messages. A selection can be cited into the composer.
func (a *App) markdownMessage(c *ui.Context, text string, streaming bool) {
	box := ui.Column(c).FillWidth().Selectable()
	box.ContextMenu(func(m *ui.Menu) {
		if m.Item("引用").Chosen() {
			a.pinQuote(selectedPlain(box.SelectedTexts()))
		}
		m.Separator()
		m.EditItems()
	})
	box.Children(func() {
		var el ui.Element
		if streaming {
			el = markdown.Stream(c, text, &a.md)
		} else {
			el = markdown.View(c, text, &a.md)
		}
		el.FillWidth()
	})
	if quoted := selectedPlain(box.SelectedTexts()); quoted != "" {
		a.quoteText = quoted
	}
}

// quoteBar offers the current selection as its own citation. The selection
// belongs to the previous frame, which is what SelectedTexts reports while
// building. A selection already pinned is not offered again.
func (a *App) quoteBar(c *ui.Context) {
	text := strings.TrimSpace(a.quoteText)
	if text == "" || text == strings.TrimSpace(a.quote) {
		return
	}
	t := c.Theme()
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Padding(4, 8).Radius(8).
		Background(tint(t.Text, 0.04)).Children(func() {
		ui.Text(c, oneLine(text, 72)).FontSize(10.5).TextColor(t.TextMuted).
			SingleLine().Grow(1)
		btn := ui.Text(c, "引用").FontSize(11).FontWeight(600).TextColor(t.Text).
			Padding(3, 8).Radius(6).Background(t.Surface)
		if btn.Hovered() {
			btn.Background(t.SurfaceHover)
		}
		if btn.Clicked() {
			a.pinQuote(text)
		}
	})
}

// quoteCard is the citation pinned above the input. It is not part of the
// draft: the typed message stays what the user wrote, and the two are joined
// only when the message is sent.
func (a *App) quoteCard(c *ui.Context) {
	text := strings.TrimSpace(a.quote)
	if text == "" {
		return
	}
	t := c.Theme()
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Padding(6, 8).Radius(8).
		Background(tint(t.Text, 0.045)).Children(func() {
		ui.Text(c, "引用").FontSize(10).FontWeight(600).TextColor(t.TextMuted)
		ui.Text(c, oneLine(text, 80)).FontSize(11).TextColor(t.Text).
			SingleLine().Grow(1).Tooltip(text)
		close := ui.Text(c, "×").FontSize(14).TextColor(t.TextMuted).Padding(0, 4)
		if close.Hovered() {
			close.TextColor(t.Text)
		}
		if close.Clicked() {
			a.quote = ""
			if a.selected != "" {
				delete(a.quoteDrafts, a.selected)
			}
		}
	})
}

// pinQuote keeps text as the composer's citation. The draft is left alone.
func (a *App) pinQuote(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	a.quote = text
	if a.selected != "" {
		if a.quoteDrafts == nil {
			a.quoteDrafts = map[string]string{}
		}
		a.quoteDrafts[a.selected] = text
	}
	a.receipt = "已引用"
}

// composeMessage joins a citation and the words typed under it. The citation
// is a Markdown quote. With nothing else typed, the message asks for that
// passage alone.
func composeMessage(quote, text string) string {
	quote, text = strings.TrimSpace(quote), strings.TrimSpace(text)
	if quote == "" {
		return text
	}
	body := strings.TrimRight(formatQuote(quote), "\n")
	if text == "" {
		return body + "\n\n请只处理上面引用的内容。"
	}
	return body + "\n\n" + text
}

// selectedPlain joins the selected parts of a message, in the order they
// were built.
func selectedPlain(parts []ui.SelectedText) string {
	var b strings.Builder
	for _, p := range parts {
		runes := []rune(p.Text)
		if p.Start < 0 {
			p.Start = 0
		}
		if p.End > len(runes) {
			p.End = len(runes)
		}
		if p.Start >= p.End {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(string(runes[p.Start:p.End]))
	}
	return strings.TrimSpace(b.String())
}

// formatQuote is text as a Markdown block quote, with a blank line after it
// for the message that follows.
func formatQuote(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = "> " + line
	}
	return strings.Join(lines, "\n") + "\n\n"
}
