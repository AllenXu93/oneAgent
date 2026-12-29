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
	accentText, action                  ui.Color
	success, warning, danger            ui.Color
	selection, focus, scrollbar         ui.Color
	// The window is a stack of planes rather than one color with borders:
	// the pane behind the conversation, the sidebar beside it, the list of
	// sessions inside the sidebar, and the input that answers. Each is its
	// own shade, so a region is recognized by its fill before its edges are
	// read. The fills stay near white: the planes separate by tint and by
	// the space between them, not by weight.
	canvas, sidebar, list, input                                     ui.Color
	bubble, chatLink, chatHeading                                    ui.Color
	paperBack, paperShadow, deskTop, deskMiddle, deskBottom, fileInk ui.Color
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
const paperPalette = "paper"

// autoPalette is enconvo without a fixed appearance: the system's light or
// dark decides, so the window follows the desktop as it changes.
const autoPalette = "enconvo-auto"

// bubblePrefs is the source capability behind the 用户气泡 setting; a source
// without it just keeps the default tint.
type bubblePrefs interface {
	BubbleStyle() string
	SetBubbleStyle(string) error
}

// headerPrefs is the source capability behind the toolbar's auto-hide
// choice; a source without it keeps the toolbar always shown.
type headerPrefs interface {
	HeaderAutoHide() bool
	SetHeaderAutoHide(bool) error
}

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

// appearanceLabel names the appearances in the window's language.
func appearanceLabel(name string) string {
	if name == paperPalette {
		return "纸笺"
	}
	if name == "enconvo-dark" {
		return "深色"
	}
	if name == autoPalette {
		return "跟随系统"
	}
	return "浅色"
}

// enconvoLight is the window's light appearance: near-white planes, ink that
// is soft gray, and a restrained accent for selection and sending.
var enconvoLight = themeColors{
	bg: ui.Hex("#FFFFFF"), surface: ui.Hex("#FFFFFF"),
	hover: ui.Hex("#F2F3F6"), pressed: ui.Hex("#E8E9ED"),
	border: ui.Hex("#E2E5E9"), text: ui.Hex("#24292F"), muted: ui.Hex("#58616E"),
	accent: ui.Hex("#24292F"), accentHover: ui.Hex("#1F1F1F"), accentPressed: ui.Hex("#000000"),
	accentText: ui.Hex("#FFFFFF"), action: ui.Hex("#126B64"),
	success: ui.Hex("#29AC42"), warning: ui.Hex("#A76208"), danger: ui.Hex("#BD3342"),
	selection: ui.RGBA(51, 51, 51, 0.12), focus: ui.RGBA(51, 51, 51, 0.30),
	scrollbar: ui.RGBA(51, 51, 51, 0.16),
	canvas:    ui.Hex("#FFFFFF"), sidebar: ui.Hex("#F2F4F6"),
	list: ui.Hex("#F2F4F6"), input: ui.Hex("#FFFFFF"),
	bubble: ui.Hex("#ECF2F9"), chatLink: ui.Hex("#244E9D"), chatHeading: ui.Hex("#24605D"),
}

// enconvoDark is the same language at night: near-black panes, a step for
// each raised surface, and the ink lifted to stay legible.
var enconvoDark = themeColors{
	bg: ui.Hex("#17181B"), surface: ui.Hex("#26282D"),
	hover: ui.Hex("#2E3035"), pressed: ui.Hex("#35383E"),
	border: ui.Hex("#35383E"), text: ui.Hex("#F2F2F2"), muted: ui.Hex("#AAAFB9"),
	accent: ui.Hex("#F2F2F2"), accentHover: ui.Hex("#FFFFFF"), accentPressed: ui.Hex("#D9D9D9"),
	accentText: ui.Hex("#17181B"), action: ui.Hex("#78D4C4"),
	success: ui.Hex("#6FD595"), warning: ui.Hex("#F6BB65"), danger: ui.Hex("#FF8489"),
	selection: ui.RGBA(255, 255, 255, 0.18), focus: ui.RGBA(255, 255, 255, 0.35),
	scrollbar: ui.RGBA(255, 255, 255, 0.16),
	canvas:    ui.Hex("#17181B"), sidebar: ui.Hex("#202125"),
	list: ui.Hex("#202125"), input: ui.Hex("#26282D"),
	bubble: ui.Hex("#253449"), chatLink: ui.Hex("#A8CCFF"), chatHeading: ui.Hex("#83C9C0"),
}

var paperLight = themeColors{
	bg: ui.Hex("#FCF4E7"), surface: ui.Hex("#FCF4E7"),
	hover: ui.Hex("#F2E8DA"), pressed: ui.Hex("#E9DDCF"),
	border: ui.Hex("#E2D6C7"), text: ui.Hex("#261E1A"), muted: ui.Hex("#695C51"),
	accent: ui.Hex("#3A2C24"), accentHover: ui.Hex("#533A32"), accentPressed: ui.Hex("#271D18"),
	accentText: ui.Hex("#FFF8EC"), action: ui.Hex("#8D3152"),
	success: ui.Hex("#34744A"), warning: ui.Hex("#885322"), danger: ui.Hex("#A63D46"),
	selection: ui.RGBA(127, 72, 84, 0.18), focus: ui.RGBA(127, 72, 84, 0.54),
	scrollbar: ui.RGBA(94, 68, 53, 0.38),
	canvas:    ui.Hex("#FAECD7"), sidebar: ui.Hex("#EFE8DE"), list: ui.Hex("#EFE8DE"),
	input: ui.Hex("#FCF4E7"), bubble: ui.Hex("#FBF1E3"),
	paperBack: ui.Hex("#F3E3D0"), paperShadow: ui.RGBA(106, 63, 44, 0.21),
	deskTop: ui.Hex("#F3B49D"), deskMiddle: ui.Hex("#F5CEC1"), deskBottom: ui.Hex("#FAECD7"),
	fileInk: ui.Hex("#8D3152"),
}

var palettes = map[string]palette{
	"enconvo":      {alwaysLight: true, light: enconvoLight, dark: enconvoDark},
	"enconvo-dark": {alwaysDark: true, light: enconvoDark, dark: enconvoDark},
	autoPalette:    {light: enconvoLight, dark: enconvoDark},
	paperPalette:   {alwaysLight: true, light: paperLight},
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
	th.FontSize = 14.5
	th.LineHeight = 1.56
	th.BlockSpacing = 0.72
	th.CodeBlockRadius = 8
	return th
}
