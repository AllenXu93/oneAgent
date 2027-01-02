package view

import (
	"sort"
	"strings"

	"github.com/egoist/mygo/ui"
)

// pickOption is one row in a select's panel.
type pickOption struct {
	label    string
	value    string
	note     string
	tip      string
	checked  bool
	disabled bool
	// engine is the real engine ID whose icon heads the row, when the row
	// chooses an agent. It is never a composite value such as a session key.
	engine string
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
	// large is the input area's explicit size: the trigger is tall enough to
	// be a real button, and the panel's rows match it. Every other select
	// keeps the compact form.
	large      bool
	borderless bool
	// engine is the real engine ID whose icon heads the trigger, when the
	// trigger chooses an agent.
	engine   string
	sections []pickSection
	actions  []pickAction
}

// pickChip is the window's one select trigger: a bordered value and a chevron
// whose choices open in a panel sized to its text, not to a menu's fixed
// minimum. A model list can be searched.
func (a *App) pickChip(c *ui.Context, id, label, tip string, spec pickSpec, pick func(string)) {
	t := c.Theme()
	labelSize, arrowSize := float32(10.5), float32(7)
	var chip ui.Element
	if spec.large {
		// Keep the hit area even when adjacent values share one toolbar.
		chip = ui.ButtonBase(c).Shrink(1).Gap(5).AlignItems(ui.Center).Height(32).Padding(0, 8).Radius(7).Border(1, t.Border).Background(t.Surface).Tooltip(tip)
		if spec.borderless {
			chip.Border(0, t.Surface).Padding(0, 5)
		}
		labelSize, arrowSize = 13, 9
		if a.composerPaneWidth(c) < 620 {
			chip.Padding(0, 5).Gap(3)
			arrowSize = 9
		}
	} else {
		inset := float32(8)
		if spec.compact {
			labelSize, arrowSize, inset = 12, 9, 6
		}
		chip = ui.ButtonBase(c).Shrink(1).Gap(3).AlignItems(ui.Center).Padding(3, inset).Radius(7).
			Border(1, t.Border).Background(t.Surface).Tooltip(tip)
	}
	chip.Role(ui.RoleButton).Expanded(a.pickOpen == id)
	if spec.large {
		chip.Label(tip + " · " + label)
	} else {
		chip.Label(label)
	}
	if (id == "model" || id == "new-model") && a.pickOpen == "" && a.lightbox == nil && a.results.preview == nil && !a.toolbox.dialog {
		chip.KeyShortcuts(ui.Cmd|ui.Shift, ui.KeyM)
		c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyM, func() {
			a.pickOpen, a.pickQuery, a.pickIndex, a.pickReveal = id, "", 0, -1
			a.invalidate()
		})
	}
	labelMax := float32(180)
	if spec.triggerMax > 0 {
		labelMax = spec.triggerMax
		chip.Shrink(1).MinWidth(28)
		if spec.large && spec.engine != "" && strings.HasPrefix(label, "CLI · ") {
			chip.Shrink(0)
		}
	}
	if chip.Hovered() || a.pickOpen == id {
		chip.Background(t.SurfaceHover)
	}
	chip.Children(func() {
		if spec.large && spec.engine != "" {
			engineAvatar(c, spec.engine, 17)
		}
		text := ui.Text(c, label).FontSize(labelSize).TextColor(t.TextMuted).SingleLine().MaxWidth(labelMax)
		if id == "quota-machine" {
			text.TruncateMiddle().Tooltip(label)
		}
		if spec.large {
			// A narrow pane shortens the value; the full one stays a hover away.
			text.Tooltip(label)
		}
		if spec.triggerMax > 0 {
			text.Shrink(1).MinWidth(0)
		}
		ui.Icon(c, chevronDownMark).Size(arrowSize, arrowSize).TextColor(t.TextMuted).Shrink(0)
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
	if open {
		a.pickReturn = id
	} else if a.pickReturn == id {
		a.pickReturn = ""
		if a.pickOpen == "" {
			trigger.Focus()
		}
	}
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
				actSize := float32(11.5)
				if spec.large {
					el.Padding(8, 10).Radius(7)
					actSize = 13
				}
				if el.Hovered() {
					el.Background(tint(t.Text, 0.055))
				}
				el.Children(func() {
					ui.Text(c, act.label).FontSize(actSize).TextColor(t.TextMuted)
				})
				if el.Clicked() {
					act.run()
					*open = false
				}
			}
		})
	})
}

// pickListHeight is how tall a panel's rows may grow. A panel opens against
// the composer at the window's bottom, so the rows have to leave room for the
// panel's own padding, a possible search field and the actions below them.
// 280 points shows a long model or session list without towering over the
// window; shorter windows shrink it so the last rows stay scrollable into
// view instead of hanging off the screen.
func pickListHeight(c *ui.Context) float32 {
	_, height := c.Size()
	return max(120, min(280, height-160))
}

func (a *App) pickerInput(c *ui.Context, placeholder string) ui.Element {
	t := c.Theme()
	// The field is a row so the magnifier can sit inside its
	// border; pressing anywhere in the row puts the caret in the
	// input, as a search field does.
	var input ui.Element
	row := ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).
		Padding(4, 8).Radius(7).Border(1, t.Border).
		Background(t.SurfaceHover)
	row.Children(func() {
		size := float32(10)
		if a.pickOpen == "switch-session" {
			row.Height(38).Padding(4, 11).Gap(9).Radius(9)
			size = 15
		}
		ui.Icon(c, searchMark).Size(size, size).TextColor(t.TextMuted)
		input = ui.TextInput(c, &a.pickQuery).Grow(1).MinWidth(0).
			Padding(0, 0).Border(0, t.SurfaceHover).
			Background(t.SurfaceHover).
			Placeholder(placeholder).AutoFocus()
		if a.pickOpen == "switch-session" && a.pickQuery != "" && iconAction(c, xMark, "清空搜索", "清空搜索").Size(22, 22).Clicked() {
			a.pickQuery = ""
			input.Focus()
			a.invalidate()
		}
	})
	if row.Clicked() {
		input.Focus()
	}
	return input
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
		field := a.pickerInput(c, spec.placeholder)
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
				if len(options) > 0 && !options[a.pickIndex].disabled {
					pick(options[a.pickIndex].value)
				}
				return true
			}
			return false
		})
		ui.Row(c).Height(3)
	}

	labelSize, noteSize, checkSize, titleSize := float32(11.5), float32(9.5), float32(9), float32(9.5)
	if spec.large {
		labelSize, noteSize, checkSize, titleSize = 13, 11, 11, 11.5
	}
	row := 0
	// A long catalog scrolls under the search field, and a CLI menu that
	// lists linked sessions is just as long without a search field. Bound
	// every list by the room the window leaves for the panel: a menu taller
	// than that would put its own rows, or the actions under them, out of
	// reach. Short menus stay their natural height; the cap only bites when
	// the content is taller.
	list := ui.Scroll(c).Role(ui.RoleListBox).FillWidth().MaxHeight(pickListHeight(c))
	list.Children(func() {
		ui.Column(c).FillWidth().Gap(1).Children(func() {
			for si, sec := range sections {
				if si > 0 {
					ui.Row(c).FillWidth().Height(1).Background(t.Border).Margin(4, 3)
				}
				if sec.title != "" {
					ui.Text(c, sec.title).FontSize(titleSize).FontWeight(600).
						TextColor(t.TextMuted).Padding(5, 8, 2, 8)
				}
				for _, opt := range sec.options {
					highlight := opt.checked
					if spec.search && row == a.pickIndex {
						highlight = true
					}
					el := ui.ButtonBase(c).Role(ui.RoleOption).Label(opt.label).AccessSelected(opt.checked).Disabled(opt.disabled).FillWidth().Gap(6).AlignItems(ui.Center).
						Padding(5, 8).Radius(6)
					if spec.large {
						el.Gap(8).Height(34).Padding(0, 10).Radius(7)
					}
					if spec.multi {
						el.Role(ui.RoleCheckBox).Label(opt.label).Checked(opt.checked)
					}
					if spec.search && row == a.pickReveal {
						el.ScrollIntoView()
					}
					if !opt.disabled && (el.Hovered() || highlight) {
						el.Background(tint(t.Text, 0.055))
					}
					el.Children(func() {
						if spec.large && opt.engine != "" {
							engineAvatar(c, opt.engine, 17)
						}
						fg := t.Text
						if opt.disabled {
							fg = t.TextMuted
						}
						ui.Text(c, opt.label).FontSize(labelSize).TextColor(fg).
							SingleLine().Grow(1).Tooltip(opt.tip)
						if opt.note != "" {
							ui.Text(c, opt.note).FontSize(noteSize).TextColor(t.TextMuted).
								SingleLine()
						}
						if opt.checked {
							ui.Icon(c, checkMark).Size(checkSize, checkSize).TextColor(t.Text)
						} else {
							ui.Row(c).Width(checkSize)
						}
					})
					if !opt.disabled && el.Clicked() {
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
	labelSize, noteSize, titleSize, rowPad := float32(11.5), float32(9.5), float32(9.5), float32(52)
	if spec.large {
		labelSize, noteSize, titleSize, rowPad = 13, 11, 11.5, 64
	}
	for _, sec := range sections {
		w = max(w, measure(sec.title, titleSize)+16)
		for _, opt := range sec.options {
			line := measure(opt.label, labelSize) + rowPad
			if spec.large && opt.engine != "" {
				line += 23
			}
			if opt.note != "" {
				line += measure(opt.note, noteSize) + 6
			}
			w = max(w, line)
		}
	}
	for _, act := range spec.actions {
		w = max(w, measure(act.label, labelSize)+rowPad)
	}
	if spec.search {
		w = max(w, 220)
	}
	if spec.max > 0 {
		w = min(w, spec.max)
	}
	return w
}
