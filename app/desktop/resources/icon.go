package resources

import (
	_ "embed"

	"github.com/egoist/mygo/ui"
)

//go:embed icon.svg
var iconSVG []byte

// AppIcon is the desktop icon in its original colors.
var AppIcon = ui.MustParseSVG(iconSVG)
