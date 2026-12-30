package view

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui"
)

const (
	localImageByteLimit  = 16 << 20
	localImagePixelLimit = 24_000_000
	thumbCacheMaxEdge    = 480
	imageCacheMaxPixels  = 32_000_000
	imageCacheMaxEntries = 64
)

type cachedImage struct {
	src    ui.ImageSource
	info   os.FileInfo
	pixels int64
	used   uint64
	frame  uint64
}

// splitImageFiles separates the harness's picture note from what the user
// typed: a "Local image files, to read with the Read tool:" line and the
// paths under it are metadata, and the pictures are shown instead.
func splitImageFiles(text string) (string, []string) {
	if strings.Contains(text, "Local image files:") {
		return splitPathNote(text, "Local image files:")
	}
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
		for i, path := range shown {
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
				chip.ContextMenu(func(m *ui.Menu) { a.messageFileMenu(c, m, s, "", path, 0) })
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
				Cursor(ui.CursorZoomIn).
				Background(tm.SurfaceHover).Tooltip(filepath.Base(path)).Children(func() {
				ui.Image(c, src).Width(width).Height(height).Fit(ui.Contain)
			})
			if thumb.Clicked() {
				a.openMessageImageGallery(s, paths, i, draft)
			}
			thumb.ContextMenu(func(m *ui.Menu) {
				if m.Item("放大预览").Chosen() {
					a.openMessageImageGallery(s, paths, i, draft)
				}
				if !draft && !s.Remote {
					if m.Item("在文件栏打开").Chosen() {
						a.openSessionFile(s, path)
					}
				}
				if !s.Remote {
					if m.Item("用系统应用打开").Chosen() {
						a.openTarget(path)
					}
					if m.Item(revealFileLabel()).Chosen() {
						a.revealFile(path)
					}
				}
				if m.Item("复制路径").Chosen() {
					c.WriteClipboard(path)
				}
			})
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

func (a *App) openMessageImageGallery(s model.Session, paths []string, index int, draft bool) {
	if !draft && s.Remote {
		if index >= 0 && index < len(paths) {
			a.openSessionFile(s, paths[index])
		}
		return
	}
	a.openLocalImageLightbox(s, paths, index, draft)
}

func (a *App) openMessageImage(s model.Session, path string, draft bool) {
	if draft {
		a.openLocalImageLightbox(s, []string{path}, 0, true)
	} else {
		a.openSessionFile(s, path)
	}
}

// loadImage decodes a thumbnail once and keeps it in a bounded LRU cache; a
// transcript or attachment strip is rebuilt on every refresh, and keeping
// raster thumbnails capped at thumbCacheMaxEdge avoids both memory bloat and
// eviction thrashing when multiple large images are attached simultaneously.
func (a *App) loadImage(path string) ui.ImageSource {
	if entry, ok := a.images[path]; ok {
		info, err := os.Stat(path)
		if err != nil {
			delete(a.images, path)
			return nil
		}
		if sameFileIdentity(entry.info, info) {
			a.imageUse++
			entry.used = a.imageUse
			if a.imageInFrame {
				entry.frame = a.imageFrame
			}
			a.images[path] = entry
			return entry.src
		}
		delete(a.images, path)
	}
	info, data, errText, _ := readLocalImageBytes(path)
	if errText != "" {
		return nil
	}
	src, pixels, errText := decodeLocalImageData(data, true)
	if errText != "" || src == nil {
		return nil
	}
	a.putCachedImage(path, cachedImage{
		src:    src,
		info:   info,
		pixels: pixels,
	})
	return src
}

// loadFullLocalImage always reads and validates the current file on disk at
// full resolution for the lightbox without retaining full-size bitmaps in the
// global thumbnail cache. missing is true only when the file no longer exists
// on disk, never when an existing file is corrupt or exceeds limits.
func (a *App) loadFullLocalImage(path string) (src ui.ImageSource, errText string, missing bool, version os.FileInfo) {
	info, data, errText, missing := readLocalImageBytes(path)
	if errText != "" {
		delete(a.images, path)
		return nil, errText, missing, nil
	}
	if entry, ok := a.images[path]; ok && !sameFileIdentity(entry.info, info) {
		delete(a.images, path)
	}
	src, _, errText = decodeLocalImageData(data, false)
	if errText != "" {
		delete(a.images, path)
		return nil, errText, false, nil
	}
	return src, "", false, info
}

func sameFileIdentity(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return false
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func readLocalImageBytes(path string) (info os.FileInfo, data []byte, errText string, missing bool) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, "无法加载此图片", errors.Is(err, os.ErrNotExist)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, "无法预览此路径", false
	}
	if info.Size() > localImageByteLimit {
		return nil, nil, "图片超过 16 MiB，无法预览", false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, "无法加载此图片", errors.Is(err, os.ErrNotExist)
	}
	defer f.Close()
	data, err = io.ReadAll(io.LimitReader(f, localImageByteLimit+1))
	if err != nil {
		return nil, nil, "无法加载此图片", false
	}
	if len(data) > localImageByteLimit {
		return nil, nil, "图片超过 16 MiB，无法预览", false
	}
	return info, data, "", false
}

func decodeLocalImageData(data []byte, thumbnail bool) (ui.ImageSource, int64, string) {
	if cfg, format, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > localImagePixelLimit {
			return nil, 0, "图片分辨率过高，无法预览"
		}
		if thumbnail && max(cfg.Width, cfg.Height) > thumbCacheMaxEdge {
			if bm, pixels, err := decodeThumbnailBitmap(data, format); err == nil {
				return bm, pixels, ""
			}
			return nil, 0, "无法解码此图片"
		}
		bm, err := ui.DecodeBitmap(data)
		if err != nil {
			return nil, 0, "无法解码此图片"
		}
		return bm, int64(cfg.Width) * int64(cfg.Height), ""
	}
	if svg, err := ui.ParseSVG(data); err == nil {
		w, h := ui.ImageSize(svg)
		if w > 0 && h > 0 {
			return svg, 0, ""
		}
	}
	return nil, 0, "无法预览此图片格式"
}

func decodeThumbnailBitmap(data []byte, format string) (*ui.Bitmap, int64, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, 0, err
	}
	b := img.Bounds()
	bw, bh := b.Dx(), b.Dy()
	if bw <= 0 || bh <= 0 {
		return nil, 0, errors.New("empty image")
	}
	scale := float64(thumbCacheMaxEdge) / float64(max(bw, bh))
	tw := max(1, int(math.Round(float64(bw)*scale)))
	th := max(1, int(math.Round(float64(bh)*scale)))
	dst := downsampleAreaBox(img, tw, th)
	if format == "jpeg" {
		if orient := jpegEXIFOrientation(data); orient >= 2 && orient <= 8 {
			dst = applyEXIFOrientation(dst, orient)
		}
	}
	db := dst.Bounds()
	return ui.NewBitmap(dst), int64(db.Dx()) * int64(db.Dy()), nil
}

type areaSpan struct {
	start  int
	end    int
	wFirst float64
	wLast  float64
	invLen float64
}

func buildAreaSpans(srcLen, dstLen int) []areaSpan {
	spans := make([]areaSpan, dstLen)
	scale := float64(srcLen) / float64(dstLen)
	for i := 0; i < dstLen; i++ {
		f0 := float64(i) * scale
		f1 := float64(i+1) * scale
		if i == dstLen-1 {
			f1 = float64(srcLen)
		}
		start := int(math.Floor(f0))
		if start < 0 {
			start = 0
		} else if start >= srcLen {
			start = srcLen - 1
		}
		end := int(math.Ceil(f1)) - 1
		if end < start {
			end = start
		} else if end >= srcLen {
			end = srcLen - 1
		}
		if end > start && f1-float64(end) <= 1e-12 {
			end--
		}
		if start == end {
			spans[i] = areaSpan{start: start, end: start, wFirst: 1, invLen: 1}
			continue
		}
		wFirst := min(1.0, max(0.0, float64(start+1)-f0))
		wLast := min(1.0, max(0.0, f1-float64(end)))
		wSum := wFirst + float64(end-start-1) + wLast
		if wSum <= 0 {
			spans[i] = areaSpan{start: start, end: start, wFirst: 1, invLen: 1}
			continue
		}
		spans[i] = areaSpan{
			start:  start,
			end:    end,
			wFirst: wFirst,
			wLast:  wLast,
			invLen: 1.0 / wSum,
		}
	}
	return spans
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}

func writeRGBARow(dst *image.RGBA, y int, buf []float64, invLen float64) {
	row := y * dst.Stride
	n := len(buf) / 4
	for x := 0; x < n; x++ {
		si := x * 4
		di := row + x*4
		a := clampByte(buf[si+3] * invLen)
		r := clampByte(buf[si] * invLen)
		g := clampByte(buf[si+1] * invLen)
		b := clampByte(buf[si+2] * invLen)
		if r > a {
			r = a
		}
		if g > a {
			g = a
		}
		if b > a {
			b = a
		}
		dst.Pix[di] = r
		dst.Pix[di+1] = g
		dst.Pix[di+2] = b
		dst.Pix[di+3] = a
	}
}

func ycbcrHorizontalShift(src *image.YCbCr, minX int) int {
	if minX != 0 || src.Rect.Min.X != 0 {
		return -1
	}
	switch src.SubsampleRatio {
	case image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio440:
		return 0
	case image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420:
		return 1
	case image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410:
		return 2
	default:
		return -1
	}
}

func downsampleRowRGBA(src *image.RGBA, minX, srcY int, xSpans []areaSpan, out []float64) {
	base := (srcY-src.Rect.Min.Y)*src.Stride + (minX-src.Rect.Min.X)*4
	pix := src.Pix
	for x, xs := range xSpans {
		di := x * 4
		if xs.start == xs.end {
			off := base + xs.start*4
			out[di] = float64(pix[off])
			out[di+1] = float64(pix[off+1])
			out[di+2] = float64(pix[off+2])
			out[di+3] = float64(pix[off+3])
			continue
		}
		off := base + xs.start*4
		sr := float64(pix[off]) * xs.wFirst
		sg := float64(pix[off+1]) * xs.wFirst
		sb := float64(pix[off+2]) * xs.wFirst
		sa := float64(pix[off+3]) * xs.wFirst
		var ir, ig, ib, ia uint64
		for sx := xs.start + 1; sx < xs.end; sx++ {
			off = base + sx*4
			ir += uint64(pix[off])
			ig += uint64(pix[off+1])
			ib += uint64(pix[off+2])
			ia += uint64(pix[off+3])
		}
		off = base + xs.end*4
		sr += float64(ir) + float64(pix[off])*xs.wLast
		sg += float64(ig) + float64(pix[off+1])*xs.wLast
		sb += float64(ib) + float64(pix[off+2])*xs.wLast
		sa += float64(ia) + float64(pix[off+3])*xs.wLast
		out[di] = sr * xs.invLen
		out[di+1] = sg * xs.invLen
		out[di+2] = sb * xs.invLen
		out[di+3] = sa * xs.invLen
	}
}

func downsampleRowNRGBA(src *image.NRGBA, minX, srcY int, xSpans []areaSpan, out []float64) {
	base := (srcY-src.Rect.Min.Y)*src.Stride + (minX-src.Rect.Min.X)*4
	pix := src.Pix
	for x, xs := range xSpans {
		di := x * 4
		if xs.start == xs.end {
			off := base + xs.start*4
			a := float64(pix[off+3])
			af := a * (1.0 / 255.0)
			out[di] = float64(pix[off]) * af
			out[di+1] = float64(pix[off+1]) * af
			out[di+2] = float64(pix[off+2]) * af
			out[di+3] = a
			continue
		}
		off := base + xs.start*4
		a0 := float64(pix[off+3])
		w0 := xs.wFirst * a0
		sr := float64(pix[off]) * w0
		sg := float64(pix[off+1]) * w0
		sb := float64(pix[off+2]) * w0
		sa := w0
		var ir, ig, ib, ia uint64
		for sx := xs.start + 1; sx < xs.end; sx++ {
			off = base + sx*4
			a := uint64(pix[off+3])
			ir += uint64(pix[off]) * a
			ig += uint64(pix[off+1]) * a
			ib += uint64(pix[off+2]) * a
			ia += a
		}
		off = base + xs.end*4
		a1 := float64(pix[off+3])
		w1 := xs.wLast * a1
		sr += float64(ir) + float64(pix[off])*w1
		sg += float64(ig) + float64(pix[off+1])*w1
		sb += float64(ib) + float64(pix[off+2])*w1
		sa += float64(ia) + w1
		rgbScale := xs.invLen * (1.0 / 255.0)
		out[di] = sr * rgbScale
		out[di+1] = sg * rgbScale
		out[di+2] = sb * rgbScale
		out[di+3] = sa * xs.invLen
	}
}

func downsampleRowYCbCr(src *image.YCbCr, minX, srcY int, xSpans []areaSpan, out []float64) {
	yBase := src.YOffset(minX, srcY)
	yPix := src.Y
	cbPix := src.Cb
	crPix := src.Cr
	shift := ycbcrHorizontalShift(src, minX)
	if shift >= 0 {
		cBase := src.COffset(0, srcY)
		for x, xs := range xSpans {
			di := x * 4
			if xs.start == xs.end {
				ci := cBase + (xs.start >> shift)
				r, g, b := color.YCbCrToRGB(yPix[yBase+xs.start], cbPix[ci], crPix[ci])
				out[di] = float64(r)
				out[di+1] = float64(g)
				out[di+2] = float64(b)
				out[di+3] = 255
				continue
			}
			ci := cBase + (xs.start >> shift)
			r, g, b := color.YCbCrToRGB(yPix[yBase+xs.start], cbPix[ci], crPix[ci])
			sr := float64(r) * xs.wFirst
			sg := float64(g) * xs.wFirst
			sb := float64(b) * xs.wFirst
			var ir, ig, ib uint64
			for sx := xs.start + 1; sx < xs.end; sx++ {
				ci = cBase + (sx >> shift)
				r, g, b = color.YCbCrToRGB(yPix[yBase+sx], cbPix[ci], crPix[ci])
				ir += uint64(r)
				ig += uint64(g)
				ib += uint64(b)
			}
			ci = cBase + (xs.end >> shift)
			r, g, b = color.YCbCrToRGB(yPix[yBase+xs.end], cbPix[ci], crPix[ci])
			sr += float64(ir) + float64(r)*xs.wLast
			sg += float64(ig) + float64(g)*xs.wLast
			sb += float64(ib) + float64(b)*xs.wLast
			out[di] = sr * xs.invLen
			out[di+1] = sg * xs.invLen
			out[di+2] = sb * xs.invLen
			out[di+3] = 255
		}
		return
	}
	for x, xs := range xSpans {
		di := x * 4
		if xs.start == xs.end {
			ci := src.COffset(minX+xs.start, srcY)
			r, g, b := color.YCbCrToRGB(yPix[yBase+xs.start], cbPix[ci], crPix[ci])
			out[di] = float64(r)
			out[di+1] = float64(g)
			out[di+2] = float64(b)
			out[di+3] = 255
			continue
		}
		ci := src.COffset(minX+xs.start, srcY)
		r, g, b := color.YCbCrToRGB(yPix[yBase+xs.start], cbPix[ci], crPix[ci])
		sr := float64(r) * xs.wFirst
		sg := float64(g) * xs.wFirst
		sb := float64(b) * xs.wFirst
		var ir, ig, ib uint64
		for sx := xs.start + 1; sx < xs.end; sx++ {
			ci = src.COffset(minX+sx, srcY)
			r, g, b = color.YCbCrToRGB(yPix[yBase+sx], cbPix[ci], crPix[ci])
			ir += uint64(r)
			ig += uint64(g)
			ib += uint64(b)
		}
		ci = src.COffset(minX+xs.end, srcY)
		r, g, b = color.YCbCrToRGB(yPix[yBase+xs.end], cbPix[ci], crPix[ci])
		sr += float64(ir) + float64(r)*xs.wLast
		sg += float64(ig) + float64(g)*xs.wLast
		sb += float64(ib) + float64(b)*xs.wLast
		out[di] = sr * xs.invLen
		out[di+1] = sg * xs.invLen
		out[di+2] = sb * xs.invLen
		out[di+3] = 255
	}
}

func downsampleRowNYCbCrA(src *image.NYCbCrA, minX, srcY int, xSpans []areaSpan, out []float64) {
	yBase := src.YOffset(minX, srcY)
	aBase := src.AOffset(minX, srcY)
	yPix := src.Y
	cbPix := src.Cb
	crPix := src.Cr
	aPix := src.A
	shift := ycbcrHorizontalShift(&src.YCbCr, minX)
	cBase := 0
	if shift >= 0 {
		cBase = src.COffset(0, srcY)
	}
	for x, xs := range xSpans {
		di := x * 4
		var ci int
		if shift >= 0 {
			ci = cBase + (xs.start >> shift)
		} else {
			ci = src.COffset(minX+xs.start, srcY)
		}
		if xs.start == xs.end {
			r, g, b := color.YCbCrToRGB(yPix[yBase+xs.start], cbPix[ci], crPix[ci])
			a := float64(aPix[aBase+xs.start])
			af := a * (1.0 / 255.0)
			out[di] = float64(r) * af
			out[di+1] = float64(g) * af
			out[di+2] = float64(b) * af
			out[di+3] = a
			continue
		}
		r, g, b := color.YCbCrToRGB(yPix[yBase+xs.start], cbPix[ci], crPix[ci])
		w0 := xs.wFirst * float64(aPix[aBase+xs.start])
		sr := float64(r) * w0
		sg := float64(g) * w0
		sb := float64(b) * w0
		sa := w0
		var ir, ig, ib, ia uint64
		for sx := xs.start + 1; sx < xs.end; sx++ {
			if shift >= 0 {
				ci = cBase + (sx >> shift)
			} else {
				ci = src.COffset(minX+sx, srcY)
			}
			r, g, b = color.YCbCrToRGB(yPix[yBase+sx], cbPix[ci], crPix[ci])
			a := uint64(aPix[aBase+sx])
			ir += uint64(r) * a
			ig += uint64(g) * a
			ib += uint64(b) * a
			ia += a
		}
		if shift >= 0 {
			ci = cBase + (xs.end >> shift)
		} else {
			ci = src.COffset(minX+xs.end, srcY)
		}
		r, g, b = color.YCbCrToRGB(yPix[yBase+xs.end], cbPix[ci], crPix[ci])
		w1 := xs.wLast * float64(aPix[aBase+xs.end])
		sr += float64(ir) + float64(r)*w1
		sg += float64(ig) + float64(g)*w1
		sb += float64(ib) + float64(b)*w1
		sa += float64(ia) + w1
		rgbScale := xs.invLen * (1.0 / 255.0)
		out[di] = sr * rgbScale
		out[di+1] = sg * rgbScale
		out[di+2] = sb * rgbScale
		out[di+3] = sa * xs.invLen
	}
}

func downsampleRowGray(src *image.Gray, minX, srcY int, xSpans []areaSpan, out []float64) {
	base := (srcY-src.Rect.Min.Y)*src.Stride + (minX - src.Rect.Min.X)
	pix := src.Pix
	for x, xs := range xSpans {
		di := x * 4
		if xs.start == xs.end {
			v := float64(pix[base+xs.start])
			out[di], out[di+1], out[di+2], out[di+3] = v, v, v, 255
			continue
		}
		sv := float64(pix[base+xs.start]) * xs.wFirst
		var iv uint64
		for sx := xs.start + 1; sx < xs.end; sx++ {
			iv += uint64(pix[base+sx])
		}
		sv += float64(iv) + float64(pix[base+xs.end])*xs.wLast
		v := sv * xs.invLen
		out[di], out[di+1], out[di+2], out[di+3] = v, v, v, 255
	}
}

func downsampleRowPaletted(src *image.Paletted, palTable [][4]float64, minX, srcY int, xSpans []areaSpan, out []float64) {
	base := (srcY-src.Rect.Min.Y)*src.Stride + (minX - src.Rect.Min.X)
	pix := src.Pix
	palLen := len(palTable)
	entry := func(sx int) [4]float64 {
		idx := int(pix[base+sx])
		if idx < palLen {
			return palTable[idx]
		}
		return [4]float64{}
	}
	for x, xs := range xSpans {
		di := x * 4
		if xs.start == xs.end {
			p := entry(xs.start)
			out[di], out[di+1], out[di+2], out[di+3] = p[0], p[1], p[2], p[3]
			continue
		}
		p0 := entry(xs.start)
		sr := p0[0] * xs.wFirst
		sg := p0[1] * xs.wFirst
		sb := p0[2] * xs.wFirst
		sa := p0[3] * xs.wFirst
		for sx := xs.start + 1; sx < xs.end; sx++ {
			p := entry(sx)
			sr += p[0]
			sg += p[1]
			sb += p[2]
			sa += p[3]
		}
		p1 := entry(xs.end)
		sr += p1[0] * xs.wLast
		sg += p1[1] * xs.wLast
		sb += p1[2] * xs.wLast
		sa += p1[3] * xs.wLast
		out[di] = sr * xs.invLen
		out[di+1] = sg * xs.invLen
		out[di+2] = sb * xs.invLen
		out[di+3] = sa * xs.invLen
	}
}

func downsampleRowNRGBA64(src *image.NRGBA64, minX, srcY int, xSpans []areaSpan, out []float64) {
	const (
		inv257       = 1.0 / 257.0
		inv65535x257 = 1.0 / (65535.0 * 257.0)
	)
	base := (srcY-src.Rect.Min.Y)*src.Stride + (minX-src.Rect.Min.X)*8
	pix := src.Pix
	for x, xs := range xSpans {
		di := x * 4
		if xs.start == xs.end {
			off := base + xs.start*8
			r := float64(uint32(pix[off])<<8 | uint32(pix[off+1]))
			g := float64(uint32(pix[off+2])<<8 | uint32(pix[off+3]))
			b := float64(uint32(pix[off+4])<<8 | uint32(pix[off+5]))
			a := float64(uint32(pix[off+6])<<8 | uint32(pix[off+7]))
			af := a * inv65535x257
			out[di] = r * af
			out[di+1] = g * af
			out[di+2] = b * af
			out[di+3] = a * inv257
			continue
		}
		off := base + xs.start*8
		a0 := float64(uint32(pix[off+6])<<8 | uint32(pix[off+7]))
		w0 := xs.wFirst * a0
		sr := float64(uint32(pix[off])<<8|uint32(pix[off+1])) * w0
		sg := float64(uint32(pix[off+2])<<8|uint32(pix[off+3])) * w0
		sb := float64(uint32(pix[off+4])<<8|uint32(pix[off+5])) * w0
		sa := w0
		var ir, ig, ib, ia uint64
		for sx := xs.start + 1; sx < xs.end; sx++ {
			off = base + sx*8
			a := uint64(pix[off+6])<<8 | uint64(pix[off+7])
			ir += (uint64(pix[off])<<8 | uint64(pix[off+1])) * a
			ig += (uint64(pix[off+2])<<8 | uint64(pix[off+3])) * a
			ib += (uint64(pix[off+4])<<8 | uint64(pix[off+5])) * a
			ia += a
		}
		off = base + xs.end*8
		a1 := float64(uint32(pix[off+6])<<8 | uint32(pix[off+7]))
		w1 := xs.wLast * a1
		sr += float64(ir) + float64(uint32(pix[off])<<8|uint32(pix[off+1]))*w1
		sg += float64(ig) + float64(uint32(pix[off+2])<<8|uint32(pix[off+3]))*w1
		sb += float64(ib) + float64(uint32(pix[off+4])<<8|uint32(pix[off+5]))*w1
		sa += float64(ia) + w1
		rgbScale := xs.invLen * inv65535x257
		aScale := xs.invLen * inv257
		out[di] = sr * rgbScale
		out[di+1] = sg * rgbScale
		out[di+2] = sb * rgbScale
		out[di+3] = sa * aScale
	}
}

func downsampleRowRGBA64(src *image.RGBA64, minX, srcY int, xSpans []areaSpan, out []float64) {
	const inv257 = 1.0 / 257.0
	base := (srcY-src.Rect.Min.Y)*src.Stride + (minX-src.Rect.Min.X)*8
	pix := src.Pix
	for x, xs := range xSpans {
		di := x * 4
		if xs.start == xs.end {
			off := base + xs.start*8
			out[di] = float64(uint32(pix[off])<<8|uint32(pix[off+1])) * inv257
			out[di+1] = float64(uint32(pix[off+2])<<8|uint32(pix[off+3])) * inv257
			out[di+2] = float64(uint32(pix[off+4])<<8|uint32(pix[off+5])) * inv257
			out[di+3] = float64(uint32(pix[off+6])<<8|uint32(pix[off+7])) * inv257
			continue
		}
		off := base + xs.start*8
		sr := float64(uint32(pix[off])<<8|uint32(pix[off+1])) * xs.wFirst
		sg := float64(uint32(pix[off+2])<<8|uint32(pix[off+3])) * xs.wFirst
		sb := float64(uint32(pix[off+4])<<8|uint32(pix[off+5])) * xs.wFirst
		sa := float64(uint32(pix[off+6])<<8|uint32(pix[off+7])) * xs.wFirst
		var ir, ig, ib, ia uint64
		for sx := xs.start + 1; sx < xs.end; sx++ {
			off = base + sx*8
			ir += uint64(pix[off])<<8 | uint64(pix[off+1])
			ig += uint64(pix[off+2])<<8 | uint64(pix[off+3])
			ib += uint64(pix[off+4])<<8 | uint64(pix[off+5])
			ia += uint64(pix[off+6])<<8 | uint64(pix[off+7])
		}
		off = base + xs.end*8
		sr += float64(ir) + float64(uint32(pix[off])<<8|uint32(pix[off+1]))*xs.wLast
		sg += float64(ig) + float64(uint32(pix[off+2])<<8|uint32(pix[off+3]))*xs.wLast
		sb += float64(ib) + float64(uint32(pix[off+4])<<8|uint32(pix[off+5]))*xs.wLast
		sa += float64(ia) + float64(uint32(pix[off+6])<<8|uint32(pix[off+7]))*xs.wLast
		scale := xs.invLen * inv257
		out[di] = sr * scale
		out[di+1] = sg * scale
		out[di+2] = sb * scale
		out[di+3] = sa * scale
	}
}

func downsampleRowGray16(src *image.Gray16, minX, srcY int, xSpans []areaSpan, out []float64) {
	const inv257 = 1.0 / 257.0
	base := (srcY-src.Rect.Min.Y)*src.Stride + (minX-src.Rect.Min.X)*2
	pix := src.Pix
	for x, xs := range xSpans {
		di := x * 4
		if xs.start == xs.end {
			off := base + xs.start*2
			v := float64(uint32(pix[off])<<8|uint32(pix[off+1])) * inv257
			out[di], out[di+1], out[di+2], out[di+3] = v, v, v, 255
			continue
		}
		off := base + xs.start*2
		sv := float64(uint32(pix[off])<<8|uint32(pix[off+1])) * xs.wFirst
		var iv uint64
		for sx := xs.start + 1; sx < xs.end; sx++ {
			off = base + sx*2
			iv += uint64(pix[off])<<8 | uint64(pix[off+1])
		}
		off = base + xs.end*2
		sv += float64(iv) + float64(uint32(pix[off])<<8|uint32(pix[off+1]))*xs.wLast
		v := sv * (xs.invLen * inv257)
		out[di], out[di+1], out[di+2], out[di+3] = v, v, v, 255
	}
}

func downsampleRowCMYK(src *image.CMYK, minX, srcY int, xSpans []areaSpan, out []float64) {
	base := (srcY-src.Rect.Min.Y)*src.Stride + (minX-src.Rect.Min.X)*4
	pix := src.Pix
	for x, xs := range xSpans {
		di := x * 4
		if xs.start == xs.end {
			off := base + xs.start*4
			r, g, b := color.CMYKToRGB(pix[off], pix[off+1], pix[off+2], pix[off+3])
			out[di] = float64(r)
			out[di+1] = float64(g)
			out[di+2] = float64(b)
			out[di+3] = 255
			continue
		}
		off := base + xs.start*4
		r, g, b := color.CMYKToRGB(pix[off], pix[off+1], pix[off+2], pix[off+3])
		sr := float64(r) * xs.wFirst
		sg := float64(g) * xs.wFirst
		sb := float64(b) * xs.wFirst
		var ir, ig, ib uint64
		for sx := xs.start + 1; sx < xs.end; sx++ {
			off = base + sx*4
			r, g, b = color.CMYKToRGB(pix[off], pix[off+1], pix[off+2], pix[off+3])
			ir += uint64(r)
			ig += uint64(g)
			ib += uint64(b)
		}
		off = base + xs.end*4
		r, g, b = color.CMYKToRGB(pix[off], pix[off+1], pix[off+2], pix[off+3])
		sr += float64(ir) + float64(r)*xs.wLast
		sg += float64(ig) + float64(g)*xs.wLast
		sb += float64(ib) + float64(b)*xs.wLast
		out[di] = sr * xs.invLen
		out[di+1] = sg * xs.invLen
		out[di+2] = sb * xs.invLen
		out[di+3] = 255
	}
}

func downsampleRowGeneric(src image.Image, minX, srcY int, xSpans []areaSpan, out []float64) {
	const inv257 = 1.0 / 257.0
	for x, xs := range xSpans {
		di := x * 4
		if xs.start == xs.end {
			r, g, b, a := src.At(minX+xs.start, srcY).RGBA()
			out[di] = float64(r) * inv257
			out[di+1] = float64(g) * inv257
			out[di+2] = float64(b) * inv257
			out[di+3] = float64(a) * inv257
			continue
		}
		r, g, b, a := src.At(minX+xs.start, srcY).RGBA()
		sr := float64(r) * xs.wFirst
		sg := float64(g) * xs.wFirst
		sb := float64(b) * xs.wFirst
		sa := float64(a) * xs.wFirst
		var ir, ig, ib, ia uint64
		for sx := xs.start + 1; sx < xs.end; sx++ {
			r, g, b, a = src.At(minX+sx, srcY).RGBA()
			ir += uint64(r)
			ig += uint64(g)
			ib += uint64(b)
			ia += uint64(a)
		}
		r, g, b, a = src.At(minX+xs.end, srcY).RGBA()
		sr += float64(ir) + float64(r)*xs.wLast
		sg += float64(ig) + float64(g)*xs.wLast
		sb += float64(ib) + float64(b)*xs.wLast
		sa += float64(ia) + float64(a)*xs.wLast
		scale := xs.invLen * inv257
		out[di] = sr * scale
		out[di+1] = sg * scale
		out[di+2] = sb * scale
		out[di+3] = sa * scale
	}
}

// downsampleAreaBox shrinks img to tw x th with exact fractional area-weighted
// box filtering in premultiplied RGBA space so non-integer ratios preserve both
// stripe luminance and edge transparency without per-pixel interface boxing.
func downsampleAreaBox(img image.Image, tw, th int) *image.RGBA {
	b := img.Bounds()
	bw, bh := b.Dx(), b.Dy()
	if bw <= 0 || bh <= 0 || tw <= 0 || th <= 0 {
		return image.NewRGBA(image.Rect(0, 0, max(0, tw), max(0, th)))
	}
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	xSpans := buildAreaSpans(bw, tw)
	ySpans := buildAreaSpans(bh, th)
	rowBuf := make([]float64, tw*4)
	accBuf := make([]float64, tw*4)

	var palTable [][4]float64
	if pal, ok := img.(*image.Paletted); ok {
		palTable = make([][4]float64, len(pal.Palette))
		const inv257 = 1.0 / 257.0
		for i, c := range pal.Palette {
			r, g, bl, a := c.RGBA()
			palTable[i] = [4]float64{
				float64(r) * inv257,
				float64(g) * inv257,
				float64(bl) * inv257,
				float64(a) * inv257,
			}
		}
	}

	cachedRow := -1
	loadRow := func(sy int) {
		if sy == cachedRow {
			return
		}
		srcY := b.Min.Y + sy
		switch src := img.(type) {
		case *image.RGBA:
			downsampleRowRGBA(src, b.Min.X, srcY, xSpans, rowBuf)
		case *image.NRGBA:
			downsampleRowNRGBA(src, b.Min.X, srcY, xSpans, rowBuf)
		case *image.NRGBA64:
			downsampleRowNRGBA64(src, b.Min.X, srcY, xSpans, rowBuf)
		case *image.RGBA64:
			downsampleRowRGBA64(src, b.Min.X, srcY, xSpans, rowBuf)
		case *image.YCbCr:
			downsampleRowYCbCr(src, b.Min.X, srcY, xSpans, rowBuf)
		case *image.NYCbCrA:
			downsampleRowNYCbCrA(src, b.Min.X, srcY, xSpans, rowBuf)
		case *image.Gray:
			downsampleRowGray(src, b.Min.X, srcY, xSpans, rowBuf)
		case *image.Gray16:
			downsampleRowGray16(src, b.Min.X, srcY, xSpans, rowBuf)
		case *image.CMYK:
			downsampleRowCMYK(src, b.Min.X, srcY, xSpans, rowBuf)
		case *image.Paletted:
			downsampleRowPaletted(src, palTable, b.Min.X, srcY, xSpans, rowBuf)
		default:
			downsampleRowGeneric(img, b.Min.X, srcY, xSpans, rowBuf)
		}
		cachedRow = sy
	}

	for y := 0; y < th; y++ {
		ys := ySpans[y]
		if ys.start == ys.end {
			loadRow(ys.start)
			writeRGBARow(dst, y, rowBuf, 1.0)
			continue
		}
		loadRow(ys.start)
		for i, v := range rowBuf {
			accBuf[i] = v * ys.wFirst
		}
		for sy := ys.start + 1; sy < ys.end; sy++ {
			loadRow(sy)
			for i, v := range rowBuf {
				accBuf[i] += v
			}
		}
		loadRow(ys.end)
		for i, v := range rowBuf {
			accBuf[i] += v * ys.wLast
		}
		writeRGBARow(dst, y, accBuf, ys.invLen)
	}
	return dst
}

func applyEXIFOrientation(src *image.RGBA, orient int) *image.RGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dstW, dstH := w, h
	if orient >= 5 && orient <= 8 {
		dstW, dstH = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch orient {
			case 2:
				dx, dy = w-1-x, y
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dx, dy = x, h-1-y
			case 5:
				dx, dy = y, x
			case 6:
				dx, dy = h-1-y, x
			case 7:
				dx, dy = h-1-y, w-1-x
			case 8:
				dx, dy = y, w-1-x
			default:
				dx, dy = x, y
			}
			si := y*src.Stride + x*4
			di := dy*dst.Stride + dx*4
			copy(dst.Pix[di:di+4], src.Pix[si:si+4])
		}
	}
	return dst
}

// jpegEXIFOrientation mirrors mygo/ui.DecodeBitmap's EXIF parser so downsampled
// thumbnails always match the orientation displayed by the lightbox and file panel.
func jpegEXIFOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return 1
	}
	for i := 2; i+4 <= len(data); {
		if data[i] != 0xff {
			return 1
		}
		marker, segLen := data[i+1], int(binary.BigEndian.Uint16(data[i+2:i+4]))
		if marker == 0xda || segLen < 2 || i+2+segLen > len(data) {
			return 1
		}
		seg := data[i+4 : i+2+segLen]
		if marker == 0xe1 && len(seg) > 14 && bytes.Equal(seg[:6], []byte("Exif\x00\x00")) {
			tiff := seg[6:]
			var bo binary.ByteOrder
			switch {
			case tiff[0] == 'I' && tiff[1] == 'I':
				bo = binary.LittleEndian
			case tiff[0] == 'M' && tiff[1] == 'M':
				bo = binary.BigEndian
			default:
				return 1
			}
			ifd := int(bo.Uint32(tiff[4:8]))
			if ifd < 8 || ifd+2 > len(tiff) {
				return 1
			}
			n := int(bo.Uint16(tiff[ifd : ifd+2]))
			for e := ifd + 2; e+12 <= len(tiff) && n > 0; e, n = e+12, n-1 {
				if bo.Uint16(tiff[e:e+2]) == 0x0112 && bo.Uint16(tiff[e+2:e+4]) == 3 {
					if o := int(bo.Uint16(tiff[e+8 : e+10])); o >= 1 && o <= 8 {
						return o
					}
					return 1
				}
			}
			return 1
		}
		i += 2 + segLen
	}
	return 1
}

func (a *App) putCachedImage(path string, entry cachedImage) {
	a.imageUse++
	entry.used = a.imageUse
	if a.imageInFrame {
		entry.frame = a.imageFrame
	} else {
		entry.frame = 0
	}
	a.images[path] = entry
	if !a.imageInFrame {
		a.trimImageCache(path, 0)
	}
}

func (a *App) trimImageCache(keep string, pinFrame uint64) {
	if len(a.images) == 0 {
		return
	}
	var totalPixels int64
	for _, item := range a.images {
		totalPixels += item.pixels
	}
	for len(a.images) > imageCacheMaxEntries || (totalPixels > imageCacheMaxPixels && len(a.images) > 1) {
		var (
			victim  string
			oldest  uint64
			hasVict bool
		)
		for key, item := range a.images {
			if keep != "" && key == keep {
				continue
			}
			// Keep entries rendered in the current frame pinned while trimming
			// at end-of-frame so visible thumbnails never thrash across frames.
			if pinFrame > 0 && item.frame == pinFrame {
				continue
			}
			if !hasVict || item.used < oldest {
				victim, oldest, hasVict = key, item.used, true
			}
		}
		if !hasVict {
			break
		}
		totalPixels -= a.images[victim].pixels
		delete(a.images, victim)
	}
}
