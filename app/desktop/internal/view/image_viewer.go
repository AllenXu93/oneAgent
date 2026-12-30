package view

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

var (
	zoomOutMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" d="M5 12h14"/>
</svg>`))

	zoomInMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" d="M12 5v14M5 12h14"/>
</svg>`))

	rotateCWMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" d="M20 12a8 8 0 1 1-2.34-5.66L20 8.7"/>
<path fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" d="M20 4v4.7h-4.7"/>
</svg>`))

	expandMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" d="M15 4h5v5M9 20H4v-5M20 4l-6 6M4 20l6-6"/>
</svg>`))

	closeMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" d="M6 6l12 12M18 6 6 18"/>
</svg>`))

	chevronLeftMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<path fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round" d="M15 6l-6 6 6 6"/>
</svg>`))
)

var imageZoomSteps = []float32{
	0.10, 0.25, 0.33, 0.50, 0.67, 0.75, 1.0,
	1.25, 1.5, 2.0, 3.0, 4.0, 6.0, 8.0, 12.0, 16.0,
}

const (
	imageMaxZoomScale   float32 = 16.0
	imageSVGMaxSafeDIPs float32 = 1360.0
)

// imageViewport tracks zoom, pan, and rotation for an interactive image surface.
// It is shared between the Codex-style frameless lightbox and the file panel's
// embedded image preview.
type imageViewport struct {
	src         ui.ImageSource
	srcW, srcH  float32
	initialized bool
	lightbox    bool

	fit      bool
	scale    float32
	panX     float32
	panY     float32
	rotation int // 0, 90, 180, 270 clockwise

	viewW, viewH float32

	dragging       bool
	dragMoved      bool
	dragStartX     float32
	dragStartY     float32
	dragPanX       float32
	dragPanY       float32
	downOutside    bool
	clickedOutside bool
}

func (v *imageViewport) reset() {
	v.fit = true
	v.scale = 0
	v.panX, v.panY = 0, 0
	v.rotation = 0
	v.dragging, v.dragMoved = false, false
	v.downOutside, v.clickedOutside = false, false
}

// syncSource attaches src to the viewport. When preserveView is true (such as
// upgrading a thumbnail to the full image or reloading an edited file on disk),
// the user's current screen scale, pan, and rotation are preserved seamlessly.
func (v *imageViewport) syncSource(src ui.ImageSource, preserveView bool) {
	w, h := ui.ImageSize(src)
	if !v.initialized {
		v.src, v.srcW, v.srcH = src, w, h
		v.initialized = true
		v.reset()
		return
	}
	if src == v.src && w == v.srcW && h == v.srcH {
		return
	}
	if preserveView && v.srcW > 0 && v.srcH > 0 && w > 0 && h > 0 {
		if !v.fit && v.scale > 0 {
			v.scale = v.scale * (v.srcW / w)
		}
		v.src, v.srcW, v.srcH = src, w, h
		v.clampScaleAndPan()
		return
	}
	v.src, v.srcW, v.srcH = src, w, h
	v.reset()
}

func (v *imageViewport) rotatedNaturalSize() (float32, float32) {
	if v.rotation%180 != 0 {
		return v.srcH, v.srcW
	}
	return v.srcW, v.srcH
}

func (v *imageViewport) baseCenter() (float32, float32) {
	cx, cy := v.viewW/2, v.viewH/2
	if !v.lightbox && v.viewH > 160 {
		cy -= 16
	}
	return cx, cy
}

func (v *imageViewport) fitScaleFor(viewW, viewH float32) float32 {
	rw, rh := v.rotatedNaturalSize()
	if rw <= 0 || rh <= 0 || viewW <= 0 || viewH <= 0 {
		return 1
	}
	var availW, availH float32
	if v.lightbox {
		// Mirror Codex's ~90vw x 80vh framing while keeping clean margin for
		// the floating top bar, gallery arrows, and bottom zoom capsule.
		padX := min(max(float32(64), viewW*0.055), viewW*0.18)
		padY := min(max(float32(64), viewH*0.10), viewH*0.22)
		availW = max(1, viewW-2*padX)
		availH = max(1, viewH-2*padY)
	} else {
		const padX, padTop, padBottom float32 = 14, 14, 56
		availW = max(1, viewW-2*padX)
		availH = max(1, viewH-padTop-padBottom)
	}
	raw := min(availW/rw, availH/rh)
	if raw <= 0 {
		return 1
	}
	if _, isSVG := v.src.(*ui.SVG); isSVG {
		return min(raw, 2.0)
	}
	return min(raw, 1.0)
}

func (v *imageViewport) effectiveScale() float32 {
	if !v.initialized {
		v.fit = true
	}
	if v.fit || v.scale <= 0 {
		return v.fitScaleFor(v.viewW, v.viewH)
	}
	return v.scale
}

func (v *imageViewport) minScale() float32 {
	fs := v.fitScaleFor(v.viewW, v.viewH)
	return max(float32(0.02), min(float32(0.10), fs*0.5))
}

func (v *imageViewport) maxScale() float32 {
	return max(imageMaxZoomScale, v.fitScaleFor(v.viewW, v.viewH)*4)
}

func (v *imageViewport) displayBounds() ui.Rect {
	rw, rh := v.rotatedNaturalSize()
	s := v.effectiveScale()
	dw, dh := rw*s, rh*s
	bcx, bcy := v.baseCenter()
	cx, cy := bcx+v.panX, bcy+v.panY
	return ui.Rect{X: cx - dw/2, Y: cy - dh/2, W: dw, H: dh}
}

func (v *imageViewport) pointInImage(x, y float32) bool {
	if v.src == nil || v.srcW <= 0 || v.srcH <= 0 {
		return false
	}
	b := v.displayBounds()
	return x >= b.X && x <= b.X+b.W && y >= b.Y && y <= b.Y+b.H
}

func (v *imageViewport) canPan() bool {
	if v.src == nil || v.srcW <= 0 || v.srcH <= 0 || v.viewW <= 0 || v.viewH <= 0 {
		return false
	}
	b := v.displayBounds()
	return b.W > v.viewW+1 || b.H > v.viewH+1
}

func (v *imageViewport) clampScaleAndPan() {
	if !v.fit && v.scale > 0 {
		v.scale = max(v.minScale(), min(v.scale, v.maxScale()))
	}
	v.clampPan()
}

func (v *imageViewport) clampPan() {
	if v.fit || v.src == nil || v.viewW <= 0 || v.viewH <= 0 {
		v.panX, v.panY = 0, 0
		return
	}
	rw, rh := v.rotatedNaturalSize()
	s := v.effectiveScale()
	dw, dh := rw*s, rh*s
	bcx, bcy := v.baseCenter()

	if dw <= v.viewW {
		v.panX = 0
	} else {
		const edgeX float32 = 24
		maxPanX := dw/2 - bcx + edgeX
		minPanX := v.viewW - edgeX - bcx - dw/2
		if minPanX > maxPanX {
			v.panX = (minPanX + maxPanX) / 2
		} else {
			v.panX = max(minPanX, min(v.panX, maxPanX))
		}
	}

	if dh <= v.viewH {
		v.panY = 0
	} else {
		edgeTop := float32(20)
		if v.lightbox {
			edgeTop = 58
		}
		const edgeBottom float32 = 66
		maxPanY := dh/2 - bcy + edgeTop
		minPanY := v.viewH - edgeBottom - bcy - dh/2
		if minPanY > maxPanY {
			v.panY = (minPanY + maxPanY) / 2
		} else {
			v.panY = max(minPanY, min(v.panY, maxPanY))
		}
	}
}

func (v *imageViewport) zoomAt(targetScale, anchorX, anchorY float32) {
	if v.src == nil || v.srcW <= 0 || v.srcH <= 0 {
		return
	}
	s0 := v.effectiveScale()
	if s0 <= 0 {
		return
	}
	if v.fit {
		v.panX, v.panY = 0, 0
	}
	s1 := max(v.minScale(), min(targetScale, v.maxScale()))
	bcx, bcy := v.baseCenter()
	ratio := s1 / s0
	v.panX = (anchorX - bcx) - ((anchorX-bcx)-v.panX)*ratio
	v.panY = (anchorY - bcy) - ((anchorY-bcy)-v.panY)*ratio
	v.scale = s1
	v.fit = false
	v.clampPan()
}

func (v *imageViewport) zoomCenter(targetScale float32) {
	bcx, bcy := v.baseCenter()
	v.zoomAt(targetScale, bcx, bcy)
}

func (v *imageViewport) zoomIn() {
	cur := v.effectiveScale()
	target := v.maxScale()
	for _, step := range imageZoomSteps {
		if step > cur*1.02 {
			target = step
			break
		}
	}
	v.zoomCenter(target)
}

func (v *imageViewport) zoomOut() {
	cur := v.effectiveScale()
	target := v.minScale()
	for i := len(imageZoomSteps) - 1; i >= 0; i-- {
		if imageZoomSteps[i] < cur*0.98 {
			target = imageZoomSteps[i]
			break
		}
	}
	v.zoomCenter(target)
}

func (v *imageViewport) resetFit() {
	v.fit = true
	v.scale = 0
	v.panX, v.panY = 0, 0
}

func (v *imageViewport) setActualSize() {
	v.zoomCenter(1.0)
}

func (v *imageViewport) rotateCW() {
	v.rotation = (v.rotation + 90) % 360
	v.clampScaleAndPan()
}

func (v *imageViewport) isActualSize() bool {
	return !v.fit && math.Abs(float64(v.effectiveScale()-1.0)) < 0.01
}

// toggleDoubleClick switches smoothly between Fit and an inspection zoom level
// anchored at the clicked pixel. Tall screenshots jump to fit-width so lines
// become readable immediately.
func (v *imageViewport) toggleDoubleClick(x, y float32) {
	fs := v.fitScaleFor(v.viewW, v.viewH)
	if !v.fit && v.effectiveScale() > fs*1.01 {
		v.resetFit()
		return
	}
	rw, rh := v.rotatedNaturalSize()
	if rw > 0 && rh/rw > 2.0 && v.viewW > 0 {
		widthScale := (v.viewW * 0.90) / rw
		if widthScale > fs*1.01 {
			v.zoomAt(widthScale, x, y)
			return
		}
	}
	if fs < 0.90 {
		v.zoomAt(1.0, x, y)
		return
	}
	v.zoomAt(max(float32(2.0), fs*2.0), x, y)
}

func (v *imageViewport) handleInput(ev ui.InputEvent) bool {
	switch ev.Kind {
	case ui.InputZoom:
		if v.src == nil || ev.Scale <= 0 {
			return v.lightbox
		}
		v.zoomAt(v.effectiveScale()*ev.Scale, ev.X, ev.Y)
		return true

	case ui.InputScroll:
		if v.src == nil {
			return v.lightbox
		}
		modZoom := ev.Mods&(ui.Ctrl|ui.Super) != 0
		if modZoom || !ev.Precise {
			dy := ev.DY
			if dy == 0 {
				return v.lightbox
			}
			sens := 0.0045
			if ev.Precise {
				sens = 0.009
			}
			factor := float32(math.Exp(float64(-dy) * sens))
			v.zoomAt(v.effectiveScale()*factor, ev.X, ev.Y)
			return true
		}
		// Trackpad two-finger scroll pans when the image overflows the viewport.
		if v.canPan() {
			if v.fit {
				v.scale = v.effectiveScale()
				v.fit = false
			}
			v.panX -= ev.DX
			v.panY -= ev.DY
			v.clampPan()
			return true
		}
		return v.lightbox

	case ui.InputPointerDown:
		if ev.Button != 0 {
			return false
		}
		inside := v.pointInImage(ev.X, ev.Y)
		if ev.Clicks > 0 && ev.Clicks%2 == 0 && inside {
			v.dragging, v.dragMoved, v.downOutside = false, false, false
			v.toggleDoubleClick(ev.X, ev.Y)
			return true
		}
		v.dragging = true
		v.dragMoved = false
		v.dragStartX, v.dragStartY = ev.X, ev.Y
		v.dragPanX, v.dragPanY = v.panX, v.panY
		v.downOutside = !inside
		return true

	case ui.InputPointerMove:
		if !v.dragging {
			return false
		}
		dx, dy := ev.X-v.dragStartX, ev.Y-v.dragStartY
		if !v.dragMoved && dx*dx+dy*dy >= 9 {
			v.dragMoved = true
		}
		if v.dragMoved && v.canPan() {
			if v.fit {
				v.scale = v.effectiveScale()
				v.fit = false
			}
			v.panX = v.dragPanX + dx
			v.panY = v.dragPanY + dy
			v.clampPan()
		}
		return true

	case ui.InputPointerUp:
		if !v.dragging {
			return false
		}
		dismiss := v.lightbox && v.downOutside && !v.dragMoved && !ev.Canceled && !v.pointInImage(ev.X, ev.Y)
		v.dragging = false
		v.dragMoved = false
		v.downOutside = false
		if dismiss {
			v.clickedOutside = true
		}
		return true
	}
	return false
}

func (v *imageViewport) takeClickedOutside() bool {
	if !v.clickedOutside {
		return false
	}
	v.clickedOutside = false
	return true
}

func (v *imageViewport) handleShortcuts(c *ui.Context) {
	if v.src == nil {
		return
	}
	switch {
	case c.Shortcut(0, ui.KeyEqual), c.Shortcut(ui.Shift, ui.KeyEqual),
		c.Shortcut(ui.Cmd, ui.KeyEqual), c.Shortcut(ui.Cmd|ui.Shift, ui.KeyEqual),
		c.Shortcut(ui.Ctrl, ui.KeyEqual), c.Shortcut(ui.Ctrl|ui.Shift, ui.KeyEqual):
		v.zoomIn()
	case c.Shortcut(0, ui.KeyMinus), c.Shortcut(ui.Cmd, ui.KeyMinus), c.Shortcut(ui.Ctrl, ui.KeyMinus):
		v.zoomOut()
	case c.Shortcut(0, ui.Key0), c.Shortcut(ui.Cmd, ui.Key0), c.Shortcut(ui.Ctrl, ui.Key0):
		v.resetFit()
	case c.Shortcut(0, ui.Key1), c.Shortcut(ui.Cmd, ui.Key1), c.Shortcut(ui.Ctrl, ui.Key1):
		v.setActualSize()
	case c.Shortcut(0, ui.KeyR):
		v.rotateCW()
	}
}

func (v *imageViewport) cursor() ui.Cursor {
	if v.src == nil {
		return ui.CursorDefault
	}
	if v.dragging && v.canPan() {
		return ui.CursorGrabbing
	}
	if v.canPan() {
		return ui.CursorGrab
	}
	return ui.CursorZoomIn
}

func (v *imageViewport) draw(p *ui.Painter, r ui.Rect) {
	if v.viewW != r.W || v.viewH != r.H {
		v.viewW, v.viewH = r.W, r.H
		p.AnimationFrame()
	}
	if v.src == nil || v.srcW <= 0 || v.srcH <= 0 || r.W <= 0 || r.H <= 0 {
		return
	}
	v.clampPan()
	s := v.effectiveScale()
	bcx, bcy := v.baseCenter()
	cx, cy := r.X+bcx+v.panX, r.Y+bcy+v.panY
	w, h := v.srcW*s, v.srcH*s
	imgRect := ui.Rect{X: cx - w/2, Y: cy - h/2, W: w, H: h}

	radius := float32(0)
	if !v.canPan() {
		radius = 8
	}

	drawImage := func() {
		if v.lightbox && radius > 0 {
			p.Shadow(imgRect, radius, 0, 12, 32, 0, ui.RGBA(0, 0, 0, 0.36))
		}
		p.Clip(imgRect, radius, func() {
			// Soft neutral backing keeps transparent diagrams and icons legible
			// against the dark lightbox scrim while staying invisible behind
			// opaque screenshots.
			backing := ui.RGBA(236, 238, 242, 0.94)
			if !v.lightbox {
				backing = p.Theme().Surface
			}
			p.Fill(imgRect, backing, 0)
			if svg, ok := v.src.(*ui.SVG); ok {
				if imgRect.W > imageSVGMaxSafeDIPs || imgRect.H > imageSVGMaxSafeDIPs {
					extra := max(imgRect.W/imageSVGMaxSafeDIPs, imgRect.H/imageSVGMaxSafeDIPs)
					bw, bh := imgRect.W/extra, imgRect.H/extra
					baseRect := ui.Rect{X: cx - bw/2, Y: cy - bh/2, W: bw, H: bh}
					p.Transform(ui.Scaling(extra, extra), cx, cy, func() {
						p.Image(svg, baseRect, ui.FillBox)
					})
					return
				}
			}
			p.Image(v.src, imgRect, ui.FillBox)
		})
	}

	p.Clip(r, 0, func() {
		if v.rotation != 0 {
			p.Transform(ui.Rotation(float32(v.rotation)), cx, cy, drawImage)
		} else {
			drawImage()
		}
	})
}

func (v *imageViewport) zoomPercentLabel() string {
	return fmt.Sprintf("%d%%", int(math.Round(float64(v.effectiveScale()*100))))
}

func (v *imageViewport) dimensionsLabel() string {
	if v.srcW <= 0 || v.srcH <= 0 {
		return ""
	}
	return fmt.Sprintf("%d × %d", int(math.Round(float64(v.srcW))), int(math.Round(float64(v.srcH))))
}

// zoomCapsule renders the floating translucent zoom control bar shared by the
// lightbox and file-panel image preview.
func (v *imageViewport) zoomCapsule(c *ui.Context, onExpand func()) {
	pillBg := ui.RGBA(20, 22, 26, 0.84)
	pillBorder := ui.RGBA(255, 255, 255, 0.14)
	pillText := ui.RGBA(244, 246, 250, 0.95)
	pillMuted := ui.RGBA(220, 225, 235, 0.72)
	pillHover := ui.RGBA(255, 255, 255, 0.14)
	pillActive := ui.RGBA(255, 255, 255, 0.22)
	sepColor := ui.RGBA(255, 255, 255, 0.16)

	compact := !v.lightbox
	btnH := float32(28)
	btnR := float32(14)
	iconSz := float32(14)
	pctW := float32(48)
	textPadX := float32(8)
	fontSz := float32(11)
	pillPadV, pillPadH := float32(4), float32(6)
	if compact {
		btnH, btnR, iconSz, pctW, textPadX, fontSz = 24, 12, 13, 42, 6, 10.5
		pillPadV, pillPadH = 3, 5
	}

	iconBtn := func(icon *ui.SVG, label, tip string, disabled bool) bool {
		btn := ui.ButtonBase(c).Size(btnH, btnH).Radius(btnR).Center().
			Label(label).Tooltip(tip).Disabled(disabled)
		color := pillText
		if disabled {
			color = ui.RGBA(255, 255, 255, 0.30)
		} else if btn.Hovered() {
			btn.Background(pillHover)
		}
		btn.Children(func() {
			ui.Icon(c, icon).Size(iconSz, iconSz).TextColor(color)
		})
		return !disabled && btn.Clicked()
	}

	textBtn := func(text, label, tip string, active bool, minW float32) bool {
		btn := ui.ButtonBase(c).Height(btnH).MinWidth(minW).Padding(0, textPadX).Radius(btnR).Center().
			Label(label).Tooltip(tip)
		color := pillMuted
		if active {
			btn.Background(pillActive)
			color = pillText
		} else if btn.Hovered() {
			btn.Background(pillHover)
			color = pillText
		}
		btn.Children(func() {
			ui.Text(c, text).FontSize(fontSz).FontWeight(600).TextColor(color).SingleLine()
		})
		return btn.Clicked()
	}

	ui.Row(c).Absolute().LeftPercent(50).Bottom(14).TranslatePercent(-50, 0).
		Padding(pillPadV, pillPadH).Gap(2).Radius(20).AlignItems(ui.Center).
		Background(pillBg).Border(1, pillBorder).Children(func() {
		if iconBtn(zoomOutMark, "缩小", "缩小 (-)", v.effectiveScale() <= v.minScale()*1.01) {
			v.zoomOut()
		}
		if textBtn(v.zoomPercentLabel(), "缩放比例", "点击在适应窗口与 100% 之间切换 (0 / 1)", false, pctW) {
			if v.fit {
				v.setActualSize()
			} else {
				v.resetFit()
			}
		}
		if iconBtn(zoomInMark, "放大", "放大 (+)", v.effectiveScale() >= v.maxScale()*0.99) {
			v.zoomIn()
		}
		ui.Box(c).Width(1).Height(13).Margin(0, 2).Background(sepColor)
		if textBtn("适应", "适应窗口", "适应窗口 (0)", v.fit, 0) {
			v.resetFit()
		}
		if textBtn("1:1", "原始尺寸", "原始尺寸 100% (1)", v.isActualSize(), 0) {
			v.setActualSize()
		}
		if iconBtn(rotateCWMark, "旋转", "顺时针旋转 90° (R)", false) {
			v.rotateCW()
		}
		if onExpand != nil {
			ui.Box(c).Width(1).Height(13).Margin(0, 2).Background(sepColor)
			if iconBtn(expandMark, "展开大图", "全窗放大预览", false) {
				onExpand()
			}
		}
	})
}

// embeddedImageView renders an interactive zoom/pan image canvas inside the
// file panel, with a floating zoom capsule and one-click lightbox expand.
func (a *App) embeddedImageView(c *ui.Context, v *imageViewport, src ui.ImageSource, onExpand func()) {
	v.lightbox = false
	v.syncSource(src, true)
	ui.Box(c).Grow(1).MinHeight(0).FillWidth().Clip().Children(func() {
		ui.Box(c).Fill().Cursor(v.cursor()).
			HandleInput(v.handleInput).
			Draw(v.draw)
		if v.src != nil {
			v.zoomCapsule(c, onExpand)
		}
	})
}

// lightboxItem describes one image in a local/mermaid/file-panel lightbox gallery.
type lightboxItem struct {
	snapshot *imageSnapshot
	loading  bool
	name     string
	path     string
	session  model.Session
	src      ui.ImageSource
	err      string
	missing  bool
}

type imageLightbox struct {
	open       bool
	sessionKey string
	overview   store.Ref
	fromNew    bool
	items      []lightboxItem
	index      int
	view       imageViewport
}

func (a *App) closeImageLightbox() {
	a.lightbox = nil
}

func (a *App) syncImageLightbox() {
	lb := a.lightbox
	if lb == nil {
		return
	}
	if lb.fromNew != (a.newChat != nil) {
		a.lightbox = nil
		return
	}
	if lb.overview != a.reviews.overview {
		a.lightbox = nil
		return
	}
	if !lb.fromNew && lb.sessionKey != "" && lb.sessionKey != a.selected {
		a.lightbox = nil
	}
}

func (a *App) loadLightboxCurrent(lb *imageLightbox) {
	if lb == nil || lb.index < 0 || lb.index >= len(lb.items) {
		return
	}
	// Release bitmaps for non-active file-backed items so browsing a gallery
	// keeps at most one full-resolution image alive at a time.
	for i := range lb.items {
		if i != lb.index && lb.items[i].path != "" {
			lb.items[i].src = nil
			lb.items[i].snapshot = nil
			lb.items[i].err = ""
			lb.items[i].missing = false
		}
	}
	item := &lb.items[lb.index]
	if item.path == "" {
		return
	}
	src, msg, missing, info := a.loadFullLocalImage(item.path)
	item.src, item.err, item.missing = src, msg, missing
	if info != nil {
		item.snapshot = &imageSnapshot{path: item.path, version: info}
	}
}

func (a *App) openLocalImageLightbox(s model.Session, paths []string, index int, draft bool) {
	if len(paths) == 0 {
		return
	}
	items := make([]lightboxItem, 0, len(paths))
	target := 0
	for i, path := range paths {
		if path == "" {
			continue
		}
		if i == index {
			target = len(items)
		}
		items = append(items, lightboxItem{
			name:    filepath.Base(path),
			path:    path,
			session: s,
		})
	}
	if len(items) == 0 {
		return
	}
	if target >= len(items) {
		target = 0
	}
	a.closeResultPreview()
	sessionKey := ""
	if a.newChat == nil {
		sessionKey = a.selected
	}
	lb := &imageLightbox{
		open:       true,
		sessionKey: sessionKey,
		overview:   a.reviews.overview,
		fromNew:    a.newChat != nil,
		items:      items,
		index:      target,
		view:       imageViewport{lightbox: true},
	}
	a.loadLightboxCurrent(lb)
	if lb.items[target].src != nil {
		lb.view.syncSource(lb.items[target].src, false)
	}
	a.lightbox = lb
}

func (a *App) openSourceImageLightbox(name string, src ui.ImageSource) {
	if src == nil {
		return
	}
	a.closeResultPreview()
	sessionKey := ""
	if a.newChat == nil {
		sessionKey = a.selected
	}
	lb := &imageLightbox{
		open:       true,
		sessionKey: sessionKey,
		overview:   a.reviews.overview,
		fromNew:    a.newChat != nil,
		items:      []lightboxItem{{name: name, src: src}},
		index:      0,
		view:       imageViewport{lightbox: true},
	}
	lb.view.syncSource(src, false)
	a.lightbox = lb
}

func (a *App) openFilePanelLightbox(p *filePanel) {
	if p == nil || p.preview == nil || p.preview.image == nil {
		return
	}
	curPath := p.preview.path
	cleanCur := filepath.Clean(curPath)
	var paths []string
	index := -1
	if p.mode == conversationFiles {
		for _, f := range p.files {
			same := filepath.Clean(f.Path) == cleanCur
			if isImagePath(f.Path) || strings.EqualFold(filepath.Ext(f.Path), ".svg") || same {
				if same && index < 0 {
					index = len(paths)
				}
				paths = append(paths, f.Path)
			}
		}
	} else if p.dir != nil {
		for _, e := range p.dir.entries {
			if e.IsDir() {
				continue
			}
			full := filepath.Join(p.dir.path, e.Name())
			same := filepath.Clean(full) == cleanCur
			if isImagePath(full) || strings.EqualFold(filepath.Ext(full), ".svg") || same {
				if same && index < 0 {
					index = len(paths)
				}
				paths = append(paths, full)
			}
		}
	}
	if index < 0 {
		paths = []string{curPath}
		index = 0
	}
	s := p.origin
	if s.Key == "" && a.detail != nil {
		s = a.detail.Session
	}
	a.openLocalImageLightbox(s, paths, index, false)
	if a.lightbox != nil {
		// Keep the fresh bitmap loaded from disk above; only fall back to the
		// file panel's in-memory image when the file genuinely disappeared from
		// disk (never masking a corrupt file or a limit error).
		item := &a.lightbox.items[a.lightbox.index]
		if item.src == nil && item.missing {
			item.src = p.preview.image
			item.err = ""
			a.lightbox.view.reset()
			a.lightbox.view.syncSource(p.preview.image, false)
		}
		a.lightbox.view.rotation = p.preview.view.rotation
	}
}

type lightboxPresentation struct {
	snapshot       *imageSnapshot
	onReload       func()
	open           *bool
	name           string
	tooltip        string
	statusText     string
	errorText      string
	loading        bool
	src            ui.ImageSource
	preserveSource bool
	view           *imageViewport

	index, total int
	onPrev       func()
	onNext       func()

	onRetry     func()
	onDownload  func()
	downloading bool
	onCopyPath  func()
	onOpenSys   func()
	onShowPane  func()
}

// renderImageLightbox renders the Codex-style frameless dark-backdrop lightbox
// with floating circular close button, minimal HUD metadata, gallery arrows,
// and an interactive zoom/pan viewport.
func (a *App) renderImageLightbox(c *ui.Context, cfg lightboxPresentation) {
	if cfg.open == nil || !*cfg.open || cfg.view == nil {
		return
	}
	cfg.view.lightbox = true
	if w, h := c.Size(); w > 0 && h > 0 {
		cfg.view.viewW, cfg.view.viewH = w, h
	}
	if cfg.src != nil {
		cfg.view.syncSource(cfg.src, cfg.preserveSource)
	}

	bar := c.TitleBar()
	topInset := max(float32(16), bar.Height+4)

	pillBg := ui.RGBA(20, 22, 26, 0.80)
	pillBorder := ui.RGBA(255, 255, 255, 0.14)
	pillText := ui.RGBA(244, 246, 250, 0.96)
	pillMuted := ui.RGBA(218, 224, 234, 0.72)
	pillHover := ui.RGBA(255, 255, 255, 0.16)
	warnColor := ui.RGBA(252, 185, 102, 0.96)

	hudBtn := func(text, label, tip string, disabled bool) bool {
		btn := ui.ButtonBase(c).Height(32).Padding(0, 11).Radius(16).Center().
			Background(pillBg).Border(1, pillBorder).
			Label(label).Tooltip(tip).Disabled(disabled)
		color := pillText
		if disabled {
			color = ui.RGBA(255, 255, 255, 0.35)
		} else if btn.Hovered() {
			btn.Background(ui.RGBA(44, 48, 56, 0.92))
		}
		btn.Children(func() {
			ui.Text(c, text).FontSize(11.5).FontWeight(500).TextColor(color).SingleLine()
		})
		return !disabled && btn.Clicked()
	}

	ui.DialogBase(c, cfg.open, func(back, panel ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, 0.74))
		panel.Fill().Background(ui.RGBA(0, 0, 0, 0)).Children(func() {
			cfg.view.handleShortcuts(c)
			if cfg.total > 1 {
				if cfg.onPrev != nil && cfg.index > 0 && c.Shortcut(0, ui.KeyLeft) {
					cfg.onPrev()
				}
				if cfg.onNext != nil && cfg.index < cfg.total-1 && c.Shortcut(0, ui.KeyRight) {
					cfg.onNext()
				}
			}

			// Full-window interactive zoom/pan canvas. Clicking outside the
			// drawn image dismisses the lightbox, matching Codex's backdrop click.
			ui.Box(c).Fill().Cursor(cfg.view.cursor()).
				HandleInput(cfg.view.handleInput).
				Draw(cfg.view.draw)
			if cfg.view.takeClickedOutside() {
				*cfg.open = false
			}

			// Centered loading or error state when no bitmap is ready yet.
			if cfg.src == nil {
				ui.Column(c).Absolute().LeftPercent(50).TopPercent(50).TranslatePercent(-50, -50).
					Padding(14, 18).Gap(10).Radius(12).AlignItems(ui.Center).
					Background(pillBg).Border(1, pillBorder).Children(func() {
					if cfg.loading {
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Spinner(c).Size(15, 15).Label("正在读取图片")
							ui.Text(c, "正在读取图片…").FontSize(12).TextColor(pillText)
						})
					} else {
						msg := cfg.errorText
						if msg == "" {
							msg = "图片暂不可预览"
						}
						ui.Text(c, msg).FontSize(12).TextColor(warnColor)
						if cfg.onRetry != nil && hudBtn("重试", "重试加载", "重试加载图片", false) {
							cfg.onRetry()
						}
					}
				})
			}

			// Top-left floating metadata pill (filename · resolution · gallery index · status).
			metaTitle := cfg.name
			if metaTitle == "" {
				metaTitle = "图片预览"
			}
			tip := cfg.tooltip
			if tip == "" {
				tip = metaTitle
			}
			ui.Row(c).Absolute().Left(18).Top(topInset).MaxWidth(520).
				Padding(6, 12).Gap(8).Radius(16).AlignItems(ui.Center).
				Background(pillBg).Border(1, pillBorder).Tooltip(tip).Children(func() {
				ui.Text(c, metaTitle).FontSize(12).FontWeight(600).TextColor(pillText).SingleLine().MinWidth(0).Shrink(1)
				if dims := cfg.view.dimensionsLabel(); dims != "" {
					ui.Text(c, "· "+dims).FontSize(11).TextColor(pillMuted).SingleLine().Shrink(0)
				}
				if cfg.total > 1 {
					ui.Text(c, fmt.Sprintf("· %d / %d", cfg.index+1, cfg.total)).FontSize(11).TextColor(pillMuted).SingleLine().Shrink(0)
				}
				if cfg.statusText != "" {
					ui.Text(c, "· "+cfg.statusText).FontSize(11).TextColor(pillMuted).SingleLine().Shrink(0)
				}
			})

			// Floating error banner when an image is shown (e.g., thumbnail fallback or save error).
			if cfg.src != nil && cfg.snapshot != nil && cfg.snapshot.change != "" && cfg.onReload != nil {
				ui.Row(c).Absolute().LeftPercent(50).Top(topInset+42).TranslatePercent(-50, 0).
					Padding(5, 12).Gap(8).Radius(14).AlignItems(ui.Center).Background(pillBg).Border(1, pillBorder).Children(func() {
					ui.Text(c, homeFirstText(cfg.errorText, cfg.snapshot.change)).FontSize(12).TextColor(warnColor)
					if hudBtn("加载最新版", "加载最新版", "重新读取图片", cfg.loading) {
						cfg.onReload()
					}
				})
			} else if cfg.src != nil && cfg.errorText != "" {
				ui.Row(c).Absolute().LeftPercent(50).Top(topInset+42).TranslatePercent(-50, 0).
					Padding(5, 12).Gap(8).Radius(14).AlignItems(ui.Center).
					Background(pillBg).Border(1, pillBorder).Children(func() {
					ui.Text(c, cfg.errorText).FontSize(11).TextColor(warnColor).SingleLine()
					if cfg.onRetry != nil && hudBtn("重试", "重试加载", "重试加载原图", false) {
						cfg.onRetry()
					}
				})
			}

			// Top-right floating actions + Codex-style circular close button.
			ui.Row(c).Absolute().Right(18).Top(topInset).Gap(8).AlignItems(ui.Center).Children(func() {
				if cfg.onShowPane != nil && hudBtn("文件栏", "在文件栏打开", "在右侧文件栏查看", false) {
					cfg.onShowPane()
					*cfg.open = false
				}
				if cfg.onCopyPath != nil && hudBtn("复制路径", "复制路径", "复制文件路径", false) {
					cfg.onCopyPath()
				}
				if cfg.onOpenSys != nil && hudBtn("系统打开", "用系统应用打开", "用系统默认应用打开", false) {
					cfg.onOpenSys()
				}
				if cfg.onDownload != nil && hudBtn("下载", "下载图片", "保存图片到本地", cfg.downloading) {
					cfg.onDownload()
				}
				closeBtn := ui.ButtonBase(c).Size(34, 34).Radius(17).Center().
					Background(ui.RGBA(24, 26, 30, 0.88)).Border(1, ui.RGBA(255, 255, 255, 0.18)).
					Label("关闭预览").Tooltip("关闭预览 (Esc)")
				if closeBtn.Hovered() {
					closeBtn.Background(ui.RGBA(52, 56, 66, 0.96))
				}
				closeBtn.Children(func() {
					ui.Icon(c, closeMark).Size(15, 15).TextColor(pillText)
				})
				if closeBtn.Clicked() {
					*cfg.open = false
				}
			})

			// Floating previous/next buttons for multi-image galleries.
			if cfg.total > 1 {
				navBtn := func(icon *ui.SVG, label, tip string, disabled bool, left bool) bool {
					btn := ui.ButtonBase(c).Absolute().TopPercent(50).TranslatePercent(0, -50).
						Size(38, 38).Radius(19).Center().
						Background(pillBg).Border(1, pillBorder).
						Label(label).Tooltip(tip).Disabled(disabled)
					if left {
						btn.Left(18)
					} else {
						btn.Right(18)
					}
					color := pillText
					if disabled {
						color = ui.RGBA(255, 255, 255, 0.28)
					} else if btn.Hovered() {
						btn.Background(pillHover)
					}
					btn.Children(func() {
						ui.Icon(c, icon).Size(18, 18).TextColor(color)
					})
					return !disabled && btn.Clicked()
				}
				if navBtn(chevronLeftMark, "上一张", "上一张 (←)", cfg.index <= 0, true) && cfg.onPrev != nil {
					cfg.onPrev()
				}
				if navBtn(chevronRightMark, "下一张", "下一张 (→)", cfg.index >= cfg.total-1, false) && cfg.onNext != nil {
					cfg.onNext()
				}
			}

			// Bottom floating zoom capsule.
			if cfg.src != nil {
				cfg.view.zoomCapsule(c, nil)
			}
		})
	})
}

func (a *App) imageLightboxView(c *ui.Context) {
	a.syncImageLightbox()
	lb := a.lightbox
	if lb == nil || len(lb.items) == 0 {
		return
	}
	if lb.index < 0 || lb.index >= len(lb.items) {
		lb.index = 0
	}
	item := &lb.items[lb.index]
	cfg := lightboxPresentation{
		open:      &lb.open,
		name:      item.name,
		tooltip:   item.path,
		src:       item.src,
		errorText: item.err,
		view:      &lb.view,
		index:     lb.index,
		total:     len(lb.items),
		onPrev: func() {
			if lb.index > 0 {
				lb.index--
				a.loadLightboxCurrent(lb)
				lb.view.reset()
				lb.view.syncSource(lb.items[lb.index].src, false)
			}
		},
		onNext: func() {
			if lb.index < len(lb.items)-1 {
				lb.index++
				a.loadLightboxCurrent(lb)
				lb.view.reset()
				lb.view.syncSource(lb.items[lb.index].src, false)
			}
		},
	}
	if item.path != "" {
		path := item.path
		cfg.snapshot, cfg.loading = item.snapshot, item.loading
		cfg.onReload = func() {
			item.loading = true
			version := item.snapshot
			a.background(func() {
				info, data, msg, _ := readLocalImageBytes(path)
				var src ui.ImageSource
				if msg == "" {
					src, _, msg = decodeLocalImageData(data, false)
				}
				a.onMain(func() {
					item.loading = false
					if a.lightbox != lb || item.snapshot != version {
						return
					}
					item.err = msg
					if src != nil {
						item.src = src
						item.snapshot = &imageSnapshot{path: path, version: info}
						lb.view.syncSource(src, true)
					}
					a.invalidate()
				})
			})
		}
		cfg.onCopyPath = func() { c.WriteClipboard(path) }
		cfg.onOpenSys = func() { a.openTarget(path) }
		if item.session.Key != "" && !item.session.Remote && a.newChat == nil {
			session := item.session
			cfg.onShowPane = func() { a.openFileInPane(session, path, 0) }
		}
	}
	a.renderImageLightbox(c, cfg)
	if !lb.open {
		a.closeImageLightbox()
	}
}
