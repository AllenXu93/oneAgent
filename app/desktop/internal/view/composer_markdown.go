package view

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

var markdownMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" stroke-linecap="round">
<rect x="1" y="4" width="22" height="16" rx="2.5"/>
<path d="M5 15V9l3 4 3-4v6M17 9v6m-2.5-2.5L17 15l2.5-2.5"/>
</svg>`))

var markdownLinkMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round">
<path d="M10 13a5 5 0 0 0 7.5.5l3-3a5 5 0 0 0-7-7l-1.7 1.7M14 11a5 5 0 0 0-7.5-.5l-3 3a5 5 0 0 0 7 7l1.7-1.7"/>
</svg>`))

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

type markdownFormat struct {
	name, glyph, left, right string
	shortcut                 ui.Key
}

var markdownFormats = []markdownFormat{
	{"加粗", "B", "**", "**", ui.KeyB},
	{"斜体", "I", "*", "*", ui.KeyI},
	{"删除线", "S", "~~", "~~", 0},
	{"行内代码", "</>", "`", "`", 0},
	{"代码块", "{ }", "```\n", "\n```", 0},
	{"链接", "[ ]", "[", "](https://)", 0},
}

// TextArea selections are rune offsets. ReplaceText keeps a formatting
// operation in a single native undo step, including Chinese and emoji.
func formatDraft(input ui.Element, text string, f markdownFormat) {
	if input.Composing() {
		return
	}
	start, end := input.TextSelection()
	runes := []rune(text)
	if start < 0 || end > len(runes) || start > end {
		return
	}
	left, right := f.left, f.right
	before, sel, after := string(runes[:start]), string(runes[start:end]), string(runes[end:])
	// The delimiter must be longer than any backtick run in the selection.
	if left == "`" || left == "```\n" {
		longest, run := 0, 0
		for _, ch := range sel {
			if ch == '`' {
				run++
				longest = max(longest, run)
			} else {
				run = 0
			}
		}
		if left == "`" {
			left = strings.Repeat("`", longest+1)
			right = left
			if strings.HasPrefix(sel, "`") || strings.HasSuffix(sel, "`") {
				left, right = left+" ", " "+right
			}
		} else {
			fence := strings.Repeat("`", max(3, longest+1))
			left, right = fence+"\n", "\n"+fence
		}
	}
	l, r := len(left), len(right) // all inserted delimiters are ASCII
	wrapped := strings.HasSuffix(before, left) && strings.HasPrefix(after, right)
	if left == "*" {
		// Italics inside bold uses three stars. Two stars alone are bold.
		stars := len(before) - len(strings.TrimRight(before, "*"))
		wrapped = wrapped && stars%2 == 1
	}
	if wrapped {
		input.ReplaceText(start-l, end+r, sel).Focus().SetTextSelection(start-l, end-l)
		return
	}
	if strings.HasSuffix(left, "\n") {
		if start > 0 && runes[start-1] != '\n' {
			left = "\n" + left
		}
		if end < len(runes) && runes[end] != '\n' {
			right += "\n"
		}
	}
	l = len(left)
	input.ReplaceText(start, end, left+sel+right).Focus()
	if left == "[" && start != end {
		input.SetTextSelection(end+l+2, end+l+r-1)
	} else {
		input.SetTextSelection(start+l, end+l)
	}
}

// The button lives in the existing action row. The editor stays mounted
// while formatting so IME, selection, history and send shortcuts still work.
func (a *App) markdownTools(c *ui.Context, input ui.Element, draft *string) func() {
	open := ui.Local(input, "markdown-tools", func() bool { return false })
	for _, f := range markdownFormats {
		if f.shortcut != 0 && input.Shortcut(ui.Cmd, f.shortcut) {
			formatDraft(input, *draft, f)
		}
	}
	if *open {
		t := c.Theme()
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(2).Wrap().Children(func() {
			for _, f := range markdownFormats {
				btn := ui.ButtonBase(c).Size(28, 24).Radius(5).Center().Label(f.name).Tooltip(f.name)
				if f.shortcut != 0 {
					btn.KeyShortcuts(ui.Cmd, f.shortcut).Tooltip(f.name + "  ⌘" + f.glyph)
				}
				if btn.Hovered() {
					btn.Background(t.SurfaceHover)
				}
				btn.Children(func() {
					if f.left == "[" {
						ui.Icon(c, markdownLinkMark).Size(14, 14).TextColor(t.Text)
						return
					}
					label := ui.Text(c, f.glyph).FontSize(13).TextColor(t.Text)
					switch f.left {
					case "**":
						label.Bold()
					case "*":
						label.Italic()
					case "~~":
						label.Strikethrough()
					default:
						label.Font("monospace").FontSize(11.5)
					}
				})
				if btn.Clicked() {
					formatDraft(input, *draft, f)
				}
			}
		})
	}
	return func() {
		color := c.Theme().TextMuted
		if *open {
			color = c.Theme().Accent
		}
		if a.headerGlyph(c, markdownMark, "Markdown 格式", color, *open).Clicked() {
			*open = !*open
			input.Focus()
			c.Invalidate()
		}
	}
}
