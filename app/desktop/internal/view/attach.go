package view

import (
	"crypto/rand"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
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

func appendAttachments(dst []string, more ...string) []string {
	for _, path := range more {
		if path == "" || slices.Contains(dst, path) {
			continue
		}
		dst = append(dst, path)
	}
	return dst
}

const (
	draftThumbSize         = 56
	draftCardWidth         = 84
	draftCardHeight        = 64
	draftCardGap           = 8
	draftRowStride         = draftCardHeight + draftCardGap
	draftMaxVisibleRows    = 2
	draftThumbViewportMaxH = draftMaxVisibleRows*draftCardHeight + draftCardGap + 12
	draftFileViewportMaxH  = 68
)

type draftItemKey struct {
	path string
	occ  int
}

func (a *App) resetAttachmentsScroll() {
	a.attachmentsScroll = ui.ScrollState{}
	a.attachmentsFileScroll = ui.ScrollState{}
}

// attachmentRow is the staged files above the composer.
func (a *App) attachmentRow(c *ui.Context) {
	if a.selected != a.attachmentsScrollKey {
		a.resetAttachmentsScroll()
		a.attachmentsScrollKey = a.selected
	}
	a.attachmentRowFor(c, &a.attachments, &a.attachmentsScroll, &a.attachmentsFileScroll, false)
}

func (a *App) attachmentStripWidth(c *ui.Context, inNewChat bool) float32 {
	width, _ := c.Size()
	reviewOpen := a.resultReviewOpen()
	var mainW float32
	if !inNewChat && reviewOpen {
		// resultReviewWorkspace nests composer in a left column of min(width*0.33, 420).
		mainW = min(width*0.33, 420)
	} else {
		narrowFiles := a.filePane != nil && width-a.sidebarWidth < 680
		sidebarHidden := a.settings == nil && (a.sidebarCollapsed || narrowFiles || reviewOpen)
		mainW = width
		if !sidebarHidden {
			mainW -= a.sidebarWidth
		}
		if a.filePane != nil && a.settings == nil && !reviewOpen {
			mainW = mainW * a.fileSplit / 100
		}
	}
	// composerPanel uses Padding(13, 15, 12, 13) + Border(1) = 30px inset;
	// add 8px slack for split dividers / scrollbar rounding so fixed rows stay
	// strictly inside the card width on the exact frame a window shrinks.
	const panelInset = 38
	var innerW float32
	if inNewChat {
		// newChatView nests composerPanel inside MaxWidth(760).Padding(40).
		innerW = min(mainW, 760) - 80 - panelInset
	} else {
		pad := a.conversationSidePadding()
		innerW = min(mainW-2*pad, a.chatWidth()) - panelInset
	}
	return max(float32(draftCardWidth), innerW)
}

func (a *App) attachmentRowFor(c *ui.Context, list *[]string, imgScroll, fileScroll *ui.ScrollState, inNewChat bool) {
	if list == nil || len(*list) == 0 {
		if imgScroll != nil {
			*imgScroll = ui.ScrollState{}
		}
		if fileScroll != nil {
			*fileScroll = ui.ScrollState{}
		}
		return
	}
	t := c.Theme()
	remove := -1
	imageIndices := make([]int, 0, len(*list))
	imagePaths := make([]string, 0, len(*list))
	fileIndices := make([]int, 0)
	occByIdx := make([]int, len(*list))
	seen := make(map[string]int, len(*list))
	for i, path := range *list {
		occByIdx[i] = seen[path]
		seen[path]++
		if isImagePath(path) {
			imageIndices = append(imageIndices, i)
			imagePaths = append(imagePaths, path)
		} else {
			fileIndices = append(fileIndices, i)
		}
	}

	availW := a.attachmentStripWidth(c, inNewChat)
	cols := max(1, int((availW+draftCardGap)/(draftCardWidth+draftCardGap)))
	chipMaxW := max(float32(120), min(availW, 240))

	openThumb := func(imgIdx int) {
		var s model.Session
		if a.detail != nil && a.newChat == nil {
			s = a.detail.Session
		}
		a.openLocalImageLightbox(s, imagePaths, imgIdx, true)
	}

	renderFileChip := func(path string, origIdx int) {
		key := draftItemKey{path: path, occ: occByIdx[origIdx]}
		chip := ui.Row(c).Key(key).MaxWidth(chipMaxW).Gap(5).AlignItems(ui.Center).
			Padding(4, 8).Radius(6).Background(t.SurfaceHover).Border(1, t.Border).Tooltip(path)
		chip.Children(func() {
			ui.Icon(c, fileMark).Size(11, 11).Shrink(0).TextColor(t.TextMuted)
			ui.Text(c, filepath.Base(path)).FontSize(10.5).TextColor(t.TextMuted).
				SingleLine().MinWidth(0).Shrink(1)
			del := ui.Text(c, "×").FontSize(11).TextColor(t.TextMuted).
				Padding(0, 2).Shrink(0).Tooltip("移除附件")
			if del.Clicked() {
				remove = origIdx
			}
		})
	}

	renderThumbCard := func(path string, src ui.ImageSource, origIdx, imgIdx int) {
		key := draftItemKey{path: path, occ: occByIdx[origIdx]}
		if src == nil {
			card := ui.Row(c).Key(key).Width(draftCardWidth).Height(draftCardHeight).
				Gap(3).AlignItems(ui.Start).Padding(4).Radius(8).
				Background(t.SurfaceHover).Border(1, t.Border).Tooltip(path)
			card.Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Height(draftThumbSize).Gap(3).
					Justify(ui.Center).AlignItems(ui.Center).Children(func() {
					ui.Icon(c, fileMark).Size(14, 14).TextColor(t.TextMuted)
					ui.Text(c, filepath.Base(path)).FontSize(9.5).TextColor(t.TextMuted).SingleLine()
				})
				del := ui.Row(c).Width(16).Height(16).Radius(8).
					Justify(ui.Center).AlignItems(ui.Center).Tooltip("移除附件")
				if del.Hovered() {
					del.Background(t.Border)
				}
				del.Children(func() {
					ui.Text(c, "×").FontSize(11).TextColor(t.TextMuted)
				})
				if del.Clicked() {
					remove = origIdx
				}
			})
			return
		}
		card := ui.Row(c).Key(key).Width(draftCardWidth).Height(draftCardHeight).
			Gap(3).AlignItems(ui.Start).Padding(3).Radius(8).
			Background(t.SurfaceHover).Border(1, t.Border).Tooltip(path)
		card.Children(func() {
			thumb := ui.Column(c).Width(draftThumbSize).Height(draftThumbSize).Radius(6).Clip().
				Cursor(ui.CursorZoomIn).
				Background(t.Surface).Children(func() {
				ui.Image(c, src).Width(draftThumbSize).Height(draftThumbSize).Fit(ui.Contain)
			})
			if thumb.Clicked() {
				openThumb(imgIdx)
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
				remove = origIdx
			}
		})
	}

	ui.Column(c).FillWidth().Gap(6).Children(func() {
		if len(imageIndices) > 0 {
			totalRows := (len(imageIndices) + cols - 1) / cols
			if totalRows <= draftMaxVisibleRows {
				if imgScroll != nil {
					*imgScroll = ui.ScrollState{}
				}
				ui.Column(c).FillWidth().Gap(draftCardGap).Children(func() {
					for r := 0; r < totalRows; r++ {
						ui.Row(c).Key(r).FillWidth().Gap(draftCardGap).AlignItems(ui.Center).Children(func() {
							start := r * cols
							end := min(len(imageIndices), start+cols)
							for imgIdx := start; imgIdx < end; imgIdx++ {
								origIdx := imageIndices[imgIdx]
								path := (*list)[origIdx]
								renderThumbCard(path, a.loadImage(path), origIdx, imgIdx)
							}
						})
					}
				})
			} else {
				// Large staged image lists stay in a bounded scrollable grid that only
				// builds and decodes rows intersecting the scroll viewport.
				totalH := float32(totalRows*draftRowStride - draftCardGap)
				viewH := min(totalH, float32(draftThumbViewportMaxH))
				var scrollY float32
				if imgScroll != nil {
					scrollY = max(0, min(imgScroll.Y, max(0, totalH-viewH)))
				}
				firstRow := max(0, int(math.Floor(float64(scrollY+draftCardGap)/draftRowStride)))
				lastRow := min(totalRows, int(math.Ceil(float64(scrollY+viewH)/draftRowStride)))
				if firstRow > lastRow {
					firstRow = lastRow
				}

				sc := ui.Scroll(c).FillWidth().Height(viewH)
				if imgScroll != nil {
					sc = sc.TrackScroll(imgScroll)
				}
				sc.Children(func() {
					ui.Column(c).FillWidth().Children(func() {
						if firstRow > 0 {
							ui.Box(c).Height(float32(firstRow * draftRowStride))
						}
						for r := firstRow; r < lastRow; r++ {
							row := ui.Row(c).Key(r).FillWidth().Gap(draftCardGap).AlignItems(ui.Center)
							if r < totalRows-1 {
								row = row.Padding(0, 0, draftCardGap, 0)
							}
							row.Children(func() {
								start := r * cols
								end := min(len(imageIndices), start+cols)
								for imgIdx := start; imgIdx < end; imgIdx++ {
									origIdx := imageIndices[imgIdx]
									path := (*list)[origIdx]
									renderThumbCard(path, a.loadImage(path), origIdx, imgIdx)
								}
							})
						}
						if lastRow < totalRows {
							remH := float32((totalRows-lastRow)*draftRowStride - draftCardGap)
							if lastRow == 0 {
								remH = totalH
							}
							if remH > 0 {
								ui.Box(c).Height(remH)
							}
						}
					})
				})
			}
		} else if imgScroll != nil {
			*imgScroll = ui.ScrollState{}
		}

		if len(fileIndices) > 0 {
			sc := ui.Scroll(c).FillWidth().MaxHeight(draftFileViewportMaxH)
			if fileScroll != nil {
				sc = sc.TrackScroll(fileScroll)
			}
			sc.Children(func() {
				ui.Row(c).FillWidth().Wrap().Gap(draftCardGap).AlignItems(ui.Center).Children(func() {
					for _, origIdx := range fileIndices {
						renderFileChip((*list)[origIdx], origIdx)
					}
				})
			})
		} else if fileScroll != nil {
			*fileScroll = ui.ScrollState{}
		}
	})
	if remove >= 0 {
		*list = slices.Delete(*list, remove, remove+1)
		if len(*list) == 0 {
			if imgScroll != nil {
				*imgScroll = ui.ScrollState{}
			}
			if fileScroll != nil {
				*fileScroll = ui.ScrollState{}
			}
		}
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

func attachmentPrompt(agent, text string, images, files []string) string {
	if len(files) > 0 {
		var refs []string
		// Slash commands must stay at the start of the message.
		codex := agent == "codex" && !strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "$")
		for _, path := range files {
			if strings.ContainsAny(path, "\r\n") {
				codex = false
			}
		}
		for _, path := range files {
			if codex {
				refs = append(refs, "## "+filepath.Base(path)+": "+path)
			} else {
				if strings.ContainsAny(path, " \t\n\r\"\\") {
					path = strconv.Quote(path)
				}
				refs = append(refs, "@"+path)
			}
		}
		if codex {
			return "# Files mentioned by the user:\n\n" + strings.Join(refs, "\n\n") + "\n\n## My request:\n" + text
		}
		if text != "" {
			text += "\n\n"
		}
		return text + strings.Join(refs, "\n")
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
