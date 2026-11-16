package view

import (
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// themeColors is one appearance of a palette: the canvas, the raised and
// tinted surfaces, and the accent used for state and selection.
type themeColors struct {
	bg, surface, hover, pressed, border ui.Color
	text, muted                         ui.Color
	accent, accentHover, accentPressed  ui.Color
	accentText                          ui.Color
	success, warning, danger            ui.Color
	selection, focus, scrollbar         ui.Color
	// The window is a stack of planes rather than one color with borders:
	// the pane behind the conversation, the sidebar beside it, the list of
	// sessions inside the sidebar, and the input that answers. Each is its
	// own shade, so a region is recognized by its fill before its edges are
	// read. The fills stay near white: the planes separate by tint and by
	// the space between them, not by weight.
	canvas, sidebar, list, input ui.Color
	// bubble is the sheet behind an agent message, a shade off the pane so
	// the answer reads as a card without drawing a border around it.
	bubble ui.Color
}

type palette struct {
	light, dark themeColors
	// alwaysDark and alwaysLight fix an appearance whatever the system
	// appearance is, so choosing one is enough to get that window.
	alwaysDark  bool
	alwaysLight bool
}

// defaultPalette is used until the window has a choice of its own.
const defaultPalette = "enconvo"

// themeFor picks the palette named, falling back to the default for an empty
// or unknown name.
func themeFor(name string, base *ui.Theme) *ui.Theme {
	p, ok := palettes[name]
	if !ok {
		p = palettes[defaultPalette]
	}
	return p.theme(base)
}

// colorsFor returns the palette a window is drawing with. The theme has no
// field for the extra planes, so views ask for them here.
func colorsFor(name string, dark bool) themeColors {
	p, ok := palettes[name]
	if !ok {
		p = palettes[defaultPalette]
	}
	if p.alwaysDark {
		return p.dark
	}
	if p.alwaysLight {
		return p.light
	}
	if dark {
		return p.dark
	}
	return p.light
}

// normalizePalette turns an unknown saved name into the default, so a palette
// removed in a later version cannot leave the window without colors.
func normalizePalette(name string) string {
	if _, ok := palettes[name]; ok {
		return name
	}
	return defaultPalette
}

// appearanceLabel names the two appearances in the window's language.
func appearanceLabel(name string) string {
	if name == "enconvo-dark" {
		return "深色"
	}
	return "浅色"
}

// enconvoLight is the window's light appearance: near-white planes, ink that
// is soft gray rather than black, and the same ink for anything that acts so
// no control draws attention away from the conversation.
var enconvoLight = themeColors{
	bg: ui.Hex("#FFFFFF"), surface: ui.Hex("#FFFFFF"),
	hover: ui.Hex("#F2F3F6"), pressed: ui.Hex("#E8E9ED"),
	border: ui.Hex("#E9EAED"), text: ui.Hex("#333333"), muted: ui.Hex("#7C7F87"),
	accent: ui.Hex("#333333"), accentHover: ui.Hex("#1F1F1F"), accentPressed: ui.Hex("#000000"),
	accentText: ui.Hex("#FFFFFF"),
	success:    ui.Hex("#29AC42"), warning: ui.Hex("#E58A12"), danger: ui.Hex("#F03B3B"),
	selection: ui.RGBA(51, 51, 51, 0.12), focus: ui.RGBA(51, 51, 51, 0.30),
	scrollbar: ui.RGBA(51, 51, 51, 0.16),
	canvas:    ui.Hex("#FFFFFF"), sidebar: ui.Hex("#F6F7F8"),
	list: ui.Hex("#F6F7F8"), input: ui.Hex("#FFFFFF"),
	bubble: ui.Hex("#F5F6F9"),
}

// enconvoDark is the same language at night: near-black panes, a step for
// each raised surface, and the ink lifted to stay legible.
var enconvoDark = themeColors{
	bg: ui.Hex("#1C1C1E"), surface: ui.Hex("#232429"),
	hover: ui.Hex("#2E3035"), pressed: ui.Hex("#3A3C42"),
	border: ui.Hex("#3A3C42"), text: ui.Hex("#F2F2F2"), muted: ui.Hex("#8E929B"),
	accent: ui.Hex("#F2F2F2"), accentHover: ui.Hex("#FFFFFF"), accentPressed: ui.Hex("#D9D9D9"),
	accentText: ui.Hex("#1C1C1E"),
	success:    ui.Hex("#79FF92"), warning: ui.Hex("#FFA02C"), danger: ui.Hex("#FF5A61"),
	selection: ui.RGBA(255, 255, 255, 0.18), focus: ui.RGBA(255, 255, 255, 0.35),
	scrollbar: ui.RGBA(255, 255, 255, 0.16),
	canvas:    ui.Hex("#1C1C1E"), sidebar: ui.Hex("#151517"),
	list: ui.Hex("#151517"), input: ui.Hex("#232429"),
	bubble: ui.Hex("#2E2E2E"),
}

// palettes holds the window's two appearances. Each is chosen outright rather
// than following the system, so switching one never depends on the desktop.
var palettes = map[string]palette{
	"enconvo":      {alwaysLight: true, light: enconvoLight, dark: enconvoDark},
	"enconvo-dark": {alwaysDark: true, light: enconvoDark, dark: enconvoDark},
}

// theme applies the palette. The system's light/dark appearance still decides
// which half of it the window uses.
func (p palette) theme(base *ui.Theme) *ui.Theme {
	t := *base
	// One step more room than the system default, and a larger base size:
	// every control and label grows with them, so the window breathes as a
	// whole rather than only where this package sets a padding.
	t.Radius = 10
	t.Spacing = base.Spacing + 1.5
	t.FontSize = 14
	// The client this window answers to sets its interface in the system's
	// own sans; text at 14 reads like a chat rather than a console.
	t.Font = "system-ui"

	dark := base.Dark
	if p.alwaysDark {
		dark = true
	}
	if p.alwaysLight {
		dark = false
	}
	c := p.light
	if dark {
		c = p.dark
	}
	t.Dark = dark
	t.Background = c.canvas
	t.Surface = c.surface
	t.SurfaceHover = c.hover
	t.SurfacePressed = c.pressed
	t.Border = c.border
	t.Text = c.text
	t.TextMuted = c.muted
	t.Accent = c.accent
	t.AccentHover = c.accentHover
	t.AccentPressed = c.accentPressed
	t.AccentText = c.accentText
	t.Selection = c.selection
	t.Focus = c.focus
	t.Scrollbar = c.scrollbar
	t.Success = c.success
	t.Warning = c.warning
	t.Danger = c.danger
	return &t
}

// markdownTheme keeps prose a size above the default and opens the leading a
// little: long agent replies are the main reading surface of this window.
func markdownTheme(t *ui.Theme) *markdown.Theme {
	th := markdown.DefaultTheme(t)
	th.FontSize = 14
	th.LineHeight = 1.62
	th.BlockSpacing = 0.72
	th.CodeBlockRadius = 8
	return th
}
