package resources

import (
	"embed"

	"github.com/egoist/mygo/ui"
)

// Brand marks from @lobehub/icons-static-svg 1.107.0 (see engines/LICENSE.lobe-icons).
//
//go:embed engines/*.svg
var marks embed.FS

var engineIcons = map[string]*ui.SVG{
	"claude": mark("claude-color"),
	"codex":  mark("openai"),
	"agy":    mark("antigravity-color"),
	"pi":     mark("pi"),
	"grok":   mark("grok"),
}

func mark(name string) *ui.SVG {
	data, err := marks.ReadFile("engines/" + name + ".svg")
	if err != nil {
		panic(err)
	}
	return ui.MustParseSVG(data)
}

// EngineIcon returns a transparent brand mark, or nil for a custom driver.
func EngineIcon(id string) *ui.SVG { return engineIcons[id] }
