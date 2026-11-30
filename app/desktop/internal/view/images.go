package view

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui"
)

// splitImageFiles separates the harness's picture note from what the user
// typed: a "Local image files, to read with the Read tool:" line and the
// paths under it are metadata, and the pictures are shown instead.
func splitImageFiles(text string) (string, []string) {
	return splitPathNote(text, "Local image files, to read with the Read tool:")
}

// messageImages shows the pictures a message came with, as thumbnails. A file
// that is gone by now falls back to its name, so the message still says what
// was attached.
func (a *App) messageImages(c *ui.Context, s model.Session, paths []string) {
	a.messageImagesFrom(c, s, paths, false)
}

func (a *App) messageImagesFrom(c *ui.Context, s model.Session, paths []string, draft bool) {
	if len(paths) == 0 {
		return
	}
	tm := c.Theme()
	// A message rarely carries more than a few pictures; more would run past
	// the bubble, so the rest are counted.
	const maxShown = 3
	shown := paths
	if len(shown) > maxShown {
		shown = shown[:maxShown]
	}
	ui.Row(c).Wrap().Gap(6).AlignItems(ui.Center).Children(func() {
		for _, path := range shown {
			var src ui.ImageSource
			if draft || !s.Remote {
				src = a.loadImage(path)
			}
			if src == nil {
				chip := ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(4, 8).Radius(6).
					Background(tm.SurfaceHover).Tooltip(path).Children(func() {
					ui.Icon(c, fileMark).Size(11, 11).TextColor(tm.TextMuted)
					ui.Text(c, filepath.Base(path)).FontSize(10).
						TextColor(tm.TextMuted).SingleLine()
				})
				if chip.Clicked() {
					a.openMessageImage(s, path, draft)
				}
				continue
			}
			w, h := ui.ImageSize(src)
			const maxW, maxH = 200, 140
			scale := float32(1)
			if w > maxW {
				scale = maxW / w
			}
			if h*scale > maxH {
				scale = maxH / h
			}
			width, height := w*scale, h*scale
			thumb := ui.Column(c).Width(width).Height(height).Radius(7).Clip().
				Background(tm.SurfaceHover).Tooltip(filepath.Base(path)).Children(func() {
				ui.Image(c, src).Width(width).Height(height).Fit(ui.Contain)
			})
			if thumb.Clicked() {
				a.openMessageImage(s, path, draft)
			}
		}
		if rest := len(paths) - len(shown); rest > 0 {
			more := ui.Row(c).Padding(4, 8).Radius(6).Background(tm.SurfaceHover).
				Tooltip(strings.Join(paths[maxShown:], "\n")).Children(func() {
				ui.Text(c, fmt.Sprintf("+%d", rest)).FontSize(11).
					TextColor(tm.TextMuted)
			})
			if more.Clicked() {
				a.showConversationFiles(s)
			}
		}
	})
}

func (a *App) openMessageImage(s model.Session, path string, draft bool) {
	if draft {
		a.openTarget(path)
	} else {
		a.openSessionFile(s, path)
	}
}

// loadImage decodes a picture once and keeps it; a transcript is rebuilt on
// every refresh, and decoding on each build would be felt.
func (a *App) loadImage(path string) ui.ImageSource {
	if src, ok := a.images[path]; ok {
		return src
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	src, err := ui.DecodeImage(data)
	if err != nil {
		return nil
	}
	a.images[path] = src
	return src
}
