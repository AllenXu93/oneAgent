package view

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown/parser"
)

// Avoid allocating a per-byte style index for a pasted log or file.
const draftStyleLimit = 256 << 10

// Keep Markdown as the native editor value. Only the list glyph is painted
// separately, so selections, clipboard, undo and send all use source offsets.
type draftMarkdown struct {
	text               string
	accent, muted, ink ui.Color
	ranges             []ui.TextRange
	items              []draftItem
	verbatim           map[int]bool
	lastFence          int
	lines              ui.TextLines
	scroll             ui.ScrollState
	newline            bool
}

type draftItem struct {
	line, start, end int
	quote, step      int
	indent, mark     string
}

// Quote prefix, indentation, list marker, separator and optional task box.
var draftPrefix = regexp.MustCompile(`^((?:[ \t]*> ?)*)([ \t]*)(?:([-+*]|[0-9]{1,9}[.)])([ \t]+)(\[[ xX]\][ \t]+)?)?`)

func (m *draftMarkdown) parse(text string, t *ui.Theme) {
	if m.text == text && m.accent == t.Accent && m.muted == t.TextMuted && m.ink == t.Text {
		return
	}
	m.text, m.accent, m.muted, m.ink = text, t.Accent, t.TextMuted, t.Text
	m.lastFence = -1
	m.ranges = m.ranges[:0]
	clear(m.items)
	m.items = m.items[:0]
	clear(m.verbatim)
	if text == "" || len(text) > draftStyleLimit {
		return
	}
	// Parser spans are bytes, TextArea selections and styles count runes.
	offsets := make([]int, len(text)+1)
	n := 0
	for i := range text {
		offsets[i] = n
		n++
	}
	offsets[len(text)] = n
	style := func(start, end, weight int, color ui.Color) {
		if end > start {
			m.ranges = append(m.ranges, ui.TextRange{Start: offsets[start], End: offsets[end], Weight: weight, Color: color})
		}
	}
	doc := parser.Parse(text)
	for i := 1; i < doc.Len(); i++ {
		b := doc.Block(i)
		switch b.Kind {
		case parser.CodeBlock, parser.HTMLBlock, parser.MathBlock, parser.ThematicBreak:
			if b.Kind == parser.CodeBlock && b.Fenced {
				m.lastFence = b.Start
			}
			if m.verbatim == nil {
				m.verbatim = make(map[int]bool)
			}
			start := strings.LastIndexByte(text[:b.Start], '\n') + 1
			m.verbatim[start] = true
			for j := b.Start; j < b.End; j++ {
				if text[j] == '\n' {
					m.verbatim[j+1] = true
				}
			}
			style(b.Start, b.End, 0, t.Accent)
		case parser.TableRow:
			if b.Header {
				style(b.Start, b.End, 600, t.Text)
			}
		case parser.Heading:
			style(b.Start, b.End, 700, t.Text)
		case parser.Quote:
			style(b.Start, b.End, 0, t.TextMuted)
		}
		for _, in := range doc.Inlines(i) {
			switch in.Kind {
			case parser.Strong:
				style(in.Start, in.End, 700, ui.Color{})
				if in.End-in.Start >= 4 {
					style(in.Start, in.Start+2, 400, t.TextMuted)
					style(in.End-2, in.End, 400, t.TextMuted)
				}
			case parser.Emphasis:
				// TextArea supports weight and colour. Keep delimiters editable.
				style(in.Start, in.End, 500, t.Accent)
			case parser.Strikethrough:
				style(in.Start, in.End, 0, t.TextMuted)
			case parser.Link, parser.Image, parser.Code, parser.Math, parser.FootnoteRef:
				style(in.Start, in.End, 0, t.Accent)
			}
		}
	}
	// A bare marker followed by a space starts an item even while the parser
	// still treats that unfinished line as part of the previous paragraph.
	start, line := 0, 0
	for s := range strings.SplitSeq(text, "\n") {
		if !m.verbatim[start] {
			p := draftPrefix.FindStringSubmatch(s)
			if p[3] != "" {
				pos := start + len(p[1]) + len(p[2])
				m.items = append(m.items, draftItem{
					line: line, start: offsets[start], end: offsets[start+len(s)],
					quote: len(p[1]), step: len(p[3]) + 1, indent: s[:pos-start], mark: p[3],
				})
				if p[5] != "" {
					box := pos + len(p[3]) + len(p[4])
					style(box, box+3, 600, t.Accent)
					if p[5][1] != ' ' {
						style(box+3, start+len(s), 0, t.TextMuted)
					}
				}
				if len(p[3]) == 1 {
					// Zero alpha means "inherit" to TextRanges.
					style(pos, pos+1, 0, ui.Color{A: 1})
				} else {
					style(pos, pos+len(p[3]), 600, t.Accent)
				}
			}
		}
		start += len(s) + 1
		line++
	}
}

// Shift+Enter is first processed by the native editor. Only continue a prefix
// on that keystroke, never on paste, IME commit or a restored draft.
func (m *draftMarkdown) continueLine(input ui.Element, at int) {
	r := []rune(m.text)
	if at < 1 || at > len(r) || r[at-1] != '\n' {
		return
	}
	prev := string(r[:at-1])
	start := strings.LastIndexByte(prev, '\n') + 1
	line := prev[start:]
	if m.verbatim[start] {
		// Complete a newly opened fence only at the end of the draft.
		if at == len(r) && m.lastFence == start && (strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~")) {
			fence := line[:len(line)-len(strings.TrimLeft(line, line[:1]))]
			input.ReplaceText(at, at, "\n"+fence).SetTextSelection(at, at)
		}
		return
	}
	p := draftPrefix.FindStringSubmatch(line)
	if p[3] == "" && p[1] == "" {
		return
	}
	if strings.TrimSpace(line[len(p[0]):]) == "" && (at == len(r) || r[at] == '\n') {
		// Leave the surrounding quote when ending a list inside it.
		keep := p[1]
		if p[3] == "" {
			keep = keep[:strings.LastIndexByte(keep, '>')]
		}
		input.ReplaceText(at-1-utf8.RuneCountInString(line), at, keep)
		return
	}
	marker := p[3]
	if len(marker) > 1 {
		number, _ := strconv.Atoi(marker[:len(marker)-1])
		next := strconv.Itoa(number + 1)
		if len(next) > 9 {
			return
		}
		if zeros := len(marker) - 1 - len(next); zeros > 0 {
			next = strings.Repeat("0", zeros) + next
		}
		marker = next + marker[len(marker)-1:]
	}
	prefix := p[1] + p[2] + marker + p[4]
	if p[5] != "" {
		prefix += "[ ] "
	}
	input.ReplaceText(at, at, prefix)
}

func (m *draftMarkdown) indent(input ui.Element, at int) {
	i := sort.Search(len(m.items), func(i int) bool { return m.items[i].end >= at })
	if i == len(m.items) || at < m.items[i].start {
		return
	}
	item := m.items[i]
	pos := item.start + item.quote
	// Use the parent marker's width so ordered lists nest correctly too.
	step := item.step
	if i > 0 {
		parent := m.items[i-1]
		if parent.quote == item.quote && len(parent.indent) <= len(item.indent) {
			step = parent.step
		}
	}
	if input.Shortcut(0, ui.KeyTab) {
		input.ReplaceText(pos, pos, strings.Repeat(" ", step)).SetTextSelection(at+step, at+step)
	} else if n := len(item.indent) - item.quote; n > 0 && input.Shortcut(ui.Shift, ui.KeyTab) {
		count := min(step, n)
		caret := max(pos, at-count)
		input.ReplaceText(pos, pos+count, "").SetTextSelection(caret, caret)
	}
}

func (a *App) markdownInput(c *ui.Context, input ui.Element, draft *string) {
	markdownShortcuts(input, *draft)
	m := ui.Local(input, "markdown-input", func() draftMarkdown { return draftMarkdown{} })
	input.ObserveInput(func(ev ui.InputEvent) {
		if ev.Kind == ui.InputKeyDown {
			m.newline = ev.Key == ui.KeyEnter && ev.Mods == ui.Shift
		}
	})
	newline := m.newline
	m.newline = false
	t := c.Theme()
	m.parse(*draft, t)
	if input.Focused() && !input.Composing() {
		if start, end := input.TextSelection(); start == end {
			if newline && input.Changed() && len(m.text) <= draftStyleLimit {
				m.continueLine(input, start)
				m.parse(*draft, t)
				start, _ = input.TextSelection()
			}
			// Leave Tab to the command menu while completing a skill.
			if _, _, typing := slashSpan(*draft); !typing || a.slash.dismissed {
				m.indent(input, start)
			}
		}
		m.parse(*draft, t)
	}
	input.TextRanges(m.ranges...)
	input.TrackLines(&m.lines).TrackScroll(&m.scroll)
	if len(m.items) == 0 {
		return
	}
	font, size := t.Font, t.FontSize
	if a.display.Appearance.Monospace {
		font = "monospace"
	}
	if s := a.display.Appearance.FontSize; s >= 12 && s <= 20 {
		size = s
	}
	input.DrawOver(func(p *ui.Painter, r ui.Rect) {
		p.Clip(r, 0, func() {
			first := m.lines.At(max(0, m.scroll.Y-composerTextPad))
			i := sort.Search(len(m.items), func(i int) bool { return m.items[i].line >= first })
			for _, b := range m.items[i:] {
				y := r.Y + composerTextPad + m.lines.Top(b.line) - m.scroll.Y
				if y > r.Y+r.H {
					break
				}
				if len(b.mark) != 1 || y+size*2 < r.Y {
					continue
				}
				w, h := p.MeasureText(0, ui.Span{Text: b.mark, Font: font, Size: size})
				width, _ := p.MeasureText(0, ui.Span{Text: b.indent + b.mark, Font: font, Size: size})
				d := size * 0.34
				p.Fill(ui.Rect{X: r.X + composerTextPad + width - (w+d)/2, Y: y + (h-d)/2, W: d, H: d}, t.Text, d/2)
			}
		})
	})
}
