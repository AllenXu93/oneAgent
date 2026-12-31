package view

import (
	"encoding/json"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

// Desktop UI layout contract (measured in DIPs at scale 1):
//   - macOS hidden title bar: 32pt tall, 76pt traffic-light inset on the left.
//   - Windows: 1512×880 and 760×520, both with a 300pt expanded sidebar.
//   - A normal session's single-line header starts at the pane's top edge
//     (no separate 32pt empty drag band above it) while the system controls,
//     sidebar expand entry, detail disclosure, and toolbar stay interactive.
//   - Both the new-conversation card and the normal conversation composer
//     expose real Agent, Model, and Thinking triggers at 32pt height / 13pt
//     label type, with single-line, unclipped menu rows and a check mark on
//     the active choice.

const (
	testTitleBarHeight = 32
	testTitleBarLeft   = 76
	testSidebarWidth   = 300
)

var desktopLayoutSizes = [][2]int{{1512, 880}, {760, 520}}

// layoutFakeSource returns a deterministic in-memory source with two engines
// so every Agent, Model, and Thinking menu has multiple rows to measure.
func layoutFakeSource(t *testing.T) *fakeSource {
	t.Helper()
	fs := newFakeSource(t)
	fs.engineCatalog = []source.EngineInfo{
		{
			ID: "claude", Name: "Claude Code", Installed: true,
			Models:       []string{"claude-opus-5.5", "claude-sonnet-5"},
			DefaultModel: "claude-opus-5.5",
			Efforts:      []string{"low", "medium", "high", "max"},
		},
		{
			ID: "codex", Name: "Codex", Installed: true,
			Models:       []string{"gpt-5.6-sol", "gpt-5.6-mini"},
			DefaultModel: "gpt-5.6-sol",
			Efforts:      []string{"low", "medium", "high"},
		},
	}
	return fs
}

func newDesktopLayoutTester(t *testing.T, width, height int) (*App, *ui.Tester) {
	t.Helper()
	app := New(layoutFakeSource(t))
	app.sidebarWidth = testSidebarWidth
	app.mode = int(tree.ByLocal)
	app.watching.Wait()
	w := ui.NewTester(app.View, width, height)
	// Simulate the real macOS hidden title bar rather than mygo's default.
	w.SetTitleBar(ui.TitleBar{Height: testTitleBarHeight, Left: testTitleBarLeft})
	w.Frame()
	return app, w
}

type triggerGeom struct {
	Label      string  `json:"label"`
	Found      bool    `json:"found"`
	TextX      float32 `json:"text_x"`
	TextY      float32 `json:"text_y"`
	TextW      float32 `json:"text_w"`
	TextH      float32 `json:"text_h"`
	InnerH     float32 `json:"inner_h"`
	ChipX      float32 `json:"chip_x"`
	ChipY      float32 `json:"chip_y"`
	ChipW      float32 `json:"chip_w"`
	ChipH      float32 `json:"chip_h"`
	WithinPane bool    `json:"within_pane"`
}

// measureTrigger locates a trigger by its exact semantic label and measures
// both the 30pt interior fill and the 32pt outer hit box (30pt interior +
// 1pt top/bottom border). mygo's Find returns the label's ink box (12.37pt
// tall at 10.5pt type, 15.31pt at 13pt type), so the chip border gives the
// true control height.
func measureTrigger(t *testing.T, w *ui.Tester, label string, paneLeft float32) triggerGeom {
	t.Helper()
	w.Frame()
	r, ok := w.Find(label)
	g := triggerGeom{Label: label, Found: ok, TextX: r.X, TextY: r.Y, TextW: r.W, TextH: r.H}
	if !ok {
		return g
	}
	img := w.Image()
	b := img.Bounds()
	clamp := func(v, lo, hi int) int {
		if v < lo {
			return lo
		}
		if v > hi {
			return hi
		}
		return v
	}
	dist := func(a, c color.RGBA) int {
		d := func(x, y uint8) int { return int(math.Abs(float64(x) - float64(y))) }
		return max(d(a.R, c.R), d(a.G, c.G), d(a.B, c.B))
	}
	// Sample just inside the label's left ink edge, clear of the engine icon,
	// chevron, and the composer's outer drop shadow.
	x := clamp(int(r.X)+1, 0, b.Dx()-1)
	yAbove := clamp(int(r.Y)-1, 0, b.Dy()-1)
	yBelow := clamp(int(r.Y+r.H)+1, 0, b.Dy()-1)
	bgAbove := img.RGBAAt(x, yAbove)
	bgBelow := img.RGBAAt(x, yBelow)

	top := yAbove
	for top > 0 && dist(img.RGBAAt(x, top-1), bgAbove) < 18 {
		top--
	}
	bot := yBelow
	for bot < b.Dy()-1 && dist(img.RGBAAt(x, bot+1), bgBelow) < 18 {
		bot++
	}
	if bot > top {
		// top..bot is the interior fill between the 1pt border rows; the
		// outer border-box (and click hit area) adds 1pt on each side.
		g.InnerH = float32(bot - top + 1)
		g.ChipY = float32(top - 1)
		g.ChipH = g.InnerH + 2
	}

	// Horizontal extent along the label's vertical center.
	midY := clamp(int(r.Y+r.H/2), 0, b.Dy()-1)
	bgLeft := img.RGBAAt(clamp(int(r.X)-1, 0, b.Dx()-1), midY)
	left := clamp(int(r.X)-1, 0, b.Dx()-1)
	for left > 0 && dist(img.RGBAAt(left-1, midY), bgLeft) < 18 {
		left--
	}
	bgRight := img.RGBAAt(clamp(int(r.X+r.W)+1, 0, b.Dx()-1), midY)
	right := clamp(int(r.X+r.W)+1, 0, b.Dx()-1)
	for right < b.Dx()-1 && dist(img.RGBAAt(right+1, midY), bgRight) < 18 {
		right++
	}
	if right > left && right-left < 400 {
		g.ChipX = float32(left)
		g.ChipW = float32(right - left + 1)
	}
	winW, winH := wSize(w)
	g.WithinPane = r.X >= paneLeft && r.X+r.W <= float32(winW) &&
		r.Y >= 0 && r.Y+r.H <= float32(winH) && g.ChipW >= 12
	return g
}

func wSize(w *ui.Tester) (int, int) {
	img := w.Image()
	return img.Bounds().Dx(), img.Bounds().Dy()
}

// assertTrigger32 checks the target trigger geometry: a 30pt inner box inside
// a 32pt outer border-box hit area, and 13pt label type (15.31pt ink box in
// mygo/ui, vs 12.37pt at 10.5pt).
func assertTrigger32(t *testing.T, g triggerGeom) {
	t.Helper()
	if !g.Found {
		t.Fatalf("trigger %q not rendered", g.Label)
	}
	if g.InnerH < 28.5 || g.InnerH > 30.5 {
		t.Errorf("trigger %q inner fill height = %.2f, want 30 (baseline was ~17–18)", g.Label, g.InnerH)
	}
	if g.ChipH < 31.0 || g.ChipH > 33.0 {
		t.Errorf("trigger %q outer border-box height = %.2f, want 32 (baseline was ~20)", g.Label, g.ChipH)
	}
	if g.TextH < 14.2 || g.TextH > 16.5 {
		t.Errorf("trigger %q label ink height = %.2f, want ~15.31 for 13pt type (10.5pt gives 12.37)", g.Label, g.TextH)
	}
}

// normalThinkingLabel matches the thinking trigger's label in both the
// baseline ("高") and the prefixed copy ("推理 · 高").
func normalThinkingLabel(w *ui.Tester) string {
	if w.HasText("推理 · 高") {
		return "推理 · 高"
	}
	return "高"
}

// menuRowPitch opens a picker and measures the center-to-center distance of
// consecutive single-line option labels, which equals row height + row gap.
// When a menu row shares its label with the trigger (e.g. the active model
// or agent), the match sitting at the trigger's Y is excluded.
func menuRowPitch(t *testing.T, w *ui.Tester, trigger, first, second string) (float32, bool) {
	t.Helper()
	triggerRect, _ := w.Find(trigger)
	if err := w.Click(trigger); err != nil {
		t.Fatalf("open %q menu: %v", trigger, err)
	}
	w.Advance(200 * time.Millisecond)
	w.Frame()
	r1, ok1 := findMenuRowRect(w, triggerRect, first)
	r2, ok2 := findMenuRowRect(w, triggerRect, second)
	if !ok1 || !ok2 {
		closePicker(t, w)
		return 0, false
	}
	pitch := float32(math.Abs(float64((r2.Y + r2.H/2) - (r1.Y + r1.H/2))))
	closePicker(t, w)
	return pitch, true
}

// findMenuRowRect returns the topmost option row named label inside an open
// picker, excluding the trigger node itself when the active choice repeats
// the trigger's label (e.g. "claude-opus-5.5" or "Claude Code").
func findMenuRowRect(w *ui.Tester, triggerRect ui.Rect, label string) (ui.Rect, bool) {
	var best ui.Rect
	found := false
	for _, a := range w.AccessAll() {
		// The focusable option includes its trailing check. Measure the
		// inner text so the check is outside the rectangle under test.
		if a.Role == ui.RoleListItem || a.Role == ui.RoleOption || a.Name != label || math.Abs(float64(a.Bounds.Y-triggerRect.Y)) <= 2 {
			continue
		}
		if !found || a.Bounds.Y < best.Y {
			best, found = a.Bounds, true
		}
	}
	return best, found
}

func closePicker(t *testing.T, w *ui.Tester) {
	t.Helper()
	w.Key(0, ui.KeyEscape)
	w.Frame()
}

func TestNormalSessionHeaderTopEdgeAndToolbar(t *testing.T) {
	for _, size := range desktopLayoutSizes {
		t.Run(sizeName(size), func(t *testing.T) {
			app, w := newDesktopLayoutTester(t, size[0], size[1])

			// The system traffic-light inset must stay clear of the sidebar toggle.
			toggle, ok := w.Access("收起侧边栏")
			if !ok || toggle.Bounds.X < testTitleBarLeft || toggle.Bounds.Y >= testTitleBarHeight {
				t.Fatalf("expanded sidebar toggle overlaps window controls or missing: %+v", toggle)
			}

			// A normal session's header starts at the top edge of the pane in a
			// single line, without a separate 32pt empty drag row above it.
			heading, ok := w.AccessByRole(ui.RoleHeading, "")
			if !ok || heading.Bounds.Y >= testTitleBarHeight || heading.Bounds.H > 24 {
				t.Fatalf("normal session header must sit at the top edge on one line, got %+v", heading)
			}
			title, ok := w.Find("Fix long-…xt pricing")
			if !ok {
				title, ok = w.Find("Fix long-context pricing")
			}
			if !ok || title.Y >= testTitleBarHeight || title.H > 22 {
				t.Fatalf("session title is pushed down or wrapped: %+v ok=%v", title, ok)
			}

			// Sidebar rows stay single-line and compact (no 32pt blank row).
			if row, ok := w.Access("Fix long-context pricing 刚刚"); ok {
				if row.Bounds.H > 34 || row.Bounds.W <= 0 {
					t.Fatalf("sidebar session row wrapped or has an empty row: %+v", row.Bounds)
				}
			}

			// Detail disclosure and toolbar interactions still work.
			beforeDetail, _ := w.Find("展开或收起文件栏")
			clickAccess(t, w, "会话详情：模型、用量与目录")
			if !app.headerDetail {
				t.Fatal("detail toggle did not unfold header details")
			}
			if _, ok := w.Access("复制路径"); !ok {
				t.Fatal("unfolded header details missing directory actions")
			}
			clickAccess(t, w, "会话详情：模型、用量与目录")
			if app.headerDetail {
				t.Fatal("detail toggle did not collapse header details")
			}
			afterDetail, _ := w.Find("展开或收起文件栏")
			if beforeDetail != afterDetail {
				t.Fatalf("collapsing details shifted toolbar from %+v to %+v", beforeDetail, afterDetail)
			}

			clickAccess(t, w, "工具栏选项")
			if !w.HasText("自动隐藏工具栏") {
				t.Fatal("toolbar options menu did not open")
			}
			closePicker(t, w)

			clickAccess(t, w, "展开或收起文件栏")
			if app.filePane == nil {
				t.Fatal("file pane did not open from header toolbar")
			}
			clickAccess(t, w, "展开或收起文件栏")
			if app.filePane != nil {
				t.Fatal("file pane did not close")
			}

			// Collapse and re-expand keeps the toggle in place and preserves state.
			app.draft = "顶边布局草稿"
			if err := w.Click("收起侧边栏"); err != nil {
				t.Fatal(err)
			}
			w.Frame()
			expand, ok := w.Access("展开侧边栏")
			if !ok || expand.Bounds != toggle.Bounds || app.selected != "m:a" || app.draft != "顶边布局草稿" {
				t.Fatalf("collapsed expand entry moved or lost state: %+v vs %+v", expand.Bounds, toggle.Bounds)
			}
			clickAccess(t, w, "展开侧边栏")
			if app.sidebarCollapsed || app.sidebarWidth != testSidebarWidth {
				t.Fatalf("sidebar did not restore: collapsed=%v width=%v", app.sidebarCollapsed, app.sidebarWidth)
			}
		})
	}
}

func TestComposerTriggersGeometryAndMenus(t *testing.T) {
	_, w := newDesktopLayoutTester(t, 1512, 880)

	t.Run("normal-session", func(t *testing.T) {
		thinking := normalThinkingLabel(w)
		var modelGeom triggerGeom
		for _, label := range []string{"CLI · Claude", "claude-opus-5.5", thinking} {
			g := measureTrigger(t, w, label, testSidebarWidth)
			assertTrigger32(t, g)
			if label == "claude-opus-5.5" {
				modelGeom = g
			}
		}
		// Click near the top edge of the 32pt outer hit box (not just the
		// label center) to verify the enlarged target is truly interactive.
		w.ClickAt(modelGeom.ChipX+14, modelGeom.ChipY+3)
		w.Advance(200 * time.Millisecond)
		w.Frame()
		if r, ok := w.Find("默认"); !ok || math.Abs(float64(r.Y-modelGeom.ChipY)) < 1 {
			t.Fatalf("clicking the model trigger's outer hit area did not open its menu")
		}
		closePicker(t, w)

		// Thinking menu rows are single-line, uniform, and carry a check icon.
		// Using the thinking menu avoids the model menu's search-box scroll
		// and the selected row's label colliding with the trigger.
		if pitch, ok := menuRowPitch(t, w, thinking, "默认", "低"); !ok || pitch < 20 || pitch > 40 {
			t.Errorf("normal thinking menu row pitch = %.2f ok=%v, want single-line uniform rows", pitch, ok)
		}
		if err := w.Click(thinking); err != nil {
			t.Fatal(err)
		}
		w.Advance(200 * time.Millisecond)
		w.Frame()
		assertMenuCheckMark(t, w, thinking, "高")
		if err := w.Click("中"); err != nil {
			t.Fatal(err)
		}
		w.Frame()
		if !w.HasText("推理 · 中") && !w.HasText("中") {
			t.Fatal("choosing a thinking level did not update the normal composer trigger")
		}
	})

	t.Run("new-chat", func(t *testing.T) {
		app, w := newDesktopLayoutTester(t, 1512, 880)
		app.openNewChat("/repo/oneAgent")
		app.watching.Wait()
		w.Frame()
		for _, label := range []string{"CLI · Claude", "默认（claude-opus-5.5）", "推理 · 默认"} {
			g := measureTrigger(t, w, label, testSidebarWidth)
			assertTrigger32(t, g)
		}
		if pitch, ok := menuRowPitch(t, w, "推理 · 默认", "默认", "低"); !ok || pitch < 20 || pitch > 40 {
			t.Errorf("new-chat effort menu row pitch = %.2f ok=%v, want single-line uniform rows", pitch, ok)
		}
		if err := w.Click("推理 · 默认"); err != nil {
			t.Fatal(err)
		}
		w.Advance(200 * time.Millisecond)
		w.Frame()
		assertMenuCheckMark(t, w, "推理 · 默认", "默认")
		closePicker(t, w)
		if pitch, ok := menuRowPitch(t, w, "CLI · Claude", "Claude", "Codex"); !ok || pitch < 20 || pitch > 40 {
			t.Errorf("new-chat agent menu row pitch = %.2f ok=%v, want single-line uniform rows", pitch, ok)
		}
		if err := w.Click("CLI · Claude"); err != nil {
			t.Fatal(err)
		}
		w.Advance(200 * time.Millisecond)
		w.Frame()
		if err := w.Click("Codex"); err != nil {
			t.Fatal(err)
		}
		w.Frame()
		if app.newChat.Engine != "codex" || !w.HasText("gpt-5.6-sol") {
			t.Fatalf("switching new-chat agent did not sync model choices: %+v", app.newChat)
		}
	})
}

// assertMenuCheckMark verifies the selected menu row draws the 9×9 check icon
// at the row's trailing edge (dark ink where unselected rows stay blank).
func assertMenuCheckMark(t *testing.T, w *ui.Tester, trigger, selected string) {
	t.Helper()
	triggerRect, _ := w.Find(trigger)
	r, ok := findMenuRowRect(w, triggerRect, selected)
	if !ok {
		t.Fatalf("selected menu row %q missing from open %q menu", selected, trigger)
	}
	img := w.Image()
	// The trailing check icon sits 8–40pt to the right of the option label
	// inside the popover's white panel.
	centerY := int(r.Y + r.H/2)
	found := false
	for x := int(r.X+r.W) + 6; x <= int(r.X+r.W)+90; x++ {
		for y := centerY - 5; y <= centerY+5; y++ {
			if x < 0 || y < 0 || x >= img.Bounds().Dx() || y >= img.Bounds().Dy() {
				continue
			}
			c := img.RGBAAt(x, y)
			if c.R < 110 && c.G < 110 && c.B < 110 && c.A > 200 {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("selected menu row %q has no visible trailing check icon", selected)
	}
}

// assertActionButtonsInWindow locates the composer's real send and stop
// buttons by their accessible role and verifies their outer hit boxes stay
// inside the window's bottom-right corner.
func assertActionButtonsInWindow(t *testing.T, w *ui.Tester, winW, winH float32) {
	t.Helper()
	w.Frame()
	found := map[string]ui.Rect{}
	for _, a := range w.AccessAll() {
		// mygo exposes labelled clickable rows as RoleGroup rather than
		// RoleButton, so match the accessible name and tooltip directly.
		switch {
		case a.Name == "停止本轮" || a.Description == "停止本轮，保留排队消息":
			found["stop"] = a.Bounds
		case a.Name == "发送" || a.Name == "排队" && a.Role == ui.RoleButton:
			found["send"] = a.Bounds
		}
	}
	for _, kind := range []string{"stop", "send"} {
		r, ok := found[kind]
		if !ok {
			t.Errorf("composer %s button missing from accessibility tree", kind)
			continue
		}
		t.Logf("%s button hit box: %+v", kind, r)
		if r.X < testSidebarWidth || r.X+r.W > winW || r.Y < 0 || r.Y+r.H > winH {
			t.Errorf("composer %s button out of %gx%g window: %+v", kind, winW, winH, r)
		}
		if r.W < 24 || r.H < 24 {
			t.Errorf("composer %s button hit target too small: %+v", kind, r)
		}
	}
}

// scrollSidebarToRow scrolls the sidebar list with real pointer-scroll events
// until the row showing title is laid out visibly inside the sidebar. mygo's
// Find reports a zero-sized rect for a clipped label, so a positive rect in the
// sidebar column is the signal that the row can be clicked.
func scrollSidebarToRow(t *testing.T, w *ui.Tester, title string) {
	t.Helper()
	const (
		pointerX = 140
		pointerY = 330
		targetY  = 320
	)
	for i := 0; i < 40; i++ {
		w.Frame()
		r, ok := w.Find(title)
		if ok && r.W > 0 && r.H > 0 &&
			r.X >= 0 && r.X+r.W <= testSidebarWidth &&
			r.Y+r.H/2 >= testTitleBarHeight && r.Y+r.H/2 <= 490 {
			return
		}
		dy := float32(60)
		if ok && r.W > 0 && r.H > 0 {
			dy = r.Y - targetY
			if dy > 80 {
				dy = 80
			}
			if dy < -80 {
				dy = -80
			}
			if dy == 0 {
				return
			}
		}
		w.Scroll(pointerX, pointerY, 0, dy)
		w.Frame()
	}
	t.Fatalf("real sidebar scroll did not make %q visible", title)
}

func TestNarrowWindowComposerGrowthAndDrafts(t *testing.T) {
	app, w := newDesktopLayoutTester(t, 760, 520)

	// Every trigger and toolbar action must stay inside the 460pt main pane
	// with a usable hit target — never squeezed to a 1pt sliver.
	normalLabels := []string{"CLI · Claude", "claude-opus-5.5", normalThinkingLabel(w)}
	for _, label := range normalLabels {
		g := measureTrigger(t, w, label, testSidebarWidth)
		if !g.Found || !g.WithinPane || g.TextW < 8 {
			t.Errorf("narrow normal-session trigger clipped: %+v", g)
		}
	}
	for _, name := range []string{"会话详情：模型、用量与目录", "展开或收起文件栏", "工具栏选项"} {
		a, ok := w.Access(name)
		if !ok || a.Bounds.X < testSidebarWidth || a.Bounds.X+a.Bounds.W > 760 || a.Bounds.W < 20 {
			t.Errorf("narrow header control clipped or missing: %s %+v ok=%v", name, a.Bounds, ok)
		}
	}

	// Composer input grows with lines up to 7, keeping the card on screen.
	ta, ok := w.AccessByRole(ui.RoleTextField, "")
	if !ok {
		t.Fatal("normal composer text box missing")
	}
	w.ClickAt(ta.Bounds.X+20, ta.Bounds.Y+ta.Bounds.H/2)
	w.Frame()
	if active, _ := w.TextInputActive(); !active {
		t.Fatal("composer input did not take focus")
	}
	// Composer input grows upward with lines up to its cap while the bottom
	// action bar stays anchored inside the 520pt window. Every growth step is
	// bounded and verifies that Shift+Enter actually appended a newline.
	growTo := func(n int) {
		t.Helper()
		if n >= 1 && !strings.Contains(app.draft, "第一行") {
			w.Type("第一行")
			w.Frame()
		}
		target := n - 1
		extra := target - strings.Count(app.draft, "\n")
		if extra < 0 {
			t.Fatalf("growTo(%d) cannot shrink a %d-newline draft: %q", n, strings.Count(app.draft, "\n"), app.draft)
		}
		for step := 0; step < extra; step++ {
			before := strings.Count(app.draft, "\n")
			w.Key(ui.Shift, ui.KeyEnter)
			w.Type("草稿行")
			w.Frame()
			if after := strings.Count(app.draft, "\n"); after != before+1 {
				t.Fatalf("Shift+Enter failed at growth step %d/%d (newlines %d -> %d)", step+1, extra, before, after)
			}
		}
	}
	growTo(1)
	ta1, _ := w.AccessByRole(ui.RoleTextField, "")
	growTo(4)
	ta4, _ := w.AccessByRole(ui.RoleTextField, "")
	growTo(10)
	ta10, _ := w.AccessByRole(ui.RoleTextField, "")
	if !(ta4.Bounds.Y < ta1.Bounds.Y && ta10.Bounds.Y <= ta4.Bounds.Y) {
		t.Errorf("multiline composer did not grow upward: y1=%.1f y4=%.1f y10=%.1f", ta1.Bounds.Y, ta4.Bounds.Y, ta10.Bounds.Y)
	}
	if app.draft == "" || !strings.Contains(app.draft, "\n") {
		t.Fatalf("multiline draft lost: %q", app.draft)
	}
	// Measure the actual send/stop action buttons (not the model label) to
	// confirm the bottom-right action bar stays reachable in the 520pt window.
	assertActionButtonsInWindow(t, w, 760, 520)

	// Switching sessions stores and restores the draft per session. At the
	// narrow window height the active list scrolls, so bring each target row
	// into view with the pointer as a user would before clicking it.
	scrollSidebarToRow(t, w, "Wire the desktop")
	if err := w.Click("Wire the desktop"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if app.draft != "" {
		t.Fatalf("draft leaked into the next session: %q", app.draft)
	}
	scrollSidebarToRow(t, w, "Fix long-context pricing")
	if err := w.Click("Fix long-context pricing"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	backTA, _ := w.AccessByRole(ui.RoleTextField, "")
	if !strings.Contains(app.draft, "第一行") || !strings.Contains(backTA.Value, "第一行") {
		t.Fatalf("returning to the session lost its multiline draft: draft=%q field_value=%q", app.draft, backTA.Value)
	}

	// New-chat draft survives sidebar toggles and window resizes.
	app.openNewChat("/repo/oneAgent")
	app.watching.Wait()
	w.Frame()
	ta, ok = w.AccessByRole(ui.RoleTextField, "")
	if !ok {
		t.Fatal("new-chat composer text box missing")
	}
	w.ClickAt(ta.Bounds.X+20, ta.Bounds.Y+ta.Bounds.H/2)
	w.Type("新对话草稿")
	w.Frame()
	if err := w.Click("收起侧边栏"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	w.SetSize(1512, 880)
	w.SetSize(760, 520)
	ncTA, _ := w.AccessByRole(ui.RoleTextField, "")
	if app.newChat == nil || app.newChat.Draft != "新对话草稿" || ncTA.Value != "新对话草稿" {
		t.Fatalf("new-chat draft lost across resize/toggle: draft=%q field_value=%q", app.newChat.Draft, ncTA.Value)
	}
}

func sizeName(size [2]int) string {
	return strconv.Itoa(size[0]) + "x" + strconv.Itoa(size[1])
}

// TestDesktopUILayoutCapture writes same-size PNGs and measured metrics when
// ONEAGENT_RENDER_DIR is set; it is a no-op in normal test runs.
func TestDesktopUILayoutCapture(t *testing.T) {
	out := os.Getenv("ONEAGENT_RENDER_DIR")
	if out == "" {
		t.Skip("set ONEAGENT_RENDER_DIR to capture desktop layout screenshots")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	type snapshot struct {
		Size     string         `json:"size"`
		Scene    string         `json:"scene"`
		File     string         `json:"file"`
		Heading  *ui.AccessInfo `json:"heading,omitempty"`
		Toggle   *ui.AccessInfo `json:"sidebar_toggle,omitempty"`
		Title    *ui.Rect       `json:"title,omitempty"`
		Triggers []triggerGeom  `json:"triggers,omitempty"`
		Extra    map[string]any `json:"extra,omitempty"`
	}
	var snaps []snapshot
	save := func(w *ui.Tester, size [2]int, scene string, triggers []triggerGeom, extra map[string]any) {
		name := scene + "-" + sizeName(size) + ".png"
		f, err := os.Create(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, w.Image()); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()
		snaps = append(snaps, snapshot{Size: sizeName(size), Scene: scene, File: name, Triggers: triggers, Extra: extra})
	}

	for _, size := range desktopLayoutSizes {
		app, w := newDesktopLayoutTester(t, size[0], size[1])
		heading, _ := w.AccessByRole(ui.RoleHeading, "")
		toggle, _ := w.Access("收起侧边栏")
		title, _ := w.Find("Fix long-…xt pricing")
		if title.W == 0 {
			title, _ = w.Find("Fix long-context pricing")
		}
		triggers := []triggerGeom{
			measureTrigger(t, w, "CLI · Claude", testSidebarWidth),
			measureTrigger(t, w, "claude-opus-5.5", testSidebarWidth),
			measureTrigger(t, w, normalThinkingLabel(w), testSidebarWidth),
		}
		pitch, pitchOK := menuRowPitch(t, w, "claude-opus-5.5", "默认", "claude-sonnet-5")
		save(w, size, "session", triggers, map[string]any{
			"heading": heading, "sidebar_toggle": toggle, "title": title,
			"model_menu_pitch": pitch, "model_menu_found": pitchOK,
		})

		_ = w.Click("claude-opus-5.5")
		w.Advance(200 * time.Millisecond)
		w.Frame()
		save(w, size, "session-model-menu", nil, nil)
		closePicker(t, w)

		clickAccess(t, w, "会话详情：模型、用量与目录")
		save(w, size, "session-details", nil, nil)
		clickAccess(t, w, "会话详情：模型、用量与目录")

		// Multiline draft growth in the narrow window.
		if ta, ok := w.AccessByRole(ui.RoleTextField, ""); ok {
			w.ClickAt(ta.Bounds.X+20, ta.Bounds.Y+ta.Bounds.H/2)
			w.Frame()
			w.Type("第一行草稿")
			w.Frame()
			ta1, _ := w.AccessByRole(ui.RoleTextField, "")
			for i := 1; i < 5; i++ {
				w.Key(ui.Shift, ui.KeyEnter)
				w.Type("第二行内容")
			}
			w.Frame()
			ta5, _ := w.AccessByRole(ui.RoleTextField, "")
			for i := 5; i < 10; i++ {
				w.Key(ui.Shift, ui.KeyEnter)
				w.Type("第十行内容")
			}
			w.Frame()
			ta10, _ := w.AccessByRole(ui.RoleTextField, "")
			save(w, size, "session-multiline", nil, map[string]any{
				"lines": 10, "input_top_1line": ta1.Bounds.Y, "input_top_5lines": ta5.Bounds.Y, "input_top_10lines": ta10.Bounds.Y,
			})
			// Restore empty draft so the remaining scenes stay comparable.
			app.draft = ""
			w.Frame()
		}

		if err := w.Click("收起侧边栏"); err != nil {
			t.Fatal(err)
		}
		w.Frame()
		save(w, size, "collapsed", nil, nil)
		clickAccess(t, w, "展开侧边栏")

		app.openNewChat("/repo/oneAgent")
		app.watching.Wait()
		w.Frame()
		defaultLabel := "默认（claude-opus-5.5）"
		if size[0] == 760 {
			defaultLabel = "模型 · 默认"
		}
		ncTriggers := []triggerGeom{
			measureTrigger(t, w, "CLI · Claude", testSidebarWidth),
			measureTrigger(t, w, defaultLabel, testSidebarWidth),
			measureTrigger(t, w, "推理 · 默认", testSidebarWidth),
		}
		ncPitch, ncPitchOK := menuRowPitch(t, w, "CLI · Claude", "Claude", "Codex")
		save(w, size, "newchat", ncTriggers, map[string]any{
			"agent_menu_pitch": ncPitch, "agent_menu_found": ncPitchOK,
		})
		_ = w.Click("推理 · 默认")
		w.Advance(200 * time.Millisecond)
		w.Frame()
		save(w, size, "newchat-effort-menu", nil, nil)
		closePicker(t, w)
	}

	data, err := json.MarshalIndent(snaps, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "metrics.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}
