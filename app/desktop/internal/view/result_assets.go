package view

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
)

type resultPublisher interface {
	PublishTurnArtifact(context.Context, turnresult.PublishRequest) (turnresult.Asset, error)
}

type resultThumbnails struct {
	key    string
	ctx    context.Context
	cancel context.CancelFunc
	items  map[resultAssetRef]resultThumbnail
	used   uint64
	busy   int
}

type resultThumbnail struct {
	src  ui.ImageSource
	err  string
	busy bool
	used uint64
}

type resultAssetRef struct {
	turn, id, version string
}

type resultGalleryItem struct {
	resultAssetRef
	name string
}

type resultPreview struct {
	snapshot   *imageSnapshot
	localImage string
	resultGalleryItem
	key           string
	open          bool
	isImage       bool
	ctx           context.Context
	cancel        context.CancelFunc
	loading       bool
	saving        bool
	loadErr       string
	saveErr       string
	content       *turnresult.Content
	image         ui.ImageSource
	view          imageViewport
	gallery       []resultGalleryItem
	galleryIndex  int
	text          *editor.State
	markdown      string
	format        int
	truncated     bool
	fromThumbnail bool
	renderer      markdown.Options
	scroll        ui.ScrollState
}

func (a *App) markdownParts(c *ui.Context, v transcriptView, block *model.Block, fallback string, parts []engine.MessagePart, streaming bool) string {
	anchor := annotationAnchor(v, block)
	paperKey := anchor
	if block.Kind == model.BlockAssistant && block == finalReply(v.turn) {
		paperKey = fmt.Sprintf("%s\x00%s\x00final", v.detail.Session.Key, turnStableKey(v.turn))
		if turnStableKey(v.turn) == "" {
			paperKey = anchor
		}
	}
	if len(parts) == 0 {
		if strings.TrimSpace(fallback) != "" {
			return a.markdownMessage(c, v.md, anchor, paperKey, 0, fallback, streaming)
		}
		return ""
	}
	if block.Kind == model.BlockUser {
		// Attachment decoration has already removed paths from the displayed body.
		fallback = block.Text
	}
	localImages := localMessageImages(v.detail.Session, fallback, parts)
	var selected []string
	for partIndex, part := range parts {
		switch part.Type {
		case "text":
			if strings.TrimSpace(part.Text) != "" {
				if text := a.markdownMessage(c, v.md, anchor, paperKey, partIndex, part.Text, false); text != "" {
					selected = append(selected, text)
				}
			}
		case "image":
			a.messagePartImage(c, v, part, localImages[partIndex])
		}
	}
	return strings.Join(selected, "\n")
}

// localMessageImages matches unavailable parts to their original local
// Markdown paths. Remote conversations can only use their scoped assets.
func localMessageImages(session model.Session, text string, parts []engine.MessagePart) map[int]string {
	if session.Remote || !slices.ContainsFunc(parts, func(p engine.MessagePart) bool {
		return p.Type == "image" && p.Status == "missing"
	}) {
		return nil
	}
	_, sources := engine.MessageParts(text)
	paths := make(map[int]string)
	i := 0
	for index, part := range parts {
		if part.Type != "image" {
			continue
		}
		if i >= len(sources) {
			return nil
		}
		if part.Status == "missing" {
			if path, ok := fileTarget(sources[i].Source, session.CWD); ok {
				paths[index] = path
			}
		}
		i++
	}
	if i != len(sources) {
		return nil
	}
	return paths
}

func (a *App) messagePartImage(c *ui.Context, v transcriptView, part engine.MessagePart, path string) {
	if path != "" {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() <= turnresult.MaxImage && a.loadImage(path) != nil {
			a.messageImages(c, v.detail.Session, []string{path})
			return
		}
	}
	a.transcriptImage(c, v, part.AttachmentID, part.Status)
}

func (a *App) transcriptImage(c *ui.Context, v transcriptView, id, status string) {
	key := v.detail.Session.Key
	if key == a.selected {
		ref := resultAssetRef{id: id}
		if v.turn != nil {
			ref = a.transcriptImageRef(key, v.turn.ID, id)
		}
		a.resultImage(c, resultGalleryItem{resultAssetRef: ref}, status)
	} else if ui.Button(c, "在会话中查看图片").Clicked() {
		a.openSession(key)
	}
}

func (a *App) transcriptImageRef(key, turn, id string) resultAssetRef {
	ref := resultAssetRef{id: id}
	if !turnresult.ValidID(turn) {
		return ref
	}
	ref.turn = turn
	if a.results.summaryKey == key {
		for _, img := range a.results.summaries[turn].Images {
			if img.ID == id {
				ref.version = img.Version
				break
			}
		}
	}
	return ref
}

func resultImageStatus(status string) string {
	switch status {
	case "pending":
		return "图片正在准备…"
	case "missing":
		return "源图片已缺失"
	case "unavailable":
		return "图片暂不可用"
	default:
		return "图片"
	}
}

func (a *App) resultImage(c *ui.Context, item resultGalleryItem, status string) {
	id := item.id
	if a.detail == nil {
		return
	}
	key := a.detail.Session.Key
	if a.results.denied == key {
		el := ui.Text(c, "无权读取此图片").FontSize(11).TextColor(c.Theme().TextMuted).Padding(6, 9)
		a.revealResultImage(id, el)
		return
	}
	if item.name == "" {
		item.name = "查看原图"
	}
	thumb := resultThumbnail{}
	if id != "" && status == "ready" {
		thumb = a.resultThumbnail(key, item.resultAssetRef)
	}
	if thumb.src == nil {
		t := c.Theme()
		switch {
		case status != "ready" || id == "":
			el := ui.Text(c, resultImageStatus(status)).FontSize(11).TextColor(t.TextMuted).
				Padding(6, 9).Radius(6).Background(t.SurfaceHover).AlignSelf(ui.Start)
			a.revealResultImage(id, el)
		case thumb.err != "":
			el := ui.Button(c, "重试加载图片").AlignSelf(ui.Start).Tooltip(thumb.err)
			if el.Clicked() {
				delete(a.results.thumbs.items, item.resultAssetRef)
			}
			a.revealResultImage(id, el)
		default:
			el := ui.Text(c, "正在读取图片…").FontSize(11).TextColor(t.TextMuted).Padding(6, 9)
			a.revealResultImage(id, el)
		}
		return
	}
	w, h := ui.ImageSize(thumb.src)
	scale := min(float32(1), 210/max(w, 1), 142/max(h, 1))
	box := ui.ButtonBase(c).Width(w * scale).Height(h * scale).MaxWidthPercent(100).Clip().
		Radius(7).Background(c.Theme().SurfaceHover).AlignSelf(ui.Start).Cursor(ui.CursorZoomIn).
		Role(ui.RoleButton).Label(item.name).Tooltip("点击查看原图")
	box.Children(func() {
		ui.Image(c, thumb.src).Fill().Fit(ui.Contain)
	})
	if box.Clicked() {
		gallery, idx := a.resultImageGallery(key, item)
		a.openResultPreviewGallery(key, item, thumb.src, true, gallery, idx)
	}
	a.revealResultImage(id, box)
}

func (a *App) revealResultImage(id string, el ui.Element) {
	if id == "" || a.results.reveal != id {
		return
	}
	el.ScrollIntoView(ui.ScrollIntoViewOptions{Block: ui.ScrollCenter})
	a.results.reveal = ""
}

func hasResultImage(parts []engine.MessagePart, id string) bool {
	for _, p := range parts {
		if p.Type == "image" && p.AttachmentID == id {
			return true
		}
	}
	return false
}

// Ordered summaries keep opened tool outputs in the detail cache. Look
// there too, without triggering any reads while drawing the results panel.
func (a *App) cachedStepImage(turn *model.Turn, group *model.Block, id string) *model.Block {
	feed, steps := a.conversationFeed, group.Steps
	if steps == nil || feed == nil || a.detail == nil || feed.key != a.detail.Session.Key {
		return nil
	}
	full := feed.loadedTurns[turn.Key]
	if full == nil || steps.From < 0 || steps.From >= steps.To || steps.To > len(full.Blocks) {
		return nil
	}
	for _, b := range full.Blocks[steps.From:steps.To] {
		if b.Tool != nil && hasResultImage(b.Tool.OutputParts, id) {
			return b
		}
	}
	return nil
}

func (a *App) findResultImage(turnID, id string) (i int, turn *model.Turn, block *model.Block) {
	if a.detail == nil || id == "" {
		return 0, nil, nil
	}
	for i, turn := range a.detail.Turns {
		if turn.ID != turnID {
			continue
		}
		for _, b := range turn.Blocks {
			if hasResultImage(b.Parts, id) || b.Tool != nil && hasResultImage(b.Tool.OutputParts, id) ||
				a.cachedStepImage(turn, b, id) != nil {
				return i, turn, b
			}
		}
	}
	return 0, nil, nil
}

func (a *App) goToResultImage(row int, turn *model.Turn, block *model.Block, id string) {
	turn.Open, block.Open = true, true
	if tool := a.cachedStepImage(turn, block, id); tool != nil {
		tool.Open = true
	}
	// Reveal the containing group too, even when this is its second tool.
	var first *model.Tool
	for _, candidate := range turn.Blocks {
		switch candidate.Kind {
		case model.BlockUser, model.BlockAssistant, model.BlockWatch, model.BlockCompact, model.BlockError:
			first = nil
		case model.BlockTool:
			if first == nil {
				first = candidate.Tool
			}
		}
		if candidate == block {
			if first != nil {
				first.Open = true
			}
			break
		}
	}
	a.closeTurnResult()
	a.chat.FollowEnd, a.scrollToLast = false, false
	a.chat.ScrollTo(row, ui.Start)
	a.results.reveal = id
}

func (a *App) resultThumbnail(key string, ref resultAssetRef) resultThumbnail {
	if _, ok := a.src.(resultReader); !ok {
		return resultThumbnail{err: "当前连接无法读取图片"}
	}
	pool := a.results.thumbs
	if pool == nil || pool.key != key {
		if pool != nil {
			pool.cancel()
		}
		ctx, cancel := context.WithCancel(context.Background())
		pool = &resultThumbnails{key: key, ctx: ctx, cancel: cancel, items: map[resultAssetRef]resultThumbnail{}}
		a.results.thumbs = pool
	}
	pool.used++
	if existing, ok := pool.items[ref]; ok {
		existing.used = pool.used
		pool.items[ref] = existing
		return existing
	}
	if pool.busy >= 3 {
		return resultThumbnail{busy: true}
	}
	if len(pool.items) == 40 {
		oldest := pool.used
		var evict resultAssetRef
		for id, thumbnail := range pool.items {
			if !thumbnail.busy && thumbnail.used < oldest {
				oldest, evict = thumbnail.used, id
			}
		}
		delete(pool.items, evict)
	}
	pool.items[ref] = resultThumbnail{busy: true, used: pool.used}
	pool.busy++
	a.resultTask(pool.ctx, func(ctx context.Context) {
		content, err := a.readResultAsset(ctx, key, ref, true)
		var bitmap ui.ImageSource
		if err == nil {
			bitmap, err = decodeResultImage(content.Data)
		}
		a.onMain(func() {
			if a.results.thumbs != pool {
				return
			}
			pool.busy--
			if err != nil && resultPermissionDenied(err) {
				a.discardResultSession(key)
				if a.win != nil {
					a.win.Invalidate()
				}
				return
			}
			item := pool.items[ref]
			item.src, item.busy = bitmap, false
			if err != nil {
				item.err = resultError(err)
			}
			pool.items[ref] = item
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	})
	return pool.items[ref]
}

func decodeResultImage(data []byte) (ui.ImageSource, error) {
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if config.Width < 1 || config.Height < 1 || int64(config.Width)*int64(config.Height) > 24_000_000 {
		return nil, fmt.Errorf("图片尺寸超出预览限制")
	}
	return ui.DecodeBitmap(data)
}

func (a *App) openLocalImage(path string) {
	a.closeResultPreview()
	ctx, cancel := context.WithCancel(context.Background())
	p := &resultPreview{key: a.selected, resultGalleryItem: resultGalleryItem{name: filepath.Base(path)}, localImage: path, ctx: ctx, cancel: cancel, open: true}
	a.results.preview = p
	a.loadResultPreview(p)
}

func (a *App) openResultPreview(key, turn, id, name string, thumb ui.ImageSource) {
	a.openResultPreviewGallery(key, resultGalleryItem{resultAssetRef{turn: turn, id: id}, name}, thumb, thumb != nil, nil, 0)
}

func (a *App) resultImageGallery(key string, target resultGalleryItem) ([]resultGalleryItem, int) {
	id := target.id
	if p := a.results.panel; p != nil && p.key == key && p.turn == target.turn {
		ready := readyAssets(p.summary.Images)
		for i, img := range ready {
			if img.ID == id {
				items := make([]resultGalleryItem, len(ready))
				for j, item := range ready {
					name := item.Name
					if name == "" {
						name = "查看图片"
					}
					items[j] = resultGalleryItem{resultAssetRef{p.turn, item.ID, item.Version}, name}
				}
				return items, i
			}
		}
	}
	if a.detail != nil && a.detail.Session.Key == key {
		for _, turn := range a.detail.Turns {
			if target.turn != "" && turn.ID != target.turn {
				continue
			}
			var items []resultGalleryItem
			found := -1
			collect := func(parts []engine.MessagePart) {
				for _, part := range parts {
					if part.Type != "image" || part.AttachmentID == "" || part.Status != "ready" {
						continue
					}
					if part.AttachmentID == id && found < 0 {
						found = len(items)
					}
					items = append(items, resultGalleryItem{a.transcriptImageRef(key, turn.ID, part.AttachmentID), "查看图片"})
				}
			}
			for _, b := range turn.Blocks {
				collect(b.Parts)
				if b.Tool != nil {
					collect(b.Tool.OutputParts)
				}
			}
			if found >= 0 {
				items[found] = target
				return items, found
			}
		}
	}
	return nil, 0
}

func (a *App) openResultPreviewGallery(key string, item resultGalleryItem, thumb ui.ImageSource, isImage bool, gallery []resultGalleryItem, index int) {
	a.closeImageLightbox()
	a.closeResultPreview()
	ctx, cancel := context.WithCancel(context.Background())
	p := &resultPreview{
		key: key, resultGalleryItem: item, open: true, isImage: isImage,
		ctx: ctx, cancel: cancel,
		image: thumb, fromThumbnail: thumb != nil,
		view:    imageViewport{lightbox: true},
		gallery: gallery, galleryIndex: index,
	}
	if thumb != nil {
		p.view.syncSource(thumb, false)
	}
	a.results.preview = p
	a.loadResultPreview(p)
}

func (a *App) switchResultPreview(p *resultPreview, nextIdx int) {
	if p == nil || nextIdx < 0 || nextIdx >= len(p.gallery) || nextIdx == p.galleryIndex {
		return
	}
	item := p.gallery[nextIdx]
	var thumb ui.ImageSource
	if pool := a.results.thumbs; pool != nil && pool.key == p.key {
		if existing, ok := pool.items[item.resultAssetRef]; ok {
			thumb = existing.src
		}
	}
	a.openResultPreviewGallery(p.key, item, thumb, true, p.gallery, nextIdx)
}

func (a *App) closeResultPreview() {
	if p := a.results.preview; p != nil {
		p.cancel()
		a.results.preview = nil
	}
}

func (a *App) readResultAsset(ctx context.Context, key string, ref resultAssetRef, thumbnail bool) (turnresult.Content, error) {
	src := a.src.(resultReader)
	if ref.turn == "" {
		return src.TurnAttachment(ctx, key, ref.id, thumbnail)
	}
	reply, err := src.TurnResult(ctx, turnresult.Request{Key: key, TurnID: ref.turn, AssetID: ref.id, Thumbnail: thumbnail})
	if err != nil {
		return turnresult.Content{}, err
	}
	if reply.Content == nil {
		return turnresult.Content{}, turnresult.ErrNotFound
	}
	if ref.version != "" && reply.Content.Version != ref.version {
		return turnresult.Content{}, fmt.Errorf("图片版本已更新，请重新查看")
	}
	return *reply.Content, nil
}

func (a *App) updateResultPreview(p *resultPreview, update func()) {
	a.onMain(func() {
		if a.results.preview != p || p.ctx.Err() != nil {
			return
		}
		update()
		if a.win != nil {
			a.win.Invalidate()
		}
	})
}

func (a *App) loadResultPreview(p *resultPreview) {
	p.loading, p.loadErr = true, ""
	a.resultTask(p.ctx, func(ctx context.Context) {
		if p.localImage != "" {
			item := readPanelContent(p.localImage, false)
			a.onMain(func() {
				if a.results.preview != p || p.ctx.Err() != nil {
					return
				}
				p.loading = false
				if item.image != nil {
					p.image = item.image
					p.snapshot = &imageSnapshot{path: p.localImage, version: item.version}
				} else {
					p.loadErr = homeFirstText(item.message, "无法显示这张图片")
				}
				a.invalidate()
			})
			return
		}
		content, err := a.readResultAsset(ctx, p.key, p.resultAssetRef, false)
		var picture ui.ImageSource
		if err == nil && strings.HasPrefix(content.MIME, "image/") {
			picture, _ = decodeResultImage(content.Data)
		}
		var text *editor.State
		var truncated bool
		var rendered string
		if err == nil && picture == nil && utf8.Valid(content.Data) && bytes.IndexByte(content.Data, 0) < 0 &&
			(strings.HasPrefix(content.MIME, "text/") || strings.HasPrefix(content.MIME, "application/json")) {
			const maxPreview = 256 << 10
			data := content.Data
			if len(data) > maxPreview {
				data, truncated = data[:maxPreview], true
				for !utf8.Valid(data) {
					data = data[:len(data)-1]
				}
			}
			body := string(data)
			buf := editor.NewBuffer(body)
			if language := editor.LanguageFor(content.Name); language != nil {
				buf.SetLanguage(language)
			}
			text = &editor.State{Buffer: buf, ReadOnly: true, SoftWrap: true, NoScrollPastEnd: true}
			ext := strings.ToLower(filepath.Ext(content.Name))
			if strings.HasPrefix(strings.ToLower(content.MIME), "text/markdown") || ext == ".md" || ext == ".markdown" {
				rendered = body
			}
		}
		a.updateResultPreview(p, func() {
			p.loading = false
			if err != nil {
				p.loadErr = resultError(err)
				if resultPermissionDenied(err) {
					a.discardResultSession(p.key)
				}
				return
			}
			p.content, p.text, p.truncated = &content, text, truncated
			p.markdown = rendered
			p.format = 0
			if picture != nil || !p.fromThumbnail {
				preserve := p.image != nil && picture != nil
				p.image, p.fromThumbnail = picture, false
				if picture != nil {
					p.isImage = true
					p.view.syncSource(picture, preserve)
				} else {
					p.isImage = false
				}
			}
			if content.Name != "" {
				p.name = content.Name
			}
		})
	})
}

func (a *App) resultPreviewView(c *ui.Context) {
	p := a.results.preview
	if p == nil {
		return
	}
	if p.image != nil || p.isImage || p.localImage != "" {
		statusText := ""
		if p.fromThumbnail {
			if p.loading {
				statusText = "正在读取原图…"
			} else {
				statusText = "当前仅有缩略图"
			}
		}
		errText := p.loadErr
		if errText == "" {
			errText = p.saveErr
		}
		cfg := lightboxPresentation{
			open:           &p.open,
			name:           p.name,
			statusText:     statusText,
			errorText:      errText,
			loading:        p.loading,
			src:            p.image,
			preserveSource: true,
			view:           &p.view,
			index:          p.galleryIndex,
			total:          len(p.gallery),
			downloading:    p.saving,
		}
		if p.loadErr != "" {
			cfg.onRetry = func() { a.loadResultPreview(p) }
		}
		if p.localImage != "" {
			cfg.snapshot = p.snapshot
			cfg.onReload = func() { a.loadResultPreview(p) }
			cfg.onOpenSys = func() { a.openTarget(p.localImage) }
		}
		if p.content != nil {
			cfg.onDownload = func() { a.saveResultPreview(p) }
		}
		if len(p.gallery) > 1 {
			cfg.onPrev = func() { a.switchResultPreview(p, p.galleryIndex-1) }
			cfg.onNext = func() { a.switchResultPreview(p, p.galleryIndex+1) }
		}
		a.renderImageLightbox(c, cfg)
		if !p.open {
			a.closeResultPreview()
		}
		return
	}
	w, h := c.Size()
	t := c.Theme()
	ui.DialogBase(c, &p.open, func(back, panel ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, 0.48))
		panel.Column().Width(min(w-56, 900)).Height(min(h-56, 700)).Radius(12).Clip().
			Background(t.Surface).Children(func() {
			ui.Row(c).FillWidth().Padding(10, 14).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, p.name).FontSize(13).Bold().SingleLine().TruncateMiddle().Grow(1).MinWidth(0).Tooltip(p.name)
				if p.markdown != "" {
					ui.Segmented(c, &p.format, "预览", "源码").FontSize(11)
				}
				if ui.Button(c, "下载").Disabled(p.content == nil || p.saving).Clicked() {
					a.saveResultPreview(p)
				}
				if iconAction(c, xMark, "关闭预览", "关闭预览").Clicked() {
					p.open = false
				}
			})
			ui.Divider(c)
			if p.loadErr != "" {
				ui.Row(c).FillWidth().Gap(8).Padding(8, 14).AlignItems(ui.Center).Children(func() {
					ui.Text(c, p.loadErr).FontSize(11).TextColor(t.Warning).Grow(1)
					if ui.Button(c, "重试").Clicked() {
						a.loadResultPreview(p)
					}
				})
			}
			if p.saveErr != "" {
				ui.Text(c, p.saveErr).FontSize(11).TextColor(t.Warning).Padding(8, 14)
			}
			switch {
			case p.text != nil:
				if p.truncated {
					ui.Text(c, "预览已截断，可下载完整内容").Padding(6, 14).FontSize(11).TextColor(t.TextMuted)
				}
				if p.markdown != "" && p.format == 0 {
					if p.renderer.Theme == nil {
						p.renderer = markdown.Options{Theme: a.md.Theme, ShareSelection: true,
							LoadImage: func(string) (ui.ImageSource, error) { return nil, os.ErrNotExist }}
						applyMathOptions(&p.renderer)
					}
					ui.Scroll(c).Grow(1).MinHeight(0).FillWidth().TrackScroll(&p.scroll).Children(func() {
						ui.Column(c).FillWidth().Padding(12, 18).Children(func() {
							col := ui.Column(c).FillWidth()
							width := col.LayoutBounds().W
							col.Children(func() {
								cfg := mathInlineConfigFor(&p.renderer, markdownOptionSize(&p.renderer, c), width)
								markdown.View(c, mathSanitizeCachedWidth(p.markdown, cfg).text, &p.renderer).FillWidth()
							})
						})
					})
					return
				}
				if p.content != nil && strings.HasPrefix(strings.ToLower(p.content.MIME), "text/html") {
					ui.Text(c, "HTML 报告以源码显示，可下载后用浏览器打开").
						Padding(6, 14, 0, 14).FontSize(11).TextColor(t.TextMuted)
				}
				editor.View(c, p.text).Grow(1).MinHeight(0).FillWidth()
			case p.loading:
				ui.Text(c, "正在读取预览…").Padding(12, 14).FontSize(11).TextColor(t.TextMuted)
			case p.content != nil:
				ui.Text(c, "此格式可下载查看").Padding(12, 14).FontSize(11).TextColor(t.TextMuted)
			}

		})
	})
	if !p.open {
		a.closeResultPreview()
	}
}

func (a *App) saveResultPreview(p *resultPreview) {
	p.saving, p.saveErr = true, ""
	win, name := a.win, filepath.Base(p.name)
	go func() {
		path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{Parent: win, Title: "下载会话结果", DefaultPath: name})
		if path != "" && err == nil && p.ctx.Err() == nil {
			ctx, cancel := context.WithTimeout(p.ctx, 30*time.Second)
			// Recheck the session's access and the immutable published version
			// after the picker closes, before writing bytes outside the app.
			content, fetchErr := a.readResultAsset(ctx, p.key, p.resultAssetRef, false)
			cancel()
			err = fetchErr
			if err == nil && p.ctx.Err() == nil {
				err = os.WriteFile(path, content.Data, 0600)
			}
		}
		a.updateResultPreview(p, func() {
			p.saving = false
			if err != nil {
				p.saveErr = resultError(err)
				if resultPermissionDenied(err) {
					a.discardResultSession(p.key)
				}
			}
		})
	}()
}

func (a *App) resultPublishAction(c *ui.Context, p *turnResultPanel) {
	src, ok := a.src.(resultPublisher)
	if !ok || a.detail == nil || a.detail.Session.Remote {
		return
	}
	const label = "发布文件…"
	if !resultAction(c, filePublishMark, label, "", p.publishing).Width(28).Tooltip(label).Clicked() {
		return
	}
	p.publishing, p.assetErr = true, ""
	win, cwd := a.win, a.detail.Session.CWD
	go func() {
		asset, err := pickResultArtifact(p.ctx, win, cwd, p.key, p.turn, src)
		a.updateResultPanel(p, func() {
			p.publishing = false
			if err != nil {
				p.assetErr = resultError(err)
				return
			}
			res := p.summary
			if asset.ID != "" && !slices.ContainsFunc(res.Artifacts, func(item turnresult.Asset) bool { return item.ID == asset.ID }) {
				res.Artifacts = append(slices.Clone(res.Artifacts), asset)
				a.applyTurnResults(p.key, []turnresult.Update{{TurnID: p.turn, Result: res}})
			}
		})
	}()
}

func pickResultArtifact(ctx context.Context, win *mygo.Window, cwd, key, turn string, src resultPublisher) (turnresult.Asset, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent: win, Title: "发布本轮产物", DefaultPath: cwd, ButtonLabel: "选择",
	})
	if err != nil || len(paths) != 1 || ctx.Err() != nil {
		return turnresult.Asset{}, err
	}
	choice, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent: win, Title: "发布 " + filepath.Base(paths[0]) + "？",
		Message: "有权查看该会话的设备可以打开或下载这份文件。",
		Buttons: []string{"发布", "取消"}, DefaultButton: 0, CancelButton: 1,
	})
	if err != nil || choice.Button != 0 || ctx.Err() != nil {
		return turnresult.Asset{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return src.PublishTurnArtifact(ctx, turnresult.PublishRequest{Key: key, TurnID: turn, Path: paths[0]})
}

func (a *App) resultAssetsView(c *ui.Context, p *turnResultPanel) {
	t := c.Theme()
	images, artifacts := readyAssets(p.summary.Images), readyAssets(p.summary.Artifacts)
	if len(images) > 0 {
		ui.Column(c).FillWidth().Gap(6).Children(func() {
			ui.Text(c, "图片").FontSize(13).Bold()
			for _, image := range images {
				ui.Column(c).FillWidth().Gap(4).Children(func() {
					a.resultImage(c, resultGalleryItem{resultAssetRef{p.turn, image.ID, image.Version}, image.Name}, image.Status)
					if row, turn, block := a.findResultImage(p.turn, image.ID); block != nil &&
						ui.Button(c, "在对话中定位").AlignSelf(ui.Start).Tooltip(image.Name).Clicked() {
						a.goToResultImage(row, turn, block, image.ID)
						c.AnimationFrame()
					}
				})
			}
		})
	}
	if len(artifacts) == 0 {
		return
	}
	ui.Column(c).FillWidth().Gap(6).Children(func() {
		ui.Text(c, "已发布产物").FontSize(13).Bold()
		for _, asset := range artifacts {
			if p.selected != nil {
				if ui.Button(c, asset.Name).FillWidth().Padding(4, 5).SingleLine().TruncateMiddle().Tooltip(asset.Name + " · " + resultArtifactDetail(asset)).Clicked() {
					a.openResultPreview(p.key, p.turn, asset.ID, asset.Name, nil)
				}
				continue
			}
			ui.Row(c).FillWidth().Gap(7).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, resultArtifactMark(asset)).Size(15, 15).TextColor(t.TextMuted)
				if ui.Button(c, asset.Name).Grow(1).MinWidth(0).SingleLine().Tooltip(asset.Name).Clicked() {
					isImg := strings.HasPrefix(strings.ToLower(asset.MIME), "image/") || isImagePath(asset.Name) || strings.EqualFold(filepath.Ext(asset.Name), ".svg")
					a.openResultPreviewGallery(p.key, resultGalleryItem{resultAssetRef{turn: p.turn, id: asset.ID}, asset.Name}, nil, isImg, nil, 0)
				}
				ui.Text(c, resultArtifactDetail(asset)).FontSize(10).TextColor(t.TextMuted)
			})
		}
	})
}

func resultFileSize(size int64) string {
	if size >= 1<<20 {
		return fmt.Sprintf("%.1f MB", float64(size)/(1<<20))
	}
	if size >= 1<<10 {
		return fmt.Sprintf("%.1f KB", float64(size)/(1<<10))
	}
	return fmt.Sprintf("%d B", size)
}

func resultArtifactMark(asset turnresult.Asset) *ui.SVG {
	if strings.HasPrefix(strings.ToLower(asset.MIME), "image/") || isImagePath(asset.Name) {
		return imageMark
	}
	return fileMark
}

func resultArtifactKind(asset turnresult.Asset) string {
	mime := strings.ToLower(strings.TrimSpace(strings.Split(asset.MIME, ";")[0]))
	switch {
	case strings.HasPrefix(mime, "image/"):
		return "图片"
	case mime == "text/html":
		return "HTML"
	case mime == "text/markdown":
		return "Markdown"
	case mime == "application/json":
		return "JSON"
	case strings.HasPrefix(mime, "text/"):
		return "文本"
	}
	if ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(asset.Name)), "."); ext != "" {
		return strings.ToUpper(ext)
	}
	return "文件"
}

func resultArtifactDetail(asset turnresult.Asset) string {
	parts := []string{resultArtifactKind(asset)}
	if asset.Size > 0 {
		parts = append(parts, resultFileSize(asset.Size))
	}
	return strings.Join(parts, " · ")
}
