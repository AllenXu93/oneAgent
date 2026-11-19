package resources

import (
	_ "embed"

	"github.com/egoist/mygo/ui"
)

//go:embed icon.png
var IconPNG []byte

// AppIcon is the desktop icon in its original colors.
var AppIcon = mustBitmap(IconPNG)

func mustBitmap(data []byte) *ui.Bitmap {
	img, err := ui.DecodeBitmap(data)
	if err != nil {
		panic(err)
	}
	return img
}
