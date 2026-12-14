package view

import (
	"crypto/rand"
	"encoding/json"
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

var clipboardImageFormats = []struct {
	format transfer.Format
	mime   string
}{
	{transfer.PNG, "image/png"},
	{transfer.Format("image/jpeg"), "image/jpeg"},
	{transfer.Format("image/webp"), "image/webp"},
	{transfer.Format("image/gif"), "image/gif"},
	{transfer.Format("image/bmp"), "image/bmp"},
}

func isImagePath(path string) bool {
	return imageExts[strings.ToLower(filepath.Ext(path))]
}

// addAttachments stages files dropped on the window or chosen in the picker.
// A directory is not an attachment: the engines read files.
func (a *App) addAttachments(paths []string) {
	a.addAttachmentsTo(&a.attachments, paths)
}

func (a *App) addAttachmentsTo(dst *[]string, paths []string) {
	if dst == nil {
		return
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			continue
		}
		if !slices.Contains(*dst, path) {
			*dst = append(*dst, path)
		}
	}
}

// pickAttachments opens the system's file picker. It blocks, so it runs off
// the window's thread.
func (a *App) pickAttachments() {
	a.pickAttachmentsInto(func(paths []string) {
		a.addAttachments(paths)
	})
}

func (a *App) pickAttachmentsForNewChat(nc *newChatState) {
	a.pickAttachmentsInto(func(paths []string) {
		if a.newChat == nc {
			a.addAttachmentsTo(&nc.Attachments, paths)
		}
	})
}

func (a *App) pickAttachmentsInto(apply func([]string)) {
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
			apply(paths)
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// takePaste stages files or a pasted image instead of inserting them as
// text. It reports false for a plain text paste, which the input handles.
func (a *App) takePaste(string) bool {
	return a.takePasteInto(&a.attachments, &a.sendErr)
}

func (a *App) takePasteInto(dst *[]string, errOut *string) bool {
	if files, err := mygo.Clipboard.ReadFiles(); err == nil && len(files) > 0 {
		a.addAttachmentsTo(dst, files)
		if errOut != nil {
			*errOut = ""
		}
		return true
	}
	for _, item := range clipboardImageFormats {
		data, err := mygo.Clipboard.ReadFormat(item.format)
		if err != nil || len(data) == 0 {
			continue
		}
		path, err := savePastedImageWithMIME(data, item.mime)
		if err != nil {
			if errOut != nil {
				*errOut = "保存粘贴图片失败: " + err.Error()
			}
			return true
		}
		a.addAttachmentsTo(dst, []string{path})
		if errOut != nil {
			*errOut = ""
		}
		return true
	}
	return false
}

// savePastedImage retains clipboard images with the other durable attachments.
func savePastedImage(data []byte) (string, error) {
	return savePastedImageWithMIME(data, "image/png")
}

func savePastedImageWithMIME(data []byte, mime string) (string, error) {
	return engine.SaveImage(data, mime)
}

// attachmentRow is the staged files above the composer.
func (a *App) attachmentRow(c *ui.Context) {
	a.attachmentRowFor(c, &a.attachments)
}

// attachmentRowCompact is the same row for the narrow card: one line capped in
// height and scrolled sideways, so a stack of thumbnails cannot push the
// card's action row out of a short window. Every thumbnail and its remove
// button stay reachable.
func (a *App) attachmentRowCompact(c *ui.Context) {
	a.attachmentRowList(c, &a.attachments, true)
}

func (a *App) attachmentRowFor(c *ui.Context, list *[]string) {
	a.attachmentRowList(c, list, false)
}

func (a *App) attachmentRowList(c *ui.Context, list *[]string, compact bool) {
	if list == nil || len(*list) == 0 {
		return
	}
	t := c.Theme()
	remove := -1
	items := func() {
		for i, path := range *list {
			if isImagePath(path) {
				if src := a.loadImage(path); src != nil {
					card := ui.Row(c).Gap(3).AlignItems(ui.Start).Padding(3).Radius(8).
						Background(t.SurfaceHover).Border(1, t.Border).Tooltip(path)
					card.Children(func() {
						thumb := ui.Column(c).Width(56).Height(56).Radius(6).Clip().
							Background(t.Surface).Children(func() {
							ui.Image(c, src).Width(56).Height(56).Fit(ui.Contain)
						})
						if thumb.Clicked() {
							a.openFile(path)
						}
						del := ui.Row(c).Width(16).Height(16).Radius(8).
							Justify(ui.Center).AlignItems(ui.Center).Tooltip("移除图片")
						if del.Hovered() {
							del.Background(t.Border)
						}
						del.Children(func() {
							ui.Text(c, "×").FontSize(11).TextColor(t.TextMuted)
						})
						if del.Clicked() {
							remove = i
						}
					})
					continue
				}
			}
			chip := ui.Row(c).Gap(5).AlignItems(ui.Center).Padding(4, 8).Radius(6).
				Background(t.SurfaceHover).Border(1, t.Border).Tooltip(path)
			chip.Children(func() {
				ui.Icon(c, fileMark).Size(11, 11).TextColor(t.TextMuted)
				ui.Text(c, filepath.Base(path)).FontSize(10.5).TextColor(t.TextMuted).SingleLine()
				del := ui.Text(c, "×").FontSize(11).TextColor(t.TextMuted).Padding(0, 2).Tooltip("移除附件")
				if del.Clicked() {
					remove = i
				}
			})
		}
	}
	if compact {
		// 66pt = the 56pt thumbnail plus its 3pt padding on each side and the
		// card's 1pt border. ScrollHorizontal is a row that scrolls sideways,
		// so content wider than the card scrolls instead of wrapping onto
		// more lines; every thumbnail and its remove button stay reachable.
		ui.ScrollHorizontal(c).FillWidth().MaxHeight(66).Gap(8).
			AlignItems(ui.Center).Children(items)
	} else {
		ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(items)
	}
	if remove >= 0 {
		*list = slices.Delete(*list, remove, remove+1)
	}
}

func (a *App) pasteImageButton(c *ui.Context) {
	a.pasteImageButtonWith(c, func() {
		if !a.takePasteInto(&a.attachments, &a.sendErr) {
			a.receipt = "剪贴板里没有图片或文件"
		}
	})
}

func (a *App) pasteImageButtonFor(c *ui.Context, nc *newChatState) {
	a.pasteImageButtonWith(c, func() {
		if !a.takePasteInto(&nc.Attachments, &nc.Err) {
			nc.Err = "剪贴板里没有图片或文件"
		}
	})
}

func (a *App) pasteImageButtonWith(c *ui.Context, run func()) {
	t := c.Theme()
	btn := ui.Row(c).Width(26).Height(26).Radius(13).
		Justify(ui.Center).AlignItems(ui.Center).
		Tooltip("粘贴剪贴板图片或文件 (⌘V)")
	if btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		color := t.TextMuted
		if btn.Hovered() {
			color = t.Text
		}
		ui.Icon(c, imageMark).Size(14, 14).TextColor(color)
	})
	if btn.Clicked() {
		run()
	}
}

func (a *App) attachButtonFor(c *ui.Context, nc *newChatState) {
	t := c.Theme()
	btn := ui.Row(c).Width(26).Height(26).Radius(13).
		Justify(ui.Center).AlignItems(ui.Center).
		Tooltip("添加附件：选择文件、拖入窗口或粘贴")
	if btn.Hovered() {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		color := t.TextMuted
		if btn.Hovered() {
			color = t.Text
		}
		ui.Icon(c, plusMark).Size(14, 14).TextColor(color)
	})
	if btn.Clicked() {
		a.pickAttachmentsForNewChat(nc)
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

func attachmentPrompt(text string, images, files []string) string {
	if len(files) > 0 {
		if text != "" {
			text += "\n\n"
		}
		return text + "附件文件：\n- " + strings.Join(files, "\n- ")
	}
	if text == "" && len(images) > 0 {
		return "请查看附件中的图片。"
	}
	return text
}

// imageSendIdentity keeps the request identity of one unresolved send. The
// daemon can replay its receipt when the first response was lost.
type imageSendIdentity struct {
	signature, id string
	queue         bool
}

func (s *imageSendIdentity) request(params any, paths []string) string {
	fileVersions := make([][2]int64, len(paths))
	for i, path := range paths {
		if stat, err := os.Stat(path); err == nil {
			fileVersions[i] = [2]int64{stat.Size(), stat.ModTime().UnixNano()}
		}
	}
	body, _ := json.Marshal([]any{params, fileVersions})
	if signature := string(body); s.signature != signature || s.id == "" {
		*s = imageSendIdentity{signature: signature, id: rand.Text()}
	}
	return s.id
}
