package view

import (
	"sort"
	"strings"

	"github.com/egoist/mygo/ui"
)

// pickOption is one row in a select's panel.
type pickOption struct {
	label   string
	value   string
	note    string
	tip     string
	checked bool
}

// pickSection groups rows under a small title. A select without a title still
// uses one section, so every select has the same shape.
type pickSection struct {
	title   string
	options []pickOption
}

// pickAction is a row that does something rather than choosing a value, such
// as opening the directory editor.
type pickAction struct {
	label string
	run   func()
}

// pickSpec describes the panel behind a select trigger. min and max bound the
// panel's width; between them it is as wide as its longest label needs.
// search adds a field that filters the rows as the user types.
type pickSpec struct {
	search bool
	// multi keeps the panel open while values toggle, so choosing several at
	// once is one gesture. The caller's pick function toggles its own set.
	multi       bool
	placeholder string
	min, max    float32
	triggerMax  float32
	compact     bool
	sections    []pickSection
	actions     []pickAction
}

// pickChip is the window's one select trigger: a bordered value and a chevron
// whose choices open in a panel sized to its text, not to a menu's fixed
// minimum. A model list can be searched.
func (a *App) pickChip(c *ui.Context, id, label, tip string, spec pickSpec, pick func(string)) {
	t := c.Theme()
	inset := float32(8)
	if spec.compact {
		inset = 5
	}
	chip := ui.Row(c).Gap(3).AlignItems(ui.Center).Padding(3, inset).Radius(7).
		Border(1, t.Border).Background(t.Surface).Tooltip(tip)
	labelMax := float32(180)
	if spec.triggerMax > 0 {
		labelMax = spec.triggerMax
		chip.Shrink(1).MinWidth(28)
	}
	if chip.Hovered() {
		chip.Background(t.SurfaceHover)
	}
	chip.Children(func() {
		text := ui.Text(c, label).FontSize(10.5).TextColor(t.TextMuted).SingleLine().MaxWidth(labelMax)
		if spec.triggerMax > 0 {
			text.Shrink(1).MinWidth(0)
		}
		ui.Icon(c, chevronDownMark).Size(7, 7).TextColor(t.TextMuted).Shrink(0)
	})
	a.pickOpenOn(c, chip, id, spec, pick)
}

// pickOpenOn gives an existing trigger — a chip of another shape, a filter
// button — the same panel and toggle behavior.
func (a *App) pickOpenOn(c *ui.Context, trigger ui.Element, id string, spec pickSpec, pick func(string)) {
	if trigger.Clicked() {
		if a.pickOpen == id {
			a.pickOpen = ""
		} else {
			a.pickOpen, a.pickQuery, a.pickIndex, a.pickReveal = id, "", 0, -1
		}
	}
	open := a.pickOpen == id
	a.pickPanel(c, trigger, &open, spec, pick)
	if !open && a.pickOpen == id {
		a.pickOpen = ""
	}
}

// pickPanel draws an open select below its trigger. The panel's width comes
// from its labels, clamped to the spec's bounds, so "1 小时" makes a narrow
// panel and a model list a wider one.
func (a *App) pickPanel(c *ui.Context, anchor ui.Element, open *bool, spec pickSpec, pick func(string)) {
	if !*open {
		return
	}
	t := c.Theme()
	sections := pickSections(spec, a.pickQuery)
	width := pickWidth(c, spec, sections)

	ui.PopoverBase(c, anchor, open, func(panel ui.Element) {
		panel.Width(width).Padding(4).Gap(1).Radius(10).
			Background(t.Surface).Border(1, t.Border).
			Shadow(0, 6, 18, 0, ui.RGBA(0, 0, 0, 0.12))
		panel.Children(func() {
			a.pickChoiceList(c, spec, sections, func(value string) {
				if spec.multi {
					pick(value)
					return
				}
				a.pickValue(value, pick)
				*open = false
			})
			if len(spec.actions) > 0 && len(sections) > 0 {
				ui.Row(c).FillWidth().Height(1).Background(t.Border).Margin(4, 3)
			}
			for _, act := range spec.actions {
				el := ui.Row(c).FillWidth().Padding(5, 8).Radius(6)
				if el.Hovered() {
					el.Background(tint(t.Text, 0.055))
				}
				el.Children(func() {
					ui.Text(c, act.label).FontSize(11.5).TextColor(t.TextMuted)
				})
				if el.Clicked() {
					act.run()
					*open = false
				}
			}
		})
	})
}

// pickChoiceList renders the searchable options inside the caller's panel.
func (a *App) pickChoiceList(c *ui.Context, spec pickSpec, sections []pickSection, pick func(string)) {
	t := c.Theme()
	options := pickOptions(sections)
	if spec.search {
		if a.pickIndexQuery != a.pickQuery {
			a.pickIndex, a.pickIndexQuery = 0, a.pickQuery
			a.pickReveal = 0
		}
		if a.pickIndex >= len(options) {
			a.pickIndex = len(options) - 1
		}
		if a.pickIndex < 0 {
			a.pickIndex = 0
		}
	}
	if spec.search {
		// The field is a row so the magnifier can sit inside its
		// border; pressing anywhere in the row puts the caret in the
		// input, as a search field does.
		var input ui.Element
		row := ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).
			Padding(4, 8).Radius(7).Border(1, t.Border).
			Background(t.SurfaceHover)
		row.Children(func() {
			ui.Icon(c, searchMark).Size(10, 10).TextColor(t.TextMuted)
			input = ui.TextInput(c, &a.pickQuery).Grow(1).MinWidth(0).
				Padding(0, 0).Border(0, t.SurfaceHover).
				Background(t.SurfaceHover).
				Placeholder(spec.placeholder).AutoFocus()
		})
		if row.Clicked() {
			input.Focus()
		}
		field := input
		field.OnTextKey(func(k ui.TextKey) bool {
			switch k.Key {
			case ui.KeyDown:
				if a.pickIndex < len(options)-1 {
					a.pickIndex++
					a.pickReveal = a.pickIndex
				}
				return len(options) > 0
			case ui.KeyUp:
				if a.pickIndex > 0 {
					a.pickIndex--
					a.pickReveal = a.pickIndex
				}
				return len(options) > 0
			case ui.KeyEnter:
				if len(options) > 0 {
					pick(options[a.pickIndex].value)
				}
				return true
			}
			return false
		})
		ui.Row(c).Height(3)
	}

	row := 0
	// A long catalog scrolls under the search field; without a bound,
	// a model list taller than the window would push the field — and
	// its rows — out of the panel's visible part.
	list := ui.Scroll(c).FillWidth()
	if spec.search || spec.multi {
		list.MaxHeight(280)
	}
	list.Children(func() {
		ui.Column(c).FillWidth().Gap(1).Children(func() {
			for si, sec := range sections {
				if si > 0 {
					ui.Row(c).FillWidth().Height(1).Background(t.Border).Margin(4, 3)
				}
				if sec.title != "" {
					ui.Text(c, sec.title).FontSize(9.5).FontWeight(600).
						TextColor(t.TextMuted).Padding(5, 8, 2, 8)
				}
				for _, opt := range sec.options {
					highlight := opt.checked
					if spec.search && row == a.pickIndex {
						highlight = true
					}
					el := ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).
						Padding(5, 8).Radius(6)
					if spec.multi {
						el.Role(ui.RoleCheckBox).Label(opt.label).Checked(opt.checked)
					}
					if spec.search && row == a.pickReveal {
						el.ScrollIntoView()
					}
					if el.Hovered() || highlight {
						el.Background(tint(t.Text, 0.055))
					}
					el.Children(func() {
						ui.Text(c, opt.label).FontSize(11.5).TextColor(t.Text).
							SingleLine().Grow(1).Tooltip(opt.tip)
						if opt.note != "" {
							ui.Text(c, opt.note).FontSize(9.5).TextColor(t.TextMuted).
								SingleLine()
						}
						if opt.checked {
							ui.Icon(c, checkMark).Size(9, 9).TextColor(t.Text)
						} else {
							ui.Row(c).Width(9)
						}
					})
					if el.Clicked() {
						pick(opt.value)
					}
					row++
				}
			}
			if len(options) == 0 && len(spec.actions) == 0 {
				ui.Text(c, "无匹配").FontSize(11).TextColor(t.TextMuted).Padding(5, 8)
			}
			// The reveal belongs to the pass that changed the
			// highlight; later frames leave the user's scrolling be.
			a.pickReveal = -1
		})
	})
}

// pickValue applies a choice and asks for the frame the trigger belongs to.
// The trigger was built before the panel, so the chip's label needs the
// repaint as much as the pane behind the popover.
func (a *App) pickValue(value string, pick func(string)) {
	a.pickOpen = ""
	pick(value)
	if a.win != nil {
		a.win.Invalidate()
	}
}

// pickSections filters a searchable select's rows, keeping the sections that
// still have a match. Substring matches sort before subsequence matches, so
// typing "son" puts claude-sonnet above an incidental match.
func pickSections(spec pickSpec, query string) []pickSection {
	query = strings.TrimSpace(query)
	if !spec.search || query == "" {
		return spec.sections
	}
	out := make([]pickSection, 0, len(spec.sections))
	for _, sec := range spec.sections {
		type ranked struct {
			opt   pickOption
			score int
			at    int
		}
		var kept []ranked
		for i, opt := range sec.options {
			haystack := opt.label + " " + opt.note
			if opt.tip != "" {
				haystack += " " + opt.tip
			}
			if score := fuzzyScore(query, haystack); score >= 0 {
				kept = append(kept, ranked{opt: opt, score: score, at: i})
			}
		}
		if len(kept) == 0 {
			continue
		}
		sort.SliceStable(kept, func(i, j int) bool {
			if kept[i].score != kept[j].score {
				return kept[i].score < kept[j].score
			}
			return kept[i].at < kept[j].at
		})
		opts := make([]pickOption, len(kept))
		for i, r := range kept {
			opts[i] = r.opt
		}
		out = append(out, pickSection{title: sec.title, options: opts})
	}
	return out
}

// fuzzyScore is -1 when the label does not match, 0 for a substring and 1 for
// the query's characters appearing in order.
func fuzzyScore(query, label string) int {
	q := []rune(strings.ToLower(strings.TrimSpace(query)))
	if len(q) == 0 {
		return 0
	}
	l := strings.ToLower(label)
	if strings.Contains(l, string(q)) {
		return 0
	}
	i := 0
	for _, r := range l {
		if r == q[i] {
			i++
			if i == len(q) {
				return 1
			}
		}
	}
	return -1
}

// pickOptions flattens the sections for the keyboard's highlight.
func pickOptions(sections []pickSection) []pickOption {
	var out []pickOption
	for _, sec := range sections {
		out = append(out, sec.options...)
	}
	return out
}

// pickWidth measures the panel's labels and clamps the result. The constants
// are the row's padding, the check mark and its gap, and the panel's own
// padding and border.
func pickWidth(c *ui.Context, spec pickSpec, sections []pickSection) float32 {
	w := spec.min
	measure := func(text string, size float32) float32 {
		if text == "" {
			return 0
		}
		tw, _ := c.MeasureText(0, ui.Span{Text: text, Size: size})
		return tw
	}
	for _, sec := range sections {
		w = max(w, measure(sec.title, 9.5)+16)
		for _, opt := range sec.options {
			line := measure(opt.label, 11.5) + 52
			if opt.note != "" {
				line += measure(opt.note, 9.5) + 6
			}
			w = max(w, line)
		}
	}
	for _, act := range spec.actions {
		w = max(w, measure(act.label, 11.5)+52)
	}
	if spec.search {
		w = max(w, 220)
	}
	if spec.max > 0 {
		w = min(w, spec.max)
	}
	return w
}
