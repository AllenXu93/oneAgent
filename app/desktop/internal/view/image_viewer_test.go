package view

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnreview"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

func makeTestPNG(t *testing.T, w, h int, accent color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{
				R: uint8((int(accent.R) + x*40/max(w, 1)) % 256),
				G: uint8((int(accent.G) + y*40/max(h, 1)) % 256),
				B: accent.B,
				A: 255,
			}
			// Draw a crisp grid so zoomed-in renders are visually verifiable.
			if x%64 == 0 || y%64 == 0 {
				c = color.RGBA{255, 255, 255, 255}
			}
			if x < 6 || y < 6 || x >= w-6 || y >= h-6 {
				c = color.RGBA{30, 34, 42, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeTestPNG(t *testing.T, dir, name string, w, h int, accent color.RGBA) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, makeTestPNG(t, w, h, accent), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestImageViewportZoomAnchorsCursorAndClampsPan(t *testing.T) {
	bm, err := ui.DecodeBitmap(makeTestPNG(t, 2000, 1200, color.RGBA{40, 110, 190, 255}))
	if err != nil {
		t.Fatal(err)
	}
	v := imageViewport{lightbox: true, viewW: 1000, viewH: 700}
	v.syncSource(bm, false)

	fit := v.effectiveScale()
	if !v.fit || fit <= 0.35 || fit >= 0.6 {
		t.Fatalf("unexpected initial fit scale for 2000x1200 in 1000x700: fit=%v scale=%v", v.fit, fit)
	}

	// Zoom around an off-center cursor; the image pixel under the cursor must stay anchored.
	anchorX, anchorY := float32(720), float32(230)
	bcx, bcy := v.baseCenter()
	beforeImgX := (anchorX - (bcx + v.panX)) / fit
	beforeImgY := (anchorY - (bcy + v.panY)) / fit

	v.zoomAt(2.0, anchorX, anchorY)
	if v.fit || math.Abs(float64(v.effectiveScale()-2.0)) > 1e-4 {
		t.Fatalf("zoomAt did not apply manual 2.0 scale: fit=%v scale=%v", v.fit, v.effectiveScale())
	}
	afterImgX := (anchorX - (bcx + v.panX)) / v.effectiveScale()
	afterImgY := (anchorY - (bcy + v.panY)) / v.effectiveScale()
	if math.Abs(float64(afterImgX-beforeImgX)) > 1.0 || math.Abs(float64(afterImgY-beforeImgY)) > 1.0 {
		t.Fatalf("cursor anchor drifted: before=(%.2f,%.2f) after=(%.2f,%.2f)", beforeImgX, beforeImgY, afterImgX, afterImgY)
	}

	// Dragging far past the edge clamps cleanly inside legal viewport bounds.
	v.panX, v.panY = 99999, -99999
	v.clampPan()
	bounds := v.displayBounds()
	if bounds.X > 30 || bounds.Y+bounds.H < v.viewH-70 {
		t.Fatalf("clamped pan lost the image off-screen: bounds=%+v view=(%.0f,%.0f)", bounds, v.viewW, v.viewH)
	}

	// Mouse wheel zooms directly without requiring Ctrl/Cmd; negative DY zooms in.
	beforeWheel := v.effectiveScale()
	if !v.handleInput(ui.InputEvent{Kind: ui.InputScroll, X: 500, Y: 350, DY: -60, Precise: false}) {
		t.Fatal("wheel scroll was not handled")
	}
	if v.effectiveScale() <= beforeWheel {
		t.Fatalf("mouse wheel up did not zoom in: before=%v after=%v", beforeWheel, v.effectiveScale())
	}

	// Trackpad two-finger scroll pans smoothly when zoomed in.
	panBefore := v.panY
	if !v.handleInput(ui.InputEvent{Kind: ui.InputScroll, X: 500, Y: 350, DY: 40, Precise: true}) {
		t.Fatal("precise trackpad pan was not handled")
	}
	if v.panY == panBefore {
		t.Fatal("trackpad scroll did not pan zoomed image")
	}

	// Rotation swaps natural dimensions and keeps bounds valid.
	v.rotateCW()
	rw, rh := v.rotatedNaturalSize()
	if rw != 1200 || rh != 2000 {
		t.Fatalf("rotated size = (%.0f,%.0f), want (1200,2000)", rw, rh)
	}

	// Thumbnail -> full-resolution upgrade preserves visual screen size and pan.
	thumb, err := ui.DecodeBitmap(makeTestPNG(t, 400, 240, color.RGBA{40, 110, 190, 255}))
	if err != nil {
		t.Fatal(err)
	}
	up := imageViewport{lightbox: true, viewW: 1000, viewH: 700}
	up.syncSource(thumb, false)
	up.zoomAt(2.0, 500, 350) // 400*2 = 800 DIPs wide
	up.panX, up.panY = 15, -10
	up.syncSource(bm, true) // 2000px wide => scale should convert to 0.4 so screen width stays 800 DIPs
	if up.fit || math.Abs(float64(up.effectiveScale()*2000-800)) > 1.0 {
		t.Fatalf("thumbnail upgrade jumped visual size: scale=%v width=%.1f", up.effectiveScale(), up.effectiveScale()*2000)
	}

	// Tall screenshot double-click jumps to fit-width, then second double-click returns to Fit.
	tall, err := ui.DecodeBitmap(makeTestPNG(t, 700, 2400, color.RGBA{90, 130, 80, 255}))
	if err != nil {
		t.Fatal(err)
	}
	tv := imageViewport{lightbox: true, viewW: 1000, viewH: 700}
	tv.syncSource(tall, false)
	tvFit := tv.effectiveScale()
	tv.toggleDoubleClick(500, 350)
	if tv.fit || tv.effectiveScale() < 1.0 || tv.effectiveScale() <= tvFit {
		t.Fatalf("tall screenshot double-click did not zoom to readable width: fit=%v scale=%v (fitScale=%v)", tv.fit, tv.effectiveScale(), tvFit)
	}
	tv.toggleDoubleClick(500, 350)
	if !tv.fit {
		t.Fatal("second double-click did not return to fit mode")
	}

	// Very narrow ultra-tall screenshot fits width past 4x rather than stopping at 4.0.
	ultraTall, err := ui.DecodeBitmap(makeTestPNG(t, 180, 1600, color.RGBA{90, 130, 80, 255}))
	if err != nil {
		t.Fatal(err)
	}
	utv := imageViewport{lightbox: true, viewW: 1000, viewH: 700}
	utv.syncSource(ultraTall, false)
	utv.toggleDoubleClick(500, 350)
	if utv.fit || math.Abs(float64(utv.displayBounds().W-900)) > 1.0 {
		t.Fatalf("ultra-tall screenshot did not fit 90%% width: fit=%v scale=%v bounds=%+v", utv.fit, utv.effectiveScale(), utv.displayBounds())
	}
}

func TestImageLightboxDoubleClickFitsWideTallImage(t *testing.T) {
	app := New(newFakeSource(t))
	src := ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1600 4800"><rect width="1600" height="4800" fill="black"/></svg>`))
	app.lightbox = &imageLightbox{open: true, items: []lightboxItem{{name: "long.svg", src: src}}}
	tt := ui.NewTester(app.View, 1000, 700)
	tt.Frame()
	tt.ClickAt(500, 350)
	tt.ClickAt(500, 350)
	tt.Frame()

	if got := app.lightbox.view.displayBounds().W; math.Abs(float64(got-900)) > 1 {
		t.Fatalf("double-click width = %.1f DIPs, want 900", got)
	}
}

func TestImageLightboxPairsFourQuickClicks(t *testing.T) {
	img := writeTestPNG(t, t.TempDir(), "preview.png", 640, 480, color.RGBA{60, 120, 180, 255})
	app := New(newFakeSource(t))
	app.openLocalImageLightbox(model.Session{}, []string{img}, 0, true)
	tt := ui.NewTester(app.View, 1000, 700)
	tt.Frame()

	for click := 1; click <= 4; click++ {
		tt.ClickAt(500, 350)
		tt.Frame()
		wantFit := click == 1 || click == 4
		if got := app.lightbox.view.fit; got != wantFit {
			t.Errorf("after click %d fit = %t, want %t", click, got, wantFit)
		}
		tt.Advance(110 * time.Millisecond)
	}
}

func TestCodexStyleLightboxFromMessageAttachmentsAndGallery(t *testing.T) {
	dir := t.TempDir()
	first := writeTestPNG(t, dir, "first.png", 1600, 900, color.RGBA{55, 120, 210, 255})
	second := writeTestPNG(t, dir, "second.png", 800, 1200, color.RGBA{190, 90, 70, 255})

	app := New(newFakeSource(t))
	app.selected = "m:gallery"
	app.applyEvents(model.Session{Key: "m:gallery", Title: "图片预览测试", CWD: dir, Engine: "codex", Status: "completed"}, []engine.Event{
		{Type: engine.TypeUser, Time: time.Now(), Text: engine.MessageWithImages("对比这两张截图", []string{first, second})},
		{Type: engine.TypeAssistant, Time: time.Now().Add(time.Second), Text: "已收到两张图。"},
	})
	tt := ui.NewTester(app.View, 1200, 800)
	tt.Frame()

	// Clicking a message image opens the frameless lightbox directly instead of
	// forcing the side file panel open.
	app.openLocalImageLightbox(app.detail.Session, []string{first, second}, 0, false)
	tt.Frame()
	if out := os.Getenv("ONEAGENT_LIGHTBOX_SNAP_DIR"); out != "" {
		var buf bytes.Buffer
		if err := png.Encode(&buf, tt.Image()); err == nil {
			_ = os.WriteFile(filepath.Join(out, "gallery-lightbox.png"), buf.Bytes(), 0o600)
		}
	}
	if app.lightbox == nil || app.filePane != nil {
		t.Fatalf("expected lightbox open without file panel: lightbox=%v filePane=%v", app.lightbox != nil, app.filePane != nil)
	}
	if !tt.HasText("first.png") || !tt.HasText("· 1600 × 900") || !tt.HasText("· 1 / 2") {
		t.Fatalf("missing lightbox metadata HUD: %v", tt.Texts())
	}

	// Pinch zoom, button zoom, actual size, fit reset, and rotate.
	fitScale := app.lightbox.view.effectiveScale()
	tt.Pinch(600, 400, 1.5)
	tt.Frame()
	if app.lightbox.view.fit || app.lightbox.view.effectiveScale() <= fitScale {
		t.Fatalf("pinch did not zoom in: fit=%v scale=%v (fitScale=%v)", app.lightbox.view.fit, app.lightbox.view.effectiveScale(), fitScale)
	}

	if err := tt.Click("原始尺寸"); err != nil {
		t.Fatalf("click 1:1: %v", err)
	}
	tt.Frame()
	if !app.lightbox.view.isActualSize() || !tt.HasText("100%") {
		t.Fatalf("1:1 did not switch to 100%%: scale=%v texts=%v", app.lightbox.view.effectiveScale(), tt.Texts())
	}

	if err := tt.Click("适应窗口"); err != nil {
		t.Fatalf("click fit: %v", err)
	}
	tt.Frame()
	if !app.lightbox.view.fit {
		t.Fatal("适应窗口 did not reset to fit mode")
	}

	tt.Key(0, ui.KeyR)
	tt.Frame()
	if app.lightbox.view.rotation != 90 {
		t.Fatalf("KeyR rotation = %d, want 90", app.lightbox.view.rotation)
	}

	// Switch to second image with Right arrow.
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if app.lightbox.index != 1 || !tt.HasText("second.png") || !tt.HasText("· 2 / 2") || app.lightbox.view.rotation != 0 {
		t.Fatalf("Right arrow did not advance and reset viewport: idx=%d rot=%d texts=%v", app.lightbox.index, app.lightbox.view.rotation, tt.Texts())
	}

	// Clicking inside the image must not dismiss the lightbox.
	tt.ClickAt(600, 400)
	tt.Frame()
	if app.lightbox == nil {
		t.Fatal("clicking inside image unexpectedly closed the lightbox")
	}

	// Clicking outside the image on the dark scrim dismisses the lightbox (Codex behavior).
	tt.ClickAt(120, 400)
	tt.Frame()
	if app.lightbox != nil {
		t.Fatal("clicking outside image on dark backdrop did not dismiss the lightbox")
	}

	// Reopen and verify Escape closes cleanly.
	app.openLocalImageLightbox(app.detail.Session, []string{first, second}, 0, false)
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if app.lightbox != nil {
		t.Fatal("Escape did not close the lightbox")
	}
}

func TestNewChatDraftAttachmentOpensLightbox(t *testing.T) {
	dir := t.TempDir()
	path := writeTestPNG(t, dir, "draft.png", 640, 480, color.RGBA{70, 150, 120, 255})

	app := New(newFakeSource(t))
	app.detail = nil
	app.newChat = &newChatState{
		Dir:         dir,
		Attachments: []string{path},
	}
	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()

	// Previously attachmentRowFor called openFile, which no-oped when a.detail == nil.
	app.openLocalImageLightbox(model.Session{}, []string{path}, 0, true)
	tt.Frame()
	if app.lightbox == nil || !tt.HasText("draft.png") || !tt.HasText("· 640 × 480") {
		t.Fatalf("new-chat draft image did not open in lightbox: %v", tt.Texts())
	}
}

func TestFilePanelImageZoomAndExpandToLightbox(t *testing.T) {
	dir := t.TempDir()
	path := writeTestPNG(t, dir, "arch.png", 1800, 1000, color.RGBA{80, 95, 185, 255})

	app := New(newFakeSource(t))
	app.selected = "m:filepanel"
	app.applyEvents(model.Session{Key: "m:filepanel", Title: "文件栏看图", CWD: dir, Engine: "codex"}, nil)
	app.openMessageImageGallery(app.detail.Session, []string{path}, 0, false)
	tt := ui.NewTester(app.View, 1200, 800)
	tt.Frame()
	if err := tt.Click("在文件栏打开"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if app.filePane == nil || app.filePane.preview == nil || app.filePane.preview.image == nil {
		t.Fatal("file panel did not load image")
	}
	if !tt.HasText("1800 × 1000") {
		t.Fatalf("file panel header did not show image dimensions: %v", tt.Texts())
	}

	before := app.filePane.preview.view.effectiveScale()
	if out := os.Getenv("ONEAGENT_LIGHTBOX_SNAP_DIR"); out != "" {
		var buf bytes.Buffer
		if err := png.Encode(&buf, tt.Image()); err == nil {
			_ = os.WriteFile(filepath.Join(out, "filepanel-image.png"), buf.Bytes(), 0o600)
		}
	}
	if err := tt.Click("放大"); err != nil {
		t.Fatalf("click zoom in inside file panel: %v", err)
	}
	tt.Frame()
	if app.filePane.preview.view.effectiveScale() <= before {
		t.Fatalf("file panel zoom in failed: before=%v after=%v", before, app.filePane.preview.view.effectiveScale())
	}

	if err := tt.Click("旋转"); err != nil {
		t.Fatalf("click rotate inside file panel: %v", err)
	}
	tt.Frame()
	if app.filePane.preview.view.rotation != 90 {
		t.Fatalf("file panel rotation = %d, want 90", app.filePane.preview.view.rotation)
	}

	// Expand into full-window lightbox preserves rotation.
	if err := tt.Click("全窗预览"); err != nil {
		t.Fatalf("click expand from file panel: %v", err)
	}
	tt.Frame()
	if app.lightbox == nil || app.lightbox.view.rotation != 90 {
		t.Fatalf("expanding file panel image did not open lightbox with rotation: lightbox=%v", app.lightbox)
	}
}

func TestResultImageLightboxZoomAndGallerySwitch(t *testing.T) {
	src := &resultTestSource{fakeSource: newFakeSource(t)}
	src.imageData = makeTestPNG(t, 1400, 900, color.RGBA{120, 80, 175, 255})
	s := src.rows[3]
	src.events[s.Key] = []engine.Event{{
		Type: engine.TypeAssistant, TurnID: "c3", Time: time.Now(),
		Parts: []engine.MessagePart{
			{Type: "text", Text: "结果图如下"},
			{Type: "image", AttachmentID: "img-one", Status: "ready"},
			{Type: "image", AttachmentID: "img-two", Status: "ready"},
		},
	}}
	a := New(src)
	a.openSession(s.Key)
	tt := ui.NewTester(a.View, 1200, 800)
	tt.Frame()

	if err := tt.Click("查看原图"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	p := a.results.preview
	if p == nil || !p.isImage || p.image == nil || len(p.gallery) != 2 {
		t.Fatalf("result image did not open in gallery lightbox: %+v", p)
	}
	if !tt.HasText("· 1 / 2") || !tt.HasText("· 1400 × 900") {
		t.Fatalf("result lightbox missing gallery/resolution HUD: %v", tt.Texts())
	}

	tt.Key(0, ui.Key1)
	tt.Frame()
	if !p.view.isActualSize() {
		t.Fatalf("Key1 did not switch result lightbox to 100%%: scale=%v", p.view.effectiveScale())
	}

	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if a.results.preview == nil || a.results.preview.id != "img-two" || a.results.preview.galleryIndex != 1 {
		t.Fatalf("Right arrow did not switch result gallery image: %+v", a.results.preview)
	}
}

func TestMermaidDiagramOpensLightbox(t *testing.T) {
	bm, err := ui.DecodeBitmap(makeTestPNG(t, 1200, 420, color.RGBA{45, 130, 140, 255}))
	if err != nil {
		t.Fatal(err)
	}
	src := "flowchart LR\n  A[Start] --> B[End]"
	app := New(newFakeSource(t))
	app.selected = "m:mermaid"
	app.applyEvents(model.Session{Key: "m:mermaid", Title: "流程图", Engine: "codex"}, []engine.Event{
		{Type: engine.TypeAssistant, Time: time.Now(), Text: "```mermaid\n" + src + "\n```"},
	})
	d := app.diagramFor(src)
	d.started, d.done, d.img = true, true, bm

	tt := ui.NewTester(app.View, 1200, 860)
	tt.Frame()
	if err := tt.Click("放大查看"); err != nil {
		t.Fatalf("click mermaid zoom button: %v; texts=%v", err, tt.Texts())
	}
	tt.Frame()
	if app.lightbox == nil || !tt.HasText("Mermaid 流程图") || !tt.HasText("· 1200 × 420") {
		t.Fatalf("mermaid diagram did not open in lightbox: %v", tt.Texts())
	}

	// Optional visual verification snapshots when ONEAGENT_LIGHTBOX_SNAP_DIR is set.
	if out := os.Getenv("ONEAGENT_LIGHTBOX_SNAP_DIR"); out != "" {
		save := func(name string) {
			t.Helper()
			var buf bytes.Buffer
			if err := png.Encode(&buf, tt.Image()); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(out, name), buf.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		save("lightbox-fit.png")
		tt.Key(0, ui.Key1)
		tt.Frame()
		tt.Key(0, ui.KeyEqual)
		tt.Frame()
		save("lightbox-zoomed.png")
		tt.SetDark(true)
		tt.Frame()
		save("lightbox-dark.png")
	}

	// Closing and clicking the diagram image itself also opens the lightbox.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if app.lightbox != nil {
		t.Fatal("Escape did not close mermaid lightbox")
	}
	if err := tt.Click("Mermaid 流程图"); err != nil {
		t.Fatalf("click mermaid image directly: %v", err)
	}
	tt.Frame()
	if app.lightbox == nil {
		t.Fatal("clicking mermaid diagram image did not open lightbox")
	}
}

func TestOverviewOpensLinkedSessionImageLightbox(t *testing.T) {
	dir := t.TempDir()
	img := writeTestPNG(t, dir, "peer.png", 960, 640, color.RGBA{75, 140, 190, 255})

	app := New(newFakeSource(t))
	app.selected = "m:session-a"
	app.reviews.overview = store.Ref{Machine: "local", Engine: "codex", NativeID: "overview-root"}

	peerSession := model.Session{Key: "m:session-b", Title: "关联会话 B", CWD: dir, Engine: "codex"}
	app.openLocalImageLightbox(peerSession, []string{img}, 0, false)

	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()
	if app.lightbox == nil || !tt.HasText("peer.png") || !tt.HasText("· 960 × 640") {
		t.Fatalf("overview lightbox for linked session B was closed prematurely: lightbox=%v texts=%v", app.lightbox != nil, tt.Texts())
	}

	// Leaving overview closes the overview-scoped lightbox cleanly.
	app.reviews.overview = store.Ref{}
	tt.Frame()
	if app.lightbox != nil {
		t.Fatal("leaving overview did not close overview lightbox")
	}
}

func TestImageLightboxResetsViewWhenSwitchingToSamePathItem(t *testing.T) {
	dir := t.TempDir()
	same := writeTestPNG(t, dir, "dup.png", 1200, 800, color.RGBA{100, 120, 180, 255})

	app := New(newFakeSource(t))
	app.selected = "m:dup"
	app.applyEvents(model.Session{Key: "m:dup", Title: "同路径图集", CWD: dir, Engine: "codex"}, nil)
	app.openLocalImageLightbox(app.detail.Session, []string{same, same}, 0, false)

	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()

	tt.Key(0, ui.Key1)
	tt.Key(0, ui.KeyEqual)
	tt.Key(0, ui.KeyR)
	tt.Frame()
	if app.lightbox.view.fit || app.lightbox.view.rotation != 90 {
		t.Fatalf("failed to zoom and rotate first item: fit=%v rot=%d", app.lightbox.view.fit, app.lightbox.view.rotation)
	}

	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if app.lightbox.index != 1 || !app.lightbox.view.fit || app.lightbox.view.rotation != 0 || app.lightbox.view.panX != 0 || app.lightbox.view.panY != 0 {
		t.Fatalf("switching to duplicate path did not reset viewport: idx=%d fit=%v rot=%d pan=(%.1f,%.1f)",
			app.lightbox.index, app.lightbox.view.fit, app.lightbox.view.rotation, app.lightbox.view.panX, app.lightbox.view.panY)
	}
}

func TestFilePanelExpandOpensOutsideImageAndFreshDiskEdit(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	imgA := writeTestPNG(t, dirA, "a.png", 320, 200, color.RGBA{40, 90, 170, 255})
	imgB := writeTestPNG(t, dirB, "b.png", 55, 60, color.RGBA{180, 70, 70, 255})

	app := New(newFakeSource(t))
	app.selected = "m:fp-expand"
	app.applyEvents(model.Session{Key: "m:fp-expand", Title: "文件栏展开测试", CWD: dirA, Engine: "codex"}, nil)
	// Warm a.images cache with the old 55x60 version of imgB.
	if app.loadImage(imgB) == nil {
		t.Fatal("failed to warm cache for imgB")
	}

	// Open dirA in workspaceFiles mode first so p.dir lists dirA/a.png.
	app.showFiles(workspaceFiles)
	tt := ui.NewTester(app.View, 1200, 800)
	tt.Frame()
	if app.filePane == nil || app.filePane.dir == nil || len(app.filePane.dir.entries) == 0 {
		t.Fatalf("file panel did not load dirA: %+v", app.filePane)
	}
	_ = imgA

	// Overwrite imgB on disk with new 180x100 content, then open imgB in the
	// file panel while p.dir still points to dirA.
	if err := os.WriteFile(imgB, makeTestPNG(t, 180, 100, color.RGBA{60, 160, 90, 255}), 0o600); err != nil {
		t.Fatal(err)
	}
	app.openFileInPane(app.detail.Session, imgB, 0)
	tt.Frame()
	if app.filePane.preview == nil || app.filePane.preview.path != imgB {
		t.Fatalf("file panel did not preview outside image imgB: %+v", app.filePane.preview)
	}

	app.openFilePanelLightbox(app.filePane)
	tt.Frame()
	if app.lightbox == nil || len(app.lightbox.items) != 1 || app.lightbox.items[0].path != imgB {
		t.Fatalf("expanding outside image opened wrong item: %+v", app.lightbox)
	}
	if !tt.HasText("b.png") || !tt.HasText("· 180 × 100") {
		t.Fatalf("expanding edited image used stale cache instead of 180 x 100: %v", tt.Texts())
	}
}

func makePNGWithDeclaredDimensions(t *testing.T, w, h uint32) []byte {
	t.Helper()
	raw := makeTestPNG(t, 1, 1, color.RGBA{10, 20, 30, 255})
	binary.BigEndian.PutUint32(raw[16:20], w)
	binary.BigEndian.PutUint32(raw[20:24], h)
	crc := crc32.ChecksumIEEE(raw[12:29])
	binary.BigEndian.PutUint32(raw[29:33], crc)
	return raw
}

func TestFilePanelExpandBeforeRefreshDoesNotPoisonCache(t *testing.T) {
	dir := t.TempDir()
	path := writeTestPNG(t, dir, "edited.png", 55, 60, color.RGBA{180, 70, 70, 255})

	app := New(newFakeSource(t))
	app.selected = "m:fp-stale"
	app.applyEvents(model.Session{Key: "m:fp-stale", Title: "旧缓存保护", CWD: dir, Engine: "codex"}, nil)
	app.openFileInPane(app.detail.Session, path, 0)

	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()
	if app.filePane == nil || app.filePane.preview == nil || app.filePane.preview.image == nil {
		t.Fatal("file panel did not load initial 55x60 image")
	}

	// Overwrite disk file to 180x100 BEFORE the file panel watcher refreshes p.preview.image.
	if err := os.WriteFile(path, makeTestPNG(t, 180, 100, color.RGBA{60, 160, 90, 255}), 0o600); err != nil {
		t.Fatal(err)
	}

	app.openFilePanelLightbox(app.filePane)
	tt.Frame()
	if app.lightbox == nil || !tt.HasText("· 180 × 100") {
		t.Fatalf("expanding before panel refresh did not load fresh 180x100 image: %v", tt.Texts())
	}

	// Reopening from message gallery must also see the fresh 180x100 image, never stale 55x60.
	app.closeImageLightbox()
	app.openLocalImageLightbox(app.detail.Session, []string{path}, 0, false)
	tt.Frame()
	if app.lightbox == nil || !tt.HasText("· 180 × 100") {
		t.Fatalf("global image cache was poisoned with stale bitmap: %v", tt.Texts())
	}
}

func TestFilePanelExpandLazyLoadsAndEnforcesPixelLimit(t *testing.T) {
	dir := t.TempDir()
	small := writeTestPNG(t, dir, "01-small.png", 55, 60, color.RGBA{80, 120, 200, 255})
	huge := filepath.Join(dir, "02-huge.png")
	if err := os.WriteFile(huge, makePNGWithDeclaredDimensions(t, 5000, 5000), 0o600); err != nil {
		t.Fatal(err)
	}

	app := New(newFakeSource(t))
	app.selected = "m:fp-lazy"
	app.applyEvents(model.Session{Key: "m:fp-lazy", Title: "按需解码测试", CWD: dir, Engine: "codex"}, nil)
	app.showFiles(workspaceFiles)

	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()
	app.openFileInPane(app.detail.Session, small, 0)
	tt.Frame()

	app.openFilePanelLightbox(app.filePane)
	tt.Frame()
	if app.lightbox == nil || len(app.lightbox.items) != 2 {
		t.Fatalf("expected 2 gallery items: %+v", app.lightbox)
	}
	if app.lightbox.items[1].src != nil {
		t.Fatalf("unselected neighbor image was eagerly decoded: %+v", app.lightbox.items[1])
	}
	if _, cached := app.images[huge]; cached {
		t.Fatal("unselected neighbor image entered global cache")
	}

	// Navigating to the 5000x5000 item must reject it with the 24MP limit instead of decoding it.
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if app.lightbox.index != 1 || app.lightbox.items[1].src != nil || !tt.HasText("图片分辨率过高，无法预览") {
		t.Fatalf("oversized neighbor bypassed 24MP limit: item=%+v texts=%v", app.lightbox.items[1], tt.Texts())
	}
	if _, cached := app.images[huge]; cached {
		t.Fatal("oversized image entered global cache")
	}
}

func TestImageLightboxDoesNotRetainBrowsedBitmapsInGlobalCache(t *testing.T) {
	dir := t.TempDir()
	paths := make([]string, 0, 6)
	for i := 0; i < 6; i++ {
		name := filepath.Join(dir, string(rune('a'+i))+".png")
		if err := os.WriteFile(name, makeTestPNG(t, 400, 300, color.RGBA{uint8(40 + i*25), 110, 180, 255}), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, name)
	}

	app := New(newFakeSource(t))
	app.selected = "m:fp-mem"
	app.applyEvents(model.Session{Key: "m:fp-mem", Title: "图集内存回收", CWD: dir, Engine: "codex"}, nil)
	app.showFiles(workspaceFiles)

	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()
	app.openFileInPane(app.detail.Session, paths[0], 0)
	tt.Frame()
	app.openFilePanelLightbox(app.filePane)
	tt.Frame()

	for i := 1; i < len(paths); i++ {
		tt.Key(0, ui.KeyRight)
		tt.Frame()
		for j, item := range app.lightbox.items {
			if j != i && item.src != nil {
				t.Fatalf("non-active item %d retained bitmap after moving to %d", j, i)
			}
		}
	}

	app.closeImageLightbox()
	tt.Frame()
	if len(app.images) != 0 {
		t.Fatalf("browsing file-panel gallery leaked %d bitmaps into global cache", len(app.images))
	}
}

func TestImageLightboxRevalidatesDiskWhenReturningToVisitedItem(t *testing.T) {
	dir := t.TempDir()
	imgA := writeTestPNG(t, dir, "a.png", 55, 60, color.RGBA{180, 70, 70, 255})
	imgB := filepath.Join(dir, "b.png") // Initially missing

	app := New(newFakeSource(t))
	app.selected = "m:reval"
	app.applyEvents(model.Session{Key: "m:reval", Title: "重访刷新", CWD: dir, Engine: "codex"}, nil)
	app.openLocalImageLightbox(app.detail.Session, []string{imgA, imgB}, 0, false)

	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()
	if !tt.HasText("· 55 × 60") {
		t.Fatalf("initial item A missing 55 x 60: %v", tt.Texts())
	}

	// Move to missing item B.
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if !tt.HasText("无法加载此图片") {
		t.Fatalf("missing item B did not show load error: %v", tt.Texts())
	}

	// Replace A with 180x100 and create B as 200x120 on disk.
	if err := os.WriteFile(imgA, makeTestPNG(t, 180, 100, color.RGBA{60, 160, 90, 255}), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestPNG(t, dir, "b.png", 200, 120, color.RGBA{80, 100, 200, 255})

	// Return to A -> must reflect 180x100 without reopening the lightbox.
	tt.Key(0, ui.KeyLeft)
	tt.Frame()
	if !tt.HasText("· 180 × 100") {
		t.Fatalf("returning to edited item A showed stale image: %v", tt.Texts())
	}

	// Move back to B -> must load newly created 200x120 instead of cached error.
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if !tt.HasText("· 200 × 120") {
		t.Fatalf("returning to newly created item B kept stale error: %v", tt.Texts())
	}
}

func TestExtensionlessSVGRendersInLoadImageAndLightbox(t *testing.T) {
	dir := t.TempDir()
	svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 320 180"><rect width="320" height="180" fill="#224466"/></svg>`)
	path := filepath.Join(dir, "without-suffix")
	if err := os.WriteFile(path, svgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	app := New(newFakeSource(t))
	app.selected = "m:svg"
	app.applyEvents(model.Session{Key: "m:svg", Title: "无后缀 SVG", CWD: dir, Engine: "codex"}, nil)

	src := app.loadImage(path)
	if src == nil {
		t.Fatal("loadImage returned nil for valid extensionless SVG")
	}
	if _, ok := src.(*ui.SVG); !ok {
		t.Fatalf("loadImage returned %T, want *ui.SVG", src)
	}

	app.openLocalImageLightbox(app.detail.Session, []string{path}, 0, false)
	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()
	if app.lightbox == nil || !tt.HasText("without-suffix") || !tt.HasText("· 320 × 180") {
		t.Fatalf("extensionless SVG did not open in lightbox: %v", tt.Texts())
	}
}

func makeFastFlatPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	pal := color.Palette{c}
	img := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestDraftAttachmentsLargeImagesDoNotThrashCache(t *testing.T) {
	dir := t.TempDir()
	p1 := filepath.Join(dir, "big1.png")
	p2 := filepath.Join(dir, "big2.png")
	if err := os.WriteFile(p1, makeFastFlatPNG(t, 4100, 4100, color.RGBA{40, 100, 180, 255}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p2, makeFastFlatPNG(t, 4100, 4100, color.RGBA{180, 80, 60, 255}), 0o600); err != nil {
		t.Fatal(err)
	}

	app := New(newFakeSource(t))
	app.detail = nil
	app.newChat = &newChatState{
		Dir:         dir,
		Attachments: []string{p1, p2},
	}
	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()

	e1, ok1 := app.images[p1]
	e2, ok2 := app.images[p2]
	if !ok1 || !ok2 {
		t.Fatalf("expected both large draft thumbnails cached: ok1=%v ok2=%v len=%d", ok1, ok2, len(app.images))
	}
	if w, h := ui.ImageSize(e1.src); w > thumbCacheMaxEdge || h > thumbCacheMaxEdge {
		t.Fatalf("thumbnail was not downsampled: %.0fx%.0f", w, h)
	}
	for i := 0; i < 5; i++ {
		tt.Frame()
		if app.images[p1].src != e1.src || app.images[p2].src != e2.src {
			t.Fatalf("cache thrashed on rebuild %d", i)
		}
	}

	// Opening the lightbox must still show the full 4100 x 4100 dimensions.
	app.openLocalImageLightbox(model.Session{}, []string{p1, p2}, 0, true)
	tt.Frame()
	if !tt.HasText("· 4100 × 4100") {
		t.Fatalf("lightbox did not decode full 4100x4100 image: %v", tt.Texts())
	}
}

func TestImageLightboxAtomicReplaceSameSizeAndMtimeRefreshes(t *testing.T) {
	dir := t.TempDir()
	rawA := makeTestPNG(t, 55, 60, color.RGBA{180, 70, 70, 255})
	rawA2 := makeTestPNG(t, 80, 40, color.RGBA{60, 160, 90, 255})
	// Pad trailing bytes after PNG IEND so both files have identical byte length.
	targetLen := max(len(rawA), len(rawA2))
	if len(rawA) < targetLen {
		rawA = append(rawA, make([]byte, targetLen-len(rawA))...)
	}
	if len(rawA2) < targetLen {
		rawA2 = append(rawA2, make([]byte, targetLen-len(rawA2))...)
	}

	pathA := filepath.Join(dir, "a.png")
	pathB := writeTestPNG(t, dir, "b.png", 90, 70, color.RGBA{50, 90, 180, 255})
	fixedTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	if err := os.WriteFile(pathA, rawA, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(pathA, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}

	app := New(newFakeSource(t))
	app.selected = "m:atomic"
	app.applyEvents(model.Session{Key: "m:atomic", Title: "原子替换测试", CWD: dir, Engine: "codex"}, nil)
	if app.loadImage(pathA) == nil {
		t.Fatal("failed to warm thumbnail cache for A")
	}

	app.openLocalImageLightbox(app.detail.Session, []string{pathA, pathB}, 0, false)
	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()
	if !tt.HasText("· 55 × 60") {
		t.Fatalf("initial A missing 55 x 60: %v", tt.Texts())
	}

	tt.Key(0, ui.KeyRight)
	tt.Frame()

	// Atomically replace pathA with same size and identical mtime but new content & inode.
	tmp := filepath.Join(dir, "a.tmp")
	if err := os.WriteFile(tmp, rawA2, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmp, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, pathA); err != nil {
		t.Fatal(err)
	}

	tt.Key(0, ui.KeyLeft)
	tt.Frame()
	if !tt.HasText("· 80 × 40") {
		t.Fatalf("returning after equal-size same-mtime atomic replace showed stale image: %v", tt.Texts())
	}
	if _, stillCached := app.images[pathA]; stillCached {
		t.Fatal("stale thumbnail cache entry was not invalidated after atomic replace")
	}
}

func TestFilePanelExpandCorruptFileDoesNotFallbackToStalePreview(t *testing.T) {
	dir := t.TempDir()
	valid := makeTestPNG(t, 55, 60, color.RGBA{70, 130, 190, 255})
	path := filepath.Join(dir, "corrupt.png")
	if err := os.WriteFile(path, valid, 0o600); err != nil {
		t.Fatal(err)
	}

	app := New(newFakeSource(t))
	app.selected = "m:corrupt"
	app.applyEvents(model.Session{Key: "m:corrupt", Title: "损坏图片测试", CWD: dir, Engine: "codex"}, nil)
	app.openFileInPane(app.detail.Session, path, 0)

	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()
	if app.filePane == nil || app.filePane.preview == nil || app.filePane.preview.image == nil {
		t.Fatal("file panel did not load initial valid PNG")
	}

	// Overwrite with intact PNG header (signature + IHDR = 33 bytes) but truncated IDAT.
	truncated := append([]byte(nil), valid[:45]...)
	if err := os.WriteFile(path, truncated, 0o600); err != nil {
		t.Fatal(err)
	}

	app.openFilePanelLightbox(app.filePane)
	tt.Frame()
	if app.lightbox == nil || app.lightbox.items[0].src != nil {
		t.Fatalf("corrupt file silently fell back to stale preview image: %+v", app.lightbox)
	}
	if !tt.HasText("无法解码此图片") {
		t.Fatalf("missing decode error message for truncated PNG: %v", tt.Texts())
	}
}

func TestDraftAttachments65ImagesDoNotThrashCache(t *testing.T) {
	dir := t.TempDir()
	raw := makeFastFlatPNG(t, 1024, 1024, color.RGBA{70, 120, 190, 255})
	rawAlt := makeFastFlatPNG(t, 1024, 512, color.RGBA{190, 80, 70, 255})
	paths := make([]string, 65)
	for i := range paths {
		p := filepath.Join(dir, fmt.Sprintf("img-%02d.png", i))
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		paths[i] = p
	}

	app := New(newFakeSource(t))
	app.detail = nil
	app.newChat = &newChatState{
		Dir:         dir,
		Attachments: paths,
	}
	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()

	if len(app.images) == 0 || len(app.images) > imageCacheMaxEntries {
		t.Fatalf("expected bounded visible thumbnails cached, got %d", len(app.images))
	}
	if _, offscreen := app.images[paths[len(paths)-1]]; offscreen {
		t.Fatal("off-screen last draft thumbnail was eagerly decoded")
	}
	first := make(map[string]ui.ImageSource, len(app.images))
	for p, entry := range app.images {
		first[p] = entry.src
	}
	for frame := 1; frame <= 3; frame++ {
		tt.Frame()
		for p, want := range first {
			if got := app.images[p].src; got == nil || got != want {
				t.Fatalf("frame %d thrashing evicted %s", frame, p)
			}
		}
	}

	// Atomically replacing the first image must refresh only paths[0] without
	// evicting any other visible cached thumbnails.
	tmp := filepath.Join(dir, "img-00.tmp")
	if err := os.WriteFile(tmp, rawAlt, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, paths[0]); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if got := app.images[paths[0]].src; got == nil || got == first[paths[0]] {
		t.Fatal("replaced paths[0] thumbnail was not refreshed")
	}
	for p, want := range first {
		if p == paths[0] {
			continue
		}
		if got := app.images[p].src; got == nil || got != want {
			t.Fatalf("replacing paths[0] evicted untouched thumbnail %s", p)
		}
	}
}

func TestThumbnailAreaBoxPreservesFineStripes(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	for y := 0; y < 1080; y++ {
		for x := 0; x < 1920; x++ {
			if x%2 == 0 {
				img.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
			} else {
				img.SetRGBA(x, y, color.RGBA{0, 0, 0, 255})
			}
		}
	}
	dst := downsampleAreaBox(img, 480, 270)
	c := dst.RGBAAt(240, 135)
	if c.R < 100 || c.R > 155 || c.G < 100 || c.G > 155 || c.B < 100 || c.B > 155 {
		t.Fatalf("area downsampling aliased alternating stripes to %+v, want mid-gray", c)
	}
}

func makeTestJPEGWithEXIF(t *testing.T, w, h, orientation int, fillBeforeAPP1 bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 60}); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	// Build minimal APP1 Exif segment with Orientation tag.
	body := make([]byte, 6+8+2+12+4)
	copy(body[0:6], "Exif\x00\x00")
	copy(body[6:8], "II")
	binary.LittleEndian.PutUint16(body[8:10], 42)
	binary.LittleEndian.PutUint32(body[10:14], 8)
	binary.LittleEndian.PutUint16(body[14:16], 1)
	binary.LittleEndian.PutUint16(body[16:18], 0x0112)
	binary.LittleEndian.PutUint16(body[18:20], 3)
	binary.LittleEndian.PutUint32(body[20:24], 1)
	binary.LittleEndian.PutUint16(body[24:26], uint16(orientation))
	segLen := len(body) + 2
	var out bytes.Buffer
	out.Write(raw[:2]) // SOI
	if fillBeforeAPP1 {
		out.WriteByte(0xff)
	}
	out.Write([]byte{0xff, 0xe1, byte(segLen >> 8), byte(segLen)})
	out.Write(body)
	out.Write(raw[2:])
	return out.Bytes()
}

func TestThumbnailEXIFMatchesDecodeBitmapWithFillBytes(t *testing.T) {
	dir := t.TempDir()
	normalPath := filepath.Join(dir, "normal.jpg")
	filledPath := filepath.Join(dir, "filled.jpg")
	if err := os.WriteFile(normalPath, makeTestJPEGWithEXIF(t, 962, 608, 6, false), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filledPath, makeTestJPEGWithEXIF(t, 962, 608, 6, true), 0o600); err != nil {
		t.Fatal(err)
	}

	app := New(newFakeSource(t))
	for _, p := range []string{normalPath, filledPath} {
		thumb := app.loadImage(p)
		full, errText, _, _ := app.loadFullLocalImage(p)
		if thumb == nil || full == nil || errText != "" {
			t.Fatalf("%s failed to load: thumb=%v full=%v err=%q", p, thumb != nil, full != nil, errText)
		}
		tw, th := ui.ImageSize(thumb)
		fw, fh := ui.ImageSize(full)
		if (tw > th) != (fw > fh) {
			t.Fatalf("%s orientation mismatch: thumb=%.0fx%.0f full=%.0fx%.0f", p, tw, th, fw, fh)
		}
	}
}

func TestLoadImageRefreshesAfterEqualSizeSameMtimeAtomicReplace(t *testing.T) {
	dir := t.TempDir()
	raw1 := makeTestPNG(t, 55, 60, color.RGBA{180, 70, 70, 255})
	raw2 := makeTestPNG(t, 80, 40, color.RGBA{60, 160, 90, 255})
	targetLen := max(len(raw1), len(raw2))
	if len(raw1) < targetLen {
		raw1 = append(raw1, make([]byte, targetLen-len(raw1))...)
	}
	if len(raw2) < targetLen {
		raw2 = append(raw2, make([]byte, targetLen-len(raw2))...)
	}

	path := filepath.Join(dir, "thumb.png")
	fixedTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	if err := os.WriteFile(path, raw1, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}

	app := New(newFakeSource(t))
	src1 := app.loadImage(path)
	if w, h := ui.ImageSize(src1); w != 55 || h != 60 {
		t.Fatalf("initial thumb = %.0fx%.0f, want 55x60", w, h)
	}

	tmp := filepath.Join(dir, "thumb.tmp")
	if err := os.WriteFile(tmp, raw2, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmp, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}

	src2 := app.loadImage(path)
	if w, h := ui.ImageSize(src2); w != 80 || h != 40 {
		t.Fatalf("thumb after equal-size same-mtime atomic replace = %.0fx%.0f, want 80x40", w, h)
	}
}

func TestActiveFrame65ImagesReplaceOneDoesNotCascadeEvict(t *testing.T) {
	dir := t.TempDir()
	raw := makeFastFlatPNG(t, 160, 120, color.RGBA{60, 130, 190, 255})
	rawNew := makeFastFlatPNG(t, 120, 80, color.RGBA{190, 70, 60, 255})
	paths := make([]string, 66)
	for i := range paths {
		p := filepath.Join(dir, fmt.Sprintf("msg-%02d.png", i))
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		paths[i] = p
	}

	// Build 22 turns with 3 images each (66 active images in a tall viewport).
	events := make([]engine.Event, 0, 44)
	now := time.Now()
	for i := 0; i < 22; i++ {
		events = append(events,
			engine.Event{
				Type: engine.TypeUser,
				Time: now.Add(time.Duration(i*2) * time.Second),
				Text: engine.MessageWithImages(fmt.Sprintf("turn %d", i), paths[i*3:i*3+3]),
			},
			engine.Event{
				Type: engine.TypeAssistant,
				Time: now.Add(time.Duration(i*2+1) * time.Second),
				Text: "ok",
			},
		)
	}

	app := New(newFakeSource(t))
	app.selected = "m:66active"
	app.applyEvents(model.Session{Key: "m:66active", Title: "多图不连锁淘汰", CWD: dir, Engine: "codex", Status: "completed"}, events)
	tt := ui.NewTester(app.View, 1100, 5000)
	tt.Frame()

	if len(app.images) != len(paths) {
		t.Fatalf("expected all %d visible transcript thumbnails cached, got %d", len(paths), len(app.images))
	}
	first := make(map[string]ui.ImageSource, len(paths))
	for _, p := range paths {
		first[p] = app.images[p].src
	}

	// Atomically replace paths[0] and rebuild one frame.
	tmp := filepath.Join(dir, "msg-00.tmp")
	if err := os.WriteFile(tmp, rawNew, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, paths[0]); err != nil {
		t.Fatal(err)
	}
	tt.Frame()

	got0 := app.images[paths[0]].src
	if got0 == nil || got0 == first[paths[0]] {
		t.Fatal("replaced paths[0] was not reloaded")
	}
	if w, h := ui.ImageSize(got0); w != 120 || h != 80 {
		t.Fatalf("replaced paths[0] size = %.0fx%.0f, want 120x80", w, h)
	}
	for i := 1; i < len(paths); i++ {
		if got := app.images[paths[i]].src; got == nil || got != first[paths[i]] {
			t.Fatalf("replacing paths[0] cascade-evicted untouched image %d (%s)", i, paths[i])
		}
	}

	// Leaving the multi-image view trims back to imageCacheMaxEntries.
	app.newChat = &newChatState{Dir: dir}
	tt.Frame()
	if len(app.images) > imageCacheMaxEntries {
		t.Fatalf("cache stayed at %d after leaving 66-image view, want <= %d", len(app.images), imageCacheMaxEntries)
	}
}

func TestThumbnailYCbCrDownsampleLowAllocsAndSubImageSafe(t *testing.T) {
	src := image.NewYCbCr(image.Rect(0, 0, 4000, 3000), image.YCbCrSubsampleRatio420)
	for i := range src.Y {
		src.Y[i] = 180
	}
	for i := range src.Cb {
		src.Cb[i] = 128
		src.Cr[i] = 128
	}

	var dst *image.RGBA
	allocs := testing.AllocsPerRun(1, func() {
		dst = downsampleAreaBox(src, 480, 360)
	})
	if allocs > 50 {
		t.Fatalf("4000x3000 YCbCr downsample allocated %.0f objects, want <= 50", allocs)
	}
	c := dst.RGBAAt(240, 180)
	if c.A != 255 || c.R < 175 || c.R > 185 || c.G < 175 || c.G > 185 || c.B < 175 || c.B > 185 {
		t.Fatalf("4000x3000 YCbCr downsample color = %+v, want near (180,180,180,255)", c)
	}

	// Also verify odd-origin NYCbCrA sub-image does not panic on shift < 0 and
	// premultiplies alpha properly.
	nyc := image.NewNYCbCrA(image.Rect(0, 0, 8, 8), image.YCbCrSubsampleRatio420)
	for i := range nyc.Y {
		nyc.Y[i] = 255
	}
	for i := range nyc.Cb {
		nyc.Cb[i] = 128
		nyc.Cr[i] = 128
	}
	for i := range nyc.A {
		nyc.A[i] = 128
	}
	sub := nyc.SubImage(image.Rect(1, 1, 7, 7))
	subDst := downsampleAreaBox(sub, 4, 4)
	sc := subDst.RGBAAt(2, 2)
	if sc.A < 127 || sc.A > 129 || sc.R < 127 || sc.R > 129 {
		t.Fatalf("odd-origin NYCbCrA sub-image color = %+v, want near (128,128,128,128)", sc)
	}
}

func TestThumbnailFractionalAreaBoxPreservesLuminanceAndAlpha(t *testing.T) {
	// 720x360 -> 480x240 (1.5:1): two halves with identical 2/3 white stripe
	// density offset by 1 pixel must keep matching ~170 mean luminance.
	hatched := image.NewRGBA(image.Rect(0, 0, 720, 360))
	for y := 0; y < 360; y++ {
		for x := 0; x < 720; x++ {
			var on bool
			if x < 360 {
				on = x%3 != 2 // [255, 255, 0]
			} else {
				on = x%3 != 0 // [0, 255, 255]
			}
			if on {
				hatched.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
			} else {
				hatched.SetRGBA(x, y, color.RGBA{0, 0, 0, 255})
			}
		}
	}
	out := downsampleAreaBox(hatched, 480, 240)
	var leftSum, rightSum float64
	for y := 0; y < 240; y++ {
		for x := 0; x < 240; x++ {
			leftSum += float64(out.RGBAAt(x, y).R)
		}
		for x := 240; x < 480; x++ {
			rightSum += float64(out.RGBAAt(x, y).R)
		}
	}
	leftMean := leftSum / (240 * 240)
	rightMean := rightSum / (240 * 240)
	if math.Abs(leftMean-170) > 1.5 || math.Abs(rightMean-170) > 1.5 || math.Abs(leftMean-rightMean) > 1.0 {
		t.Fatalf("1.5x hatched means = (%.2f, %.2f), want both ~170", leftMean, rightMean)
	}

	// Transparent 3x1 -> 2x1 across RGBA, NRGBA, and Paletted must preserve
	// exact fractional coverage {85, 0, 0, 85} on both pixels with zero halo.
	rgbaImg := image.NewRGBA(image.Rect(0, 0, 3, 1))
	rgbaImg.SetRGBA(1, 0, color.RGBA{255, 0, 0, 255})

	nrgbaImg := image.NewNRGBA(image.Rect(0, 0, 3, 1))
	nrgbaImg.SetNRGBA(0, 0, color.NRGBA{255, 255, 255, 0})
	nrgbaImg.SetNRGBA(1, 0, color.NRGBA{255, 0, 0, 255})
	nrgbaImg.SetNRGBA(2, 0, color.NRGBA{255, 255, 255, 0})

	palImg := image.NewPaletted(image.Rect(0, 0, 3, 1), color.Palette{
		color.NRGBA{255, 255, 255, 0},
		color.NRGBA{255, 0, 0, 255},
	})
	palImg.SetColorIndex(0, 0, 0)
	palImg.SetColorIndex(1, 0, 1)
	palImg.SetColorIndex(2, 0, 0)

	for _, tc := range []struct {
		name string
		img  image.Image
	}{
		{"RGBA", rgbaImg},
		{"NRGBA", nrgbaImg},
		{"Paletted", palImg},
	} {
		dst := downsampleAreaBox(tc.img, 2, 1)
		want := color.RGBA{85, 0, 0, 85}
		for x := 0; x < 2; x++ {
			if got := dst.RGBAAt(x, 0); got != want {
				t.Fatalf("%s 3x1->2x1 pixel %d = %+v, want %+v", tc.name, x, got, want)
			}
		}
	}
}

func TestDraftAttachments160ImagesBoundedCacheAndOffscreenSkipped(t *testing.T) {
	dir := t.TempDir()
	raw := makeFastFlatPNG(t, 480, 480, color.RGBA{80, 140, 200, 255})
	paths := make([]string, 160)
	for i := range paths {
		p := filepath.Join(dir, fmt.Sprintf("draft-%03d.png", i))
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		paths[i] = p
	}

	app := New(newFakeSource(t))
	app.detail = nil
	app.newChat = &newChatState{
		Dir:         dir,
		Attachments: paths,
	}
	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()
	tt.Frame()

	checkBudget := func(stage string) {
		t.Helper()
		if len(app.images) > imageCacheMaxEntries {
			t.Fatalf("%s: cached %d entries, want <= %d", stage, len(app.images), imageCacheMaxEntries)
		}
		var totalPixels int64
		for _, item := range app.images {
			totalPixels += item.pixels
		}
		if totalPixels > imageCacheMaxPixels {
			t.Fatalf("%s: cached %d pixels, want <= %d", stage, totalPixels, imageCacheMaxPixels)
		}
	}
	checkBudget("initial")
	if _, loaded := app.images[paths[159]]; loaded {
		t.Fatal("off-screen last thumbnail paths[159] should not be decoded at top of scroll")
	}

	// Scroll down in steps through the full 160-image strip; cache must remain
	// bounded throughout, and the bottom row must decode lazily once visible.
	for _, y := range []float32{360, 720, 1080, 1600} {
		app.newChat.attachmentsScroll.Y = y
		tt.Frame()
		checkBudget(fmt.Sprintf("scrollY=%.0f", y))
	}
	if _, loaded := app.images[paths[159]]; !loaded {
		t.Fatal("paths[159] was not loaded after scrolling to bottom of attachment grid")
	}
}

func TestDraftAttachmentsDuplicatePathRestoreDoesNotPanicOrCollide(t *testing.T) {
	dir := t.TempDir()
	imgA := writeTestPNG(t, dir, "a.png", 64, 64, color.RGBA{70, 120, 190, 255})
	imgB := writeTestPNG(t, dir, "b.png", 64, 64, color.RGBA{190, 80, 70, 255})
	txtA := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(txtA, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	app := New(newFakeSource(t))
	app.selected = "m:dup"
	app.applyEvents(model.Session{Key: "m:dup", Title: "重复附件测试", CWD: dir, Engine: "codex"}, nil)
	app.attachments = []string{imgA, txtA}
	app.restorePending("m:dup", []pendingSend{{
		Key:         "m:dup",
		Text:        "recalled",
		Attachments: []string{imgA, txtA, imgB},
	}})
	if len(app.attachments) != 3 {
		t.Fatalf("restorePending did not deduplicate attachments: %v", app.attachments)
	}

	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()

	// Even if duplicate paths are injected directly into a draft list (both inline
	// and virtualized sizes), rendering must assign unique element keys without panicking.
	dupList := make([]string, 0, 24)
	for i := 0; i < 20; i++ {
		dupList = append(dupList, imgA)
	}
	dupList = append(dupList, txtA, txtA)
	app.attachments = dupList
	tt.Frame()
}

func TestDraftAttachmentsMixedAndShrinkBoundViewportImmediately(t *testing.T) {
	dir := t.TempDir()
	raw := makeFastFlatPNG(t, 120, 120, color.RGBA{80, 130, 190, 255})
	mixed := make([]string, 0, 24)
	imagesOnly := make([]string, 0, 12)
	for i := 0; i < 12; i++ {
		img := filepath.Join(dir, fmt.Sprintf("img-%02d.png", i))
		if err := os.WriteFile(img, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		txt := filepath.Join(dir, fmt.Sprintf("very-long-attachment-filename-number-%02d-for-wrap-check.txt", i))
		if err := os.WriteFile(txt, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		mixed = append(mixed, img, txt)
		imagesOnly = append(imagesOnly, img)
	}

	// 12 images interleaved with 12 long-filename files must stay bounded so the
	// file strip scrolls and the composer editor remains inside the 740px viewport.
	app := New(newFakeSource(t))
	app.detail = nil
	app.newChat = &newChatState{
		Dir:         dir,
		Attachments: mixed,
	}
	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()
	if app.newChat.attachmentsFileScroll.MaxY <= 0 {
		t.Fatalf("expected 12 long-filename file chips to scroll within MaxHeight, got MaxY=%.1f", app.newChat.attachmentsFileScroll.MaxY)
	}
	if rect, ok := tt.Find("输入消息…"); ok && rect.Y+rect.H > 740 {
		t.Fatalf("composer editor pushed below 740px viewport: %+v", rect)
	}

	// Pure 12 images fit in 2 inline rows at 1100px width, and must switch to the
	// bounded scroll layout on the very first frame after shrinking to 870px.
	app.newChat.Attachments = imagesOnly
	tt.Frame()
	if app.newChat.attachmentsScroll.MaxY != 0 {
		t.Fatalf("12 images at 1100px width should fit in 2 inline rows, got MaxY=%.1f", app.newChat.attachmentsScroll.MaxY)
	}
	tt.SetSize(870, 740)
	tt.Frame()
	if app.newChat.attachmentsScroll.MaxY <= 0 {
		t.Fatalf("shrinking window 1100->870 did not switch 12 images to scrollable grid on first frame: MaxY=%.1f", app.newChat.attachmentsScroll.MaxY)
	}
}

func TestDraftAttachmentsSameSessionNewBatchResetsScroll(t *testing.T) {
	dir := t.TempDir()
	raw := makeFastFlatPNG(t, 120, 120, color.RGBA{70, 120, 190, 255})
	batchA := make([]string, 50)
	batchB := make([]string, 50)
	for i := 0; i < 50; i++ {
		pa := filepath.Join(dir, fmt.Sprintf("a-%02d.png", i))
		pb := filepath.Join(dir, fmt.Sprintf("b-%02d.png", i))
		if err := os.WriteFile(pa, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pb, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		batchA[i] = pa
		batchB[i] = pb
	}

	app := New(newFakeSource(t))
	app.selected = "m:batch-scroll"
	app.applyEvents(model.Session{Key: "m:batch-scroll", Title: "批次滚动重置", CWD: dir, Engine: "codex"}, nil)
	app.attachments = append([]string(nil), batchA...)

	tt := ui.NewTester(app.View, 1100, 740)
	tt.Frame()
	app.attachmentsScroll.Y = 420
	tt.Frame()
	if app.attachmentsScroll.Y <= 0 {
		t.Fatalf("expected scrolled attachment strip before send, got Y=%.1f", app.attachmentsScroll.Y)
	}

	// Sending clears attachments and resets scroll synchronously; immediately staging
	// a new 50-image batch in the same session must start at Y=0 with batchB[0] visible.
	if !app.send("first batch") {
		t.Fatal("send returned false")
	}
	app.attachments = append([]string(nil), batchB...)
	tt.Frame()
	if app.attachmentsScroll.Y != 0 {
		t.Fatalf("new batch inherited stale scroll offset Y=%.1f, want 0", app.attachmentsScroll.Y)
	}
	if _, loaded := app.images[batchB[0]]; !loaded {
		t.Fatal("first image of new batch was not rendered at top of attachment strip")
	}
}

func TestThumbnail16BitPNGAndCMYKLowAllocsAndAccurate(t *testing.T) {
	// 4000x3000 16-bit transparent NRGBA64 must run on the zero-alloc fast path.
	big := image.NewNRGBA64(image.Rect(0, 0, 4000, 3000))
	for off := 0; off < len(big.Pix); off += 8 {
		big.Pix[off] = 0x80
		big.Pix[off+1] = 0x80
		big.Pix[off+2] = 0x40
		big.Pix[off+3] = 0x40
		big.Pix[off+4] = 0xc0
		big.Pix[off+5] = 0xc0
		big.Pix[off+6] = 0xff
		big.Pix[off+7] = 0xff
	}
	var bigDst *image.RGBA
	allocs := testing.AllocsPerRun(1, func() {
		bigDst = downsampleAreaBox(big, 480, 360)
	})
	if allocs > 50 {
		t.Fatalf("4000x3000 NRGBA64 downsample allocated %.0f objects, want <= 50", allocs)
	}
	if got, want := bigDst.RGBAAt(240, 180), (color.RGBA{128, 64, 192, 255}); got != want {
		t.Fatalf("4000x3000 NRGBA64 pixel = %+v, want %+v", got, want)
	}

	// Fractional 3x1 -> 2x1 premultiplied accuracy across NRGBA64 and RGBA64.
	n64 := image.NewNRGBA64(image.Rect(0, 0, 3, 1))
	n64.SetNRGBA64(0, 0, color.NRGBA64{0xffff, 0xffff, 0xffff, 0})
	n64.SetNRGBA64(1, 0, color.NRGBA64{0xffff, 0, 0, 0xffff})
	n64.SetNRGBA64(2, 0, color.NRGBA64{0xffff, 0xffff, 0xffff, 0})

	r64 := image.NewRGBA64(image.Rect(0, 0, 3, 1))
	r64.SetRGBA64(1, 0, color.RGBA64{0xffff, 0, 0, 0xffff})

	for _, tc := range []struct {
		name string
		img  image.Image
	}{
		{"NRGBA64", n64},
		{"RGBA64", r64},
	} {
		dst := downsampleAreaBox(tc.img, 2, 1)
		want := color.RGBA{85, 0, 0, 85}
		for x := 0; x < 2; x++ {
			if got := dst.RGBAAt(x, 0); got != want {
				t.Fatalf("%s 3x1->2x1 pixel %d = %+v, want %+v", tc.name, x, got, want)
			}
		}
	}

	// Gray16 and CMYK 3x1 -> 2x1 fractional accuracy.
	g16 := image.NewGray16(image.Rect(0, 0, 3, 1))
	g16.SetGray16(1, 0, color.Gray16{0xffff})
	gDst := downsampleAreaBox(g16, 2, 1)
	for x := 0; x < 2; x++ {
		if got, want := gDst.RGBAAt(x, 0), (color.RGBA{85, 85, 85, 255}); got != want {
			t.Fatalf("Gray16 3x1->2x1 pixel %d = %+v, want %+v", x, got, want)
		}
	}

	cmyk := image.NewCMYK(image.Rect(0, 0, 3, 1))
	cmyk.SetCMYK(0, 0, color.CMYK{0, 0, 0, 255})   // black
	cmyk.SetCMYK(1, 0, color.CMYK{0, 255, 255, 0}) // red
	cmyk.SetCMYK(2, 0, color.CMYK{0, 0, 0, 255})   // black
	cDst := downsampleAreaBox(cmyk, 2, 1)
	for x := 0; x < 2; x++ {
		if got, want := cDst.RGBAAt(x, 0), (color.RGBA{85, 0, 0, 255}); got != want {
			t.Fatalf("CMYK 3x1->2x1 pixel %d = %+v, want %+v", x, got, want)
		}
	}
}

func TestDraftAttachmentsResultPanelAndReviewWorkspaceWidth(t *testing.T) {
	dir := t.TempDir()
	raw := makeFastFlatPNG(t, 120, 120, color.RGBA{70, 120, 190, 255})
	paths := make([]string, 12)
	for i := range paths {
		p := filepath.Join(dir, fmt.Sprintf("res-%02d.png", i))
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		paths[i] = p
	}

	app := New(newFakeSource(t))
	app.selected = "m:res-width"
	app.applyEvents(model.Session{Key: "m:res-width", Title: "结果侧栏宽度", CWD: dir, Engine: "codex"}, nil)
	app.attachments = paths

	tt := ui.NewTester(app.View, 1350, 900)
	tt.Frame()
	if app.attachmentsScroll.MaxY != 0 {
		t.Fatalf("12 images in 1350x900 baseline should fit inline, got MaxY=%.1f", app.attachmentsScroll.MaxY)
	}

	// Opening the ordinary turn-result side panel does not narrow the composer
	// below it, so 12 staged images must stay in 2 inline rows (MaxY == 0).
	app.results.panel = &turnResultPanel{
		key:  "m:res-width",
		turn: "t1",
		summary: turnresult.Reply{
			Artifacts: []turnresult.Asset{{ID: "a1", Name: "report.txt", Status: "ready"}},
		},
	}
	tt.Frame()
	if app.resultReviewOpen() {
		t.Fatal("expected ordinary result side panel (reviewOpen == false)")
	}
	if app.attachmentsScroll.MaxY != 0 {
		t.Fatalf("ordinary result side panel compressed composer attachments into scrolling (MaxY=%.1f)", app.attachmentsScroll.MaxY)
	}

	// Opening the 3-column result-review workspace moves composer into the left
	// 420px column, so 12 staged images must switch to the bounded scrollable grid.
	app.results.panel.filesLoaded = true
	app.results.panel.summary.Review.Summary = turnreview.Summary{
		Status:    turnreview.StatusReady,
		Version:   "v1",
		FileCount: 1,
	}
	tt.Frame()
	if !app.resultReviewOpen() {
		t.Fatal("expected resultReviewOpen == true")
	}
	if app.attachmentsScroll.MaxY <= 0 {
		t.Fatalf("result-review 420px column did not switch 12 images to scrollable grid: MaxY=%.1f", app.attachmentsScroll.MaxY)
	}
}

func TestLocalLightboxReloadsOnlyOnRequest(t *testing.T) {
	dir := t.TempDir()
	path := writeTestPNG(t, dir, "chart.png", 30, 20, color.RGBA{A: 255})
	a := New(newFakeSource(t))
	a.openSession("m:a")
	a.openLocalImageLightbox(a.detail.Session, []string{path}, 0, false)
	item := &a.lightbox.items[0]
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	writeTestPNG(t, dir, "chart.png", 50, 40, color.RGBA{A: 255})
	item.snapshot.change = previewChange(path, item.snapshot.version)
	w.Frame()
	if width, _ := ui.ImageSize(item.src); width != 30 || !w.HasText("文件已更新") {
		t.Fatalf("width before reload %v", width)
	}
	clickAccess(t, w, "加载最新版")
	if width, _ := ui.ImageSize(item.src); width != 50 || item.snapshot.change != "" {
		t.Fatalf("width after reload %v", width)
	}
}
