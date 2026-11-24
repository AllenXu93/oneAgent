package view

import (
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// markdownMessage shows one message and keeps its text selectable with the
// conversation's other messages. A selection can be cited into the composer.
func (a *App) markdownMessage(c *ui.Context, options *markdown.Options, text string, streaming bool) {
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
			el = markdown.Stream(c, text, options)
		} else {
			el = markdown.View(c, text, options)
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
	if text == "" || slices.Contains(a.quotes, text) {
		return
	}
	t := c.Theme()
	// Float above the composer instead of taking a row of its own: a
	// selection changes as the pointer moves, and a row that comes and goes
	// would resize the transcript under the user every time.
	ui.Row(c).Absolute().Left(0).Right(0).Top(0).
		TranslatePercent(0, -100).Translate(0, -6).
		Gap(8).AlignItems(ui.Center).Padding(4, 8).Radius(8).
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

// quoteCards shows the citations that will accompany the draft.
func (a *App) quoteCards(c *ui.Context) {
	t := c.Theme()
	remove := -1
	for i, text := range a.quotes {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Padding(6, 8).Radius(8).
			Background(tint(t.Text, 0.045)).Children(func() {
			ui.Text(c, "引用").FontSize(10).FontWeight(600).TextColor(t.TextMuted)
			ui.Text(c, oneLine(text, 80)).FontSize(11).TextColor(t.Text).
				SingleLine().Grow(1).Tooltip(text)
			close := ui.Text(c, "×").FontSize(14).TextColor(t.TextMuted).Padding(0, 4).Tooltip("移除此条引用")
			if close.Hovered() {
				close.TextColor(t.Text)
			}
			if close.Clicked() {
				remove = i
			}
		})
	}
	if remove >= 0 {
		a.quotes = slices.Delete(a.quotes, remove, remove+1)
	}
}

func (a *App) pinQuote(text string) {
	quotes := appendQuotes(a.quotes, text)
	if len(quotes) != len(a.quotes) {
		a.receipt = "已引用"
	}
	a.quotes = quotes
}

func appendQuotes(quotes []string, more ...string) []string {
	for _, text := range more {
		text = strings.TrimSpace(text)
		if text != "" && !slices.Contains(quotes, text) {
			quotes = append(quotes, text)
		}
	}
	return quotes
}

func quoteBlocks(quotes []string) []string {
	var blocks []string
	for _, quote := range quotes {
		if block := strings.TrimRight(formatQuote(quote), "\n"); block != "" {
			blocks = append(blocks, block)
		}
	}
	return blocks
}

func composeMessage(quotes []string, text string) string {
	blocks := quoteBlocks(quotes)
	text = strings.TrimSpace(text)
	if text == "" && len(blocks) > 0 {
		text = "请只处理上面引用的内容。"
	}
	// A command has to start the message for the agent's CLI to read it as
	// one; the quoted context follows it as the material it acts on.
	if strings.HasPrefix(text, "/") && len(blocks) > 0 {
		return text + "\n\n" + strings.Join(blocks, "\n\n")
	}
	return strings.Join(append(blocks, text), "\n\n")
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
