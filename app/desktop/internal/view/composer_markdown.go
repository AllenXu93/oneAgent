package view

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

// Only the view's inline nodes change. Keep the source and byte offsets for
// copy, annotations, file links and the native agent transcript.
func userMarkdown(o *markdown.Options) func() {
	block := o.Block
	o.Block = func(c *ui.Context, d *parser.Document, i int) bool {
		in := d.Inlines(i)
		for k := range in {
			if in[k].Kind == parser.SoftBreak {
				in[k].Kind = parser.LineBreak
			}
		}
		return block != nil && block(c, d, i)
	}
	return func() { o.Block = block }
}

// Cmd+B and Cmd+I toggle Markdown delimiters without leaving the native editor.
func markdownShortcuts(input ui.Element, text string) {
	if input.Composing() {
		return
	}
	mark := ""
	switch {
	case input.Shortcut(ui.Cmd, ui.KeyB):
		mark = "**"
	case input.Shortcut(ui.Cmd, ui.KeyI):
		mark = "*"
	default:
		return
	}
	start, end := input.TextSelection()
	runes := []rune(text)
	if start < 0 || end > len(runes) || start > end {
		return
	}
	before, sel, after := string(runes[:start]), string(runes[start:end]), string(runes[end:])
	n := len(mark)
	stars := len(before) - len(strings.TrimRight(before, "*"))
	if stars >= n && (n == 2 || stars%2 == 1) && strings.HasPrefix(after, mark) {
		input.ReplaceText(start-n, end+n, sel).SetTextSelection(start-n, end-n)
		return
	}
	input.ReplaceText(start, end, mark+sel+mark).SetTextSelection(start+n, end+n)
}
