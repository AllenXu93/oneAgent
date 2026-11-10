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
}

type palette struct {
	light, dark themeColors
}

// defaultPalette is used until the window has a choice of its own.
const defaultPalette = "mist"

// paletteOrder is how the settings menu lists the choices.
var paletteOrder = []string{"mist", "sky", "coral", "indigo"}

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

// paletteLabel is the palette's name in the window's language.
func paletteLabel(name string) string {
	switch name {
	case "mist":
		return "雾蓝"
	case "sky":
		return "天蓝"
	case "coral":
		return "珊瑚"
	case "indigo":
		return "靛蓝"
	default:
		return name
	}
}

var palettes = map[string]palette{
	// A cool blue-gray paper: the quietest of the set, and the easiest to
	// read for long transcripts.
	"mist": {
		light: themeColors{
			bg: ui.Hex("#F9FBFD"), surface: ui.Hex("#FFFFFF"),
			hover: ui.Hex("#E3EBF4"), pressed: ui.Hex("#D7E2EF"),
			border: ui.Hex("#D8E3EF"), text: ui.Hex("#1B2A3A"), muted: ui.Hex("#6B7E91"),
			accent: ui.Hex("#3579C9"), accentHover: ui.Hex("#2A69B4"), accentPressed: ui.Hex("#225997"),
			accentText: ui.Hex("#FFFFFF"),
			success:    ui.Hex("#2E9E6B"), warning: ui.Hex("#C4892B"), danger: ui.Hex("#D2544F"),
			selection: ui.RGBA(53, 121, 201, 0.15), focus: ui.RGBA(53, 121, 201, 0.45),
			scrollbar: ui.RGBA(27, 42, 58, 0.18),
			canvas:    ui.Hex("#F9FBFD"), sidebar: ui.Hex("#EDF2F8"),
			list: ui.Hex("#FFFFFF"), input: ui.Hex("#F1F6FD"),
		},
		dark: themeColors{
			bg: ui.Hex("#0F151C"), surface: ui.Hex("#151E27"),
			hover: ui.Hex("#27333F"), pressed: ui.Hex("#314050"),
			border: ui.Hex("#293540"), text: ui.Hex("#E7EEF5"), muted: ui.Hex("#93A3B3"),
			accent: ui.Hex("#5AA0E8"), accentHover: ui.Hex("#74B2F2"), accentPressed: ui.Hex("#4A8CD1"),
			accentText: ui.Hex("#0A1622"),
			success:    ui.Hex("#4CC98A"), warning: ui.Hex("#E8B75A"), danger: ui.Hex("#F07A7A"),
			selection: ui.RGBA(90, 160, 232, 0.20), focus: ui.RGBA(90, 160, 232, 0.48),
			scrollbar: ui.RGBA(200, 225, 245, 0.20),
			canvas:    ui.Hex("#090F15"), sidebar: ui.Hex("#111A23"),
			list: ui.Hex("#1B2530"), input: ui.Hex("#142433"),
		},
	},
	// A clearer, brighter blue: more daylight, slightly more energy.
	"sky": {
		light: themeColors{
			bg: ui.Hex("#F8FBFE"), surface: ui.Hex("#FFFFFF"),
			hover: ui.Hex("#DFEDF9"), pressed: ui.Hex("#D2E2F3"),
			border: ui.Hex("#D3E2F0"), text: ui.Hex("#16293D"), muted: ui.Hex("#64798D"),
			accent: ui.Hex("#1E86D6"), accentHover: ui.Hex("#1675BE"), accentPressed: ui.Hex("#12639F"),
			accentText: ui.Hex("#FFFFFF"),
			success:    ui.Hex("#2E9E6B"), warning: ui.Hex("#C4892B"), danger: ui.Hex("#D2544F"),
			selection: ui.RGBA(30, 134, 214, 0.15), focus: ui.RGBA(30, 134, 214, 0.45),
			scrollbar: ui.RGBA(22, 41, 61, 0.18),
			canvas:    ui.Hex("#F8FBFE"), sidebar: ui.Hex("#EAF3FB"),
			list: ui.Hex("#FFFFFF"), input: ui.Hex("#EFF6FE"),
		},
		dark: themeColors{
			bg: ui.Hex("#0D141B"), surface: ui.Hex("#131E28"),
			hover: ui.Hex("#243441"), pressed: ui.Hex("#2E4150"),
			border: ui.Hex("#253542"), text: ui.Hex("#E6F1FA"), muted: ui.Hex("#90A6B8"),
			accent: ui.Hex("#4FB0F5"), accentHover: ui.Hex("#6BC0FA"), accentPressed: ui.Hex("#3B9BE0"),
			accentText: ui.Hex("#04121D"),
			success:    ui.Hex("#4CC98A"), warning: ui.Hex("#E8B75A"), danger: ui.Hex("#F07A7A"),
			selection: ui.RGBA(79, 176, 245, 0.20), focus: ui.RGBA(79, 176, 245, 0.48),
			scrollbar: ui.RGBA(200, 230, 250, 0.20),
			canvas:    ui.Hex("#081119"), sidebar: ui.Hex("#0F1B25"),
			list: ui.Hex("#18242F"), input: ui.Hex("#102537"),
		},
	},
	// Warm paper and coral: the friendliest option, and the one that makes
	// the mint-free interface feel least like a developer tool.
	"coral": {
		light: themeColors{
			bg: ui.Hex("#FFFCFA"), surface: ui.Hex("#FFFFFF"),
			hover: ui.Hex("#F6E5DC"), pressed: ui.Hex("#EFD7CA"),
			border: ui.Hex("#EFDCD2"), text: ui.Hex("#3A241C"), muted: ui.Hex("#8A6F63"),
			accent: ui.Hex("#DD6039"), accentHover: ui.Hex("#C74F2A"), accentPressed: ui.Hex("#AE4425"),
			accentText: ui.Hex("#FFFFFF"),
			success:    ui.Hex("#2E9E6B"), warning: ui.Hex("#C4892B"), danger: ui.Hex("#C9453E"),
			selection: ui.RGBA(221, 96, 57, 0.15), focus: ui.RGBA(221, 96, 57, 0.45),
			scrollbar: ui.RGBA(58, 36, 28, 0.18),
			canvas:    ui.Hex("#FFFCFA"), sidebar: ui.Hex("#F8ECE6"),
			list: ui.Hex("#FFFFFF"), input: ui.Hex("#FDF3EE"),
		},
		dark: themeColors{
			bg: ui.Hex("#17110F"), surface: ui.Hex("#201714"),
			hover: ui.Hex("#33251F"), pressed: ui.Hex("#40302A"),
			border: ui.Hex("#3A2A25"), text: ui.Hex("#F6EAE4"), muted: ui.Hex("#B49B90"),
			accent: ui.Hex("#F0805C"), accentHover: ui.Hex("#F79A7B"), accentPressed: ui.Hex("#DE6B48"),
			accentText: ui.Hex("#24100A"),
			success:    ui.Hex("#4CC98A"), warning: ui.Hex("#E8B75A"), danger: ui.Hex("#F07A7A"),
			selection: ui.RGBA(240, 128, 92, 0.20), focus: ui.RGBA(240, 128, 92, 0.48),
			scrollbar: ui.RGBA(245, 220, 210, 0.20),
			canvas:    ui.Hex("#0F0A08"), sidebar: ui.Hex("#1A1210"),
			list: ui.Hex("#251B17"), input: ui.Hex("#3A241C"),
		},
	},
	// Indigo: cool and modern, with more personality than plain blue and
	// without drifting into violet.
	"indigo": {
		light: themeColors{
			bg: ui.Hex("#FAFBFE"), surface: ui.Hex("#FFFFFF"),
			hover: ui.Hex("#E4E7F4"), pressed: ui.Hex("#D8DDEF"),
			border: ui.Hex("#DBDFF0"), text: ui.Hex("#1D2338"), muted: ui.Hex("#6E7590"),
			accent: ui.Hex("#5560C8"), accentHover: ui.Hex("#4752B6"), accentPressed: ui.Hex("#3C469F"),
			accentText: ui.Hex("#FFFFFF"),
			success:    ui.Hex("#2E9E6B"), warning: ui.Hex("#C4892B"), danger: ui.Hex("#D2544F"),
			selection: ui.RGBA(85, 96, 200, 0.15), focus: ui.RGBA(85, 96, 200, 0.45),
			scrollbar: ui.RGBA(29, 35, 56, 0.18),
			canvas:    ui.Hex("#F9FAFE"), sidebar: ui.Hex("#EDEFF8"),
			list: ui.Hex("#FFFFFF"), input: ui.Hex("#F2F4FC"),
		},
		dark: themeColors{
			bg: ui.Hex("#101220"), surface: ui.Hex("#171A2B"),
			hover: ui.Hex("#2A2F45"), pressed: ui.Hex("#343A55"),
			border: ui.Hex("#2B3049"), text: ui.Hex("#E9EBF7"), muted: ui.Hex("#9AA0BC"),
			accent: ui.Hex("#8A93EA"), accentHover: ui.Hex("#A2AAFF"), accentPressed: ui.Hex("#737DDD"),
			accentText: ui.Hex("#0C0E1C"),
			success:    ui.Hex("#4CC98A"), warning: ui.Hex("#E8B75A"), danger: ui.Hex("#F07A7A"),
			selection: ui.RGBA(138, 147, 234, 0.20), focus: ui.RGBA(138, 147, 234, 0.48),
			scrollbar: ui.RGBA(220, 225, 250, 0.20),
			canvas:    ui.Hex("#0A0C16"), sidebar: ui.Hex("#141827"),
			list: ui.Hex("#1D2134"), input: ui.Hex("#1B2540"),
		},
	},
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

	c := p.light
	if base.Dark {
		c = p.dark
	}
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
