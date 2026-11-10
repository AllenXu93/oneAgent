package view

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

// imageExts are the attachments an engine can take as images. Everything else
// travels as a path in the prompt, which every engine can read.
var imageExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".webp": true, ".bmp": true, ".heic": true, ".tif": true, ".tiff": true,
}

// addAttachments stages files dropped on the window or chosen in the picker.
// A directory is not an attachment: the engines read files.
func (a *App) addAttachments(paths []string) {
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			continue
		}
		if !slices.Contains(a.attachments, path) {
			a.attachments = append(a.attachments, path)
		}
	}
}

// pickAttachments opens the system's file picker. It blocks, so it runs off
// the window's thread.
func (a *App) pickAttachments() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:   a.win,
			Title:    "选择附件",
			Multiple: true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		a.onMain(func() {
			a.addAttachments(paths)
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// takePaste stages files or a pasted image instead of inserting them as
// text. It reports false for a plain text paste, which the input handles.
func (a *App) takePaste(string) bool {
	if files, err := mygo.Clipboard.ReadFiles(); err == nil && len(files) > 0 {
		a.addAttachments(files)
		return true
	}
	data, err := mygo.Clipboard.ReadFormat(transfer.PNG)
	if err != nil || len(data) == 0 {
		return false
	}
	path, err := savePastedImage(data)
	if err != nil {
		return false
	}
	a.addAttachments([]string{path})
	return true
}

// savePastedImage retains clipboard images with the other durable attachments.
func savePastedImage(data []byte) (string, error) {
	return engine.SaveImage(data, "image/png")
}

// attachmentRow is the staged files above the composer.
func (a *App) attachmentRow(c *ui.Context) {
	t := c.Theme()
	remove := -1
	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		for i, path := range a.attachments {
			chip := ui.Row(c).Gap(5).AlignItems(ui.Center).Padding(2, 7).Radius(5).
				Background(t.Surface).Tooltip(path)
			chip.Children(func() {
				ui.Text(c, filepath.Base(path)).FontSize(10).TextColor(t.TextMuted).SingleLine()
				if ui.Text(c, "×").FontSize(10).TextColor(t.TextMuted).Clicked() {
					remove = i
				}
			})
		}
	})
	if remove >= 0 {
		a.attachments = slices.Delete(a.attachments, remove, remove+1)
	}
}

// splitAttachments sends pictures to the engine's image input and names every
// other file in the prompt.
func splitAttachments(paths []string) (images, files []string) {
	for _, path := range paths {
		if imageExts[strings.ToLower(filepath.Ext(path))] {
			images = append(images, path)
			continue
		}
		files = append(files, path)
	}
	return images, files
}
