package resources

import (
	"bytes"
	_ "embed"
	"image"
	"image/draw"
	"image/png"

	"github.com/egoist/mygo/ui"
)

// The agent CLIs' own app icons, at 256px, so a row or a header shows the
// product the session actually runs rather than an approximation of its mark.
var (
	//go:embed engines/claude.png
	claudeIcon []byte
	//go:embed engines/codex.png
	codexIcon []byte
	//go:embed engines/pi.png
	piIcon []byte
	//go:embed engines/agy.png
	agyIcon []byte
	// Same white Grok mark as mobile/assets/engines (LobeHub-LICENSE.txt).
	//go:embed engines/grok.png
	grokIcon []byte
)

// GrokMark is white and needs a dark background.
var GrokMark = mustBitmap(grokIcon)

var engineIcons = map[string]ui.ImageSource{}

func init() {
	for id, data := range map[string][]byte{
		"claude": claudeIcon,
		"codex":  codexIcon,
		"pi":     piIcon,
		"agy":    agyIcon,
	} {
		if src, err := ui.DecodeImage(trimMargins(data)); err == nil {
			engineIcons[id] = src
		}
	}
}

// trimMargins removes the transparent frame an app icon carries around its
// tile. The avatar draws a hairline at the image's edge, so the frame would
// show as a border around empty space, with the mark floating inside it.
func trimMargins(data []byte) []byte {
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data
	}
	b := src.Bounds()
	minX, minY, maxX, maxY := b.Max.X, b.Max.Y, b.Min.X, b.Min.Y
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			// The tile is opaque; a drop shadow around it is not. Cutting at
			// near-opaque alpha keeps the shadow out of the avatar's box.
			if _, _, _, a := src.At(x, y).RGBA(); a > 0xf000 {
				minX, minY = min(minX, x), min(minY, y)
				maxX, maxY = max(maxX, x+1), max(maxY, y+1)
			}
		}
	}
	if minX >= maxX || minY >= maxY ||
		(minX == b.Min.X && minY == b.Min.Y && maxX == b.Max.X && maxY == b.Max.Y) {
		return data
	}
	cropped := image.NewRGBA(image.Rect(0, 0, maxX-minX, maxY-minY))
	draw.Draw(cropped, cropped.Bounds(), src, image.Pt(minX, minY), draw.Src)
	var out bytes.Buffer
	if err := png.Encode(&out, cropped); err != nil {
		return data
	}
	return out.Bytes()
}

// EngineIcon is the CLI's icon, or nil when this build has no image for it.
func EngineIcon(id string) ui.ImageSource { return engineIcons[id] }
