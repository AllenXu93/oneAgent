package view

import (
	"encoding/json"
	"fmt"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

// Queue layout contract (measured in DIPs at scale 1):
//   - Bottom whitespace from the last transcript/queue row to the composer
//     card interior top is ~10pt (8.5–12.5pt; the old layout left ~34pt).
//   - Normal turn-to-turn spacing stays 26pt; the last turn to the first
//     queued row is 8–10pt; consecutive queued rows are 4–6pt apart with
//     32–34pt row height.
//   - Queued row actions (取回编辑 / 删除 / steer) stay inside their row and
//     never overlap or clip, including at 760×520.
//   - Scrolling up 4pt from the bottom shows an accessible "回到底部" control
//     that floats (no extra layout row), does not cover the queued row's
//     action centers, does not trap wheel scrolling when overlaid on the
//     list, and returns the list to the end when clicked.
//   - A queued message transitioning 正在发送… → 已排队 → started turn keeps
//     the composer anchored and never duplicates or loses the row.

func newQueueLayoutTester(t *testing.T, width, height, queued int) (*App, *ui.Tester) {
	t.Helper()
	fs := layoutFakeSource(t)
	now := fs.rows[0].Updated
	for i := 2; i <= 14; i++ {
		id := fmt.Sprintf("t%d", i)
		at := now.Add(time.Duration(i-5) * time.Second)
		fs.events["m:a"] = append(fs.events["m:a"],
			engine.Event{Time: at, Turn: i, TurnID: id, Type: engine.TypeUser, Text: fmt.Sprintf("第 %d 轮：请检查消息与队列的间距", i)},
			engine.Event{Time: at.Add(time.Second), Turn: i, TurnID: id, Type: engine.TypeAssistant, Text: fmt.Sprintf("第 %d 轮回答：普通轮次之间保持 26pt 间距。", i)},
		)
	}
	app := New(fs)
	app.sidebarWidth = testSidebarWidth
	app.watching.Wait()
	for i := 1; i <= queued; i++ {
		app.addPending(pendingSend{
			Key: app.selected, TurnID: fmt.Sprintf("q%d", i),
			Text: fmt.Sprintf("排队消息 %d：调整队列布局", i), Steerable: true,
		})
	}
	w := ui.NewTester(app.View, width, height)
	w.SetTitleBar(ui.TitleBar{Height: testTitleBarHeight, Left: testTitleBarLeft})
	w.Frame()
	return app, w
}

func queueColorDist(a, b color.RGBA) int {
	d := func(x, y uint8) int { return int(math.Abs(float64(x) - float64(y))) }
	return max(d(a.R, b.R), d(a.G, b.G), d(a.B, b.B))
}

func queueRectBottom(r ui.Rect) float32 { return r.Y + r.H }
func queueRectRight(r ui.Rect) float32  { return r.X + r.W }
func queueCenterY(r ui.Rect) float32    { return r.Y + r.H/2 }

// queueListItems returns the conversation rows (excluding sidebar rows).
func queueListItems(w *ui.Tester) []ui.AccessInfo {
	var out []ui.AccessInfo
	for _, a := range w.AccessAll() {
		if a.Role == ui.RoleListItem && a.Bounds.X >= testSidebarWidth {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Bounds.Y < out[j].Bounds.Y })
	return out
}

func queueTurnRow(t *testing.T, w *ui.Tester, turn int) ui.AccessInfo {
	t.Helper()
	prefix := fmt.Sprintf("第 %d 轮：", turn)
	for _, a := range queueListItems(w) {
		if strings.HasPrefix(a.Name, prefix) {
			return a
		}
	}
	t.Fatalf("turn row %d not laid out", turn)
	return ui.AccessInfo{}
}

// queueComposerCardTop walks up from the composer text field to the card's
// outer top border (1pt border above the interior fill).
func queueComposerCardTop(t *testing.T, w *ui.Tester) (outerTop, innerTop float32) {
	t.Helper()
	ta, ok := w.AccessByRole(ui.RoleTextField, "")
	if !ok {
		t.Fatal("composer text field missing")
	}
	img := w.Image()
	b := img.Bounds()
	cx := min(max(int(ta.Bounds.X+ta.Bounds.W/2), 0), b.Dx()-1)
	fill := img.RGBAAt(cx, b.Dy()-30)
	top := min(max(int(ta.Bounds.Y)-1, 0), b.Dy()-1)
	for top > 0 && queueColorDist(img.RGBAAt(cx, top-1), fill) < 12 {
		top--
	}
	return float32(top - 1), float32(top)
}

// queueUserBubbleTop walks up from the user prompt ink through the bubble's
// top padding to the top edge of the #EAF1FA bubble fill.
func queueUserBubbleTop(t *testing.T, w *ui.Tester, prompt string) float32 {
	t.Helper()
	r, ok := w.Find(prompt)
	if !ok {
		t.Fatalf("prompt %q missing", prompt)
	}
	img := w.Image()
	isFill := func(c color.RGBA) bool { return c.B > c.R && c.R < 248 && c.R > 220 }
	x := min(max(int(r.X)+2, 0), img.Bounds().Dx()-1)
	y := min(max(int(r.Y)+1, 0), img.Bounds().Dy()-1)
	if !isFill(img.RGBAAt(x, y)) {
		t.Fatalf("prompt %q is not drawn on the user bubble fill", prompt)
	}
	for y > 0 && isFill(img.RGBAAt(x, y-1)) {
		y--
	}
	return float32(y)
}

// queueRowCenter finds the prompt text node's vertical center inside queue
// row i (1-based), which is centered in the fixed-height inner row.
func queueRowCenter(t *testing.T, w *ui.Tester, i int) float32 {
	t.Helper()
	row := queueRowRect(t, w, i)
	bestH := float32(1 << 20)
	var cy float32
	for _, a := range w.AccessAll() {
		if a.Role != ui.RoleListItem && row.Contains(a.Bounds.X+a.Bounds.W/2, queueCenterY(a.Bounds)) &&
			a.Bounds.H < 20 && a.Bounds.H < bestH {
			bestH = a.Bounds.H
			cy = queueCenterY(a.Bounds)
		}
	}
	if bestH == float32(1<<20) {
		t.Fatalf("queued row %d prompt text missing", i)
	}
	return cy
}

func isQueueListRow(name string) bool {
	return strings.HasPrefix(name, "已排队") || strings.HasPrefix(name, "正在发送…")
}

func queueRowRect(t *testing.T, w *ui.Tester, i int) ui.Rect {
	t.Helper()
	idx := 0
	for _, a := range queueListItems(w) {
		if isQueueListRow(a.Name) {
			idx++
			if idx == i {
				return a.Bounds
			}
		}
	}
	t.Fatalf("queue row %d missing", i)
	return ui.Rect{}
}

type queueRowGeom struct {
	Index    int     `json:"index"`
	Row      ui.Rect `json:"row"`
	CenterY  float32 `json:"center_y"`
	InnerTop float32 `json:"inner_top"`
	InnerBot float32 `json:"inner_bot"`
	Height   float32 `json:"height"`
	Edit     ui.Rect `json:"edit"`
	Delete   ui.Rect `json:"delete"`
	Steer    ui.Rect `json:"steer"`
}

func measureQueueRow(t *testing.T, w *ui.Tester, i int) queueRowGeom {
	t.Helper()
	row := queueRowRect(t, w, i)
	// The wrapper only adds top inset; the inner row is symmetric around its
	// vertically centered prompt text and ends at the wrapper's bottom.
	cy := queueRowCenter(t, w, i)
	half := queueRectBottom(row) - cy
	g := queueRowGeom{
		Index: i, Row: row, CenterY: cy,
		InnerTop: cy - half, InnerBot: queueRectBottom(row), Height: 2 * half,
	}
	for _, a := range w.AccessAll() {
		if a.Name == "steer" && math.Abs(float64(queueCenterY(a.Bounds)-cy)) <= 2 {
			g.Steer = a.Bounds
		}
	}
	// queueIcon is a mouse-only Row without a Label, so mygo omits it from
	// the accessibility tree. Locate the glyph to place the pointer, then
	// measure the actual hover hit box rather than treating glyph pixels as
	// the button bounds.
	trashGlyph := queueGlyphBox(w, g, g.Steer.X-2, g.Steer.X-40, func(c color.RGBA) bool {
		return c.R > 180 && c.G < 120 && c.B < 120
	})
	pencilGlyph := queueGlyphBox(w, g, trashGlyph.X-2, trashGlyph.X-40, func(c color.RGBA) bool {
		return c.R < 180 && math.Abs(float64(c.R)-float64(c.B)) < 25
	})
	g.Delete = queueHoverHitBox(w, trashGlyph, g.Row)
	g.Edit = queueHoverHitBox(w, pencilGlyph, g.Row)
	return g
}

func queueGlyphBox(w *ui.Tester, g queueRowGeom, xFrom, xTo float32, match func(color.RGBA) bool) ui.Rect {
	img := w.Image()
	b := img.Bounds()
	y0 := min(max(int(g.InnerTop)+1, 0), b.Dy()-1)
	y1 := min(max(int(g.InnerBot)-1, y0), b.Dy()-1)
	lo := min(max(int(xTo), 0), b.Dx()-1)
	hi := min(max(int(xFrom), lo), b.Dx()-1)
	var box ui.Rect
	for y := y0; y <= y1; y++ {
		for x := lo; x <= hi; x++ {
			if !match(img.RGBAAt(x, y)) {
				continue
			}
			if box.W == 0 {
				box = ui.Rect{X: float32(x), Y: float32(y), W: 1, H: 1}
				continue
			}
			r := float32(x + 1)
			bot := float32(y + 1)
			if r > queueRectRight(box) {
				box.W = r - box.X
			}
			if bot > queueRectBottom(box) {
				box.H = bot - box.Y
			}
		}
	}
	return box
}

// queueHoverHitBox hovers the glyph center and measures the non-background
// hover box around it (icon ink plus its padded hit area).
func queueHoverHitBox(w *ui.Tester, glyph, row ui.Rect) ui.Rect {
	if glyph.W == 0 || glyph.H == 0 {
		return ui.Rect{}
	}
	cx, cy := glyph.X+glyph.W/2, glyph.Y+glyph.H/2
	w.Move(cx, cy)
	img := w.Image()
	b := img.Bounds()
	ix, iy := min(max(int(cx), 0), b.Dx()-1), min(max(int(cy), 0), b.Dy()-1)
	inside := func(x, y int) bool {
		if x < 0 || y < 0 || x >= b.Dx() || y >= b.Dy() {
			return false
		}
		c := img.RGBAAt(x, y)
		return c.R < 250 || c.G < 250 || c.B < 250
	}
	top := iy
	for top > int(row.Y) && inside(ix, top-1) {
		top--
	}
	bot := iy
	for bot < int(queueRectBottom(row))-1 && inside(ix, bot+1) {
		bot++
	}
	left := ix
	for left > int(row.X) && inside(left-1, iy) {
		left--
	}
	right := ix
	for right < int(queueRectRight(row))-1 && inside(right+1, iy) {
		right++
	}
	// Park the pointer on empty row padding so later checks are unhovered.
	w.Move(row.X+2, cy)
	return ui.Rect{X: float32(left), Y: float32(top), W: float32(right - left + 1), H: float32(bot - top + 1)}
}

func assertQueueActionsUnclipped(t *testing.T, g queueRowGeom, winW float32) {
	t.Helper()
	controls := []struct {
		name string
		r    ui.Rect
	}{{"取回编辑", g.Edit}, {"删除", g.Delete}, {"steer", g.Steer}}
	for i, c := range controls {
		if c.r.W < 14 || c.r.H < 12 {
			t.Errorf("queue row %d %s control missing or clipped: %+v", g.Index, c.name, c.r)
			continue
		}
		if c.r.X < g.Row.X || queueRectRight(c.r) > queueRectRight(g.Row) ||
			c.r.X < 0 || queueRectRight(c.r) > winW ||
			c.r.Y < g.InnerTop-0.5 || queueRectBottom(c.r) > g.InnerBot+0.5 {
			t.Errorf("queue row %d %s control outside row/pane bounds: row=%+v inner=[%.2f,%.2f] ctrl=%+v",
				g.Index, c.name, g.Row, g.InnerTop, g.InnerBot, c.r)
		}
		if i > 0 && queueRectRight(controls[i-1].r) > c.r.X+0.5 {
			t.Errorf("queue row %d %s overlaps %s: %+v vs %+v", g.Index, controls[i-1].name, c.name, controls[i-1].r, c.r)
		}
	}
}

func findBackToBottom(w *ui.Tester) (ui.AccessInfo, bool) {
	for _, a := range w.AccessAll() {
		name := strings.TrimSpace(strings.TrimPrefix(a.Name, "↓"))
		tip := strings.TrimSpace(strings.TrimPrefix(a.Description, "↓"))
		if (name == "回到底部" || tip == "回到底部") && a.Bounds.W > 0 && a.Bounds.H > 0 {
			return a, true
		}
	}
	return ui.AccessInfo{}, false
}

func countText(w *ui.Tester, want string) int {
	n := 0
	for _, s := range w.Texts() {
		if s == want {
			n++
		}
	}
	return n
}

func TestQueueLayoutGeometry(t *testing.T) {
	for _, size := range desktopLayoutSizes {
		for _, n := range []int{0, 1, 3} {
			t.Run(fmt.Sprintf("%s/q=%d", sizeName(size), n), func(t *testing.T) {
				app, w := newQueueLayoutTester(t, size[0], size[1], n)
				if !app.chat.AtEnd() {
					t.Fatal("long transcript did not open scrolled to the bottom")
				}
				turn13 := queueTurnRow(t, w, 13)
				turn14 := queueTurnRow(t, w, 14)
				outerTop, innerTop := queueComposerCardTop(t, w)
				lastRow := queueListItems(w)
				lastBottom := queueRectBottom(lastRow[len(lastRow)-1].Bounds)

				if gap := innerTop - lastBottom; gap < 8.5 || gap > 12.5 {
					t.Errorf("list bottom to composer card top whitespace = %.2f (border gap %.2f), want ~10pt (8.5–12.5, old layout was ~34)",
						gap, outerTop-lastBottom)
				}
				if gap := queueUserBubbleTop(t, w, "第 14 轮：请检查消息与队列的间距") - queueRectBottom(turn13.Bounds); math.Abs(float64(gap-26)) > 1 {
					t.Errorf("normal turn-to-turn gap = %.2f, want 26pt", gap)
				}

				var geoms []queueRowGeom
				for i := 1; i <= n; i++ {
					geoms = append(geoms, measureQueueRow(t, w, i))
				}
				if n > 0 {
					g0 := geoms[0]
					if gap := g0.InnerTop - queueRectBottom(turn14.Bounds); gap < 8 || gap > 10 {
						t.Errorf("turn-to-queue gap = %.2f, want 8–10pt", gap)
					}
					for _, g := range geoms {
						if g.Height < 31.5 || g.Height > 34.5 {
							t.Errorf("queue row %d height = %.2f, want 32–34pt", g.Index, g.Height)
						}
						assertQueueActionsUnclipped(t, g, float32(size[0]))
					}
					for i := 1; i < len(geoms); i++ {
						if gap := geoms[i].InnerTop - geoms[i-1].InnerBot; gap < 4 || gap > 6 {
							t.Errorf("queue row %d->%d gap = %.2f, want 4–6pt", i, i+1, gap)
						}
					}
				}
			})
		}
	}
}

func TestQueueLayoutBackToBottom(t *testing.T) {
	for _, tc := range []struct {
		width, height, queued int
	}{{760, 520, 1}, {1512, 880, 3}} {
		t.Run(fmt.Sprintf("%dx%d/q=%d", tc.width, tc.height, tc.queued), func(t *testing.T) {
			app, w := newQueueLayoutTester(t, tc.width, tc.height, tc.queued)
			outerTop, _ := queueComposerCardTop(t, w)
			taBefore, _ := w.AccessByRole(ui.RoleTextField, "")

			// 6.2-sol regression: at 760×520 with 1 queued row, scrolling up 4pt
			// put the old full-width back-to-bottom pill directly over steer.
			w.Scroll(float32(testSidebarWidth)+200, 200, 0, -4)
			w.Frame()
			if app.chat.AtEnd() {
				t.Fatal("scrolling up 4pt should leave the end of the list")
			}
			bt, ok := findBackToBottom(w)
			if !ok {
				t.Fatal("accessible back-to-bottom control missing when scrolled up")
			}
			outerAfter, _ := queueComposerCardTop(t, w)
			taAfter, _ := w.AccessByRole(ui.RoleTextField, "")
			if outerAfter != outerTop || taAfter.Bounds != taBefore.Bounds {
				t.Errorf("back-to-bottom took a layout row: card top %.1f -> %.1f, input %+v -> %+v",
					outerTop, outerAfter, taBefore.Bounds, taAfter.Bounds)
			}
			if bt.Bounds.X < testSidebarWidth || queueRectRight(bt.Bounds) > float32(tc.width) ||
				queueRectBottom(bt.Bounds) > outerAfter {
				t.Errorf("back-to-bottom control out of place: %+v", bt.Bounds)
			}
			for _, a := range w.AccessAll() {
				if a.Bounds.X < testSidebarWidth || (a.Name != "steer" && a.Description != "取回编辑" && a.Description != "删除") {
					continue
				}
				cx, cy := a.Bounds.X+a.Bounds.W/2, queueCenterY(a.Bounds)
				if bt.Bounds.Contains(cx, cy) {
					t.Errorf("back-to-bottom control %+v covers %s/%s center (%.1f,%.1f)", bt.Bounds, a.Name, a.Description, cx, cy)
				}
			}
			for i := 1; i <= tc.queued; i++ {
				g := measureQueueRow(t, w, i)
				for name, r := range map[string]ui.Rect{"取回编辑": g.Edit, "删除": g.Delete} {
					if r.W > 0 && bt.Bounds.Contains(r.X+r.W/2, queueCenterY(r)) {
						t.Errorf("back-to-bottom control %+v covers queue row %d %s center %+v", bt.Bounds, i, name, r)
					}
				}
			}

			// If the control floats over the list viewport, wheel scrolling on
			// top of it must still scroll the transcript rather than getting
			// trapped. If it lives in a separate toolbar outside the list, skip.
			bx, by := bt.Bounds.X+bt.Bounds.W/2, bt.Bounds.Y+bt.Bounds.H/2
			inList := false
			for _, a := range w.AccessAll() {
				if a.Role == ui.RoleList && a.Bounds.X >= testSidebarWidth && a.Bounds.Contains(bx, by) {
					inList = true
				}
			}
			if inList {
				before := queueTurnRow(t, w, 14).Bounds.Y
				w.Scroll(bx, by, 0, -95)
				w.Frame()
				after := queueTurnRow(t, w, 14).Bounds.Y
				if after-before < 60 {
					t.Errorf("wheel scroll over back-to-bottom was intercepted: turn 14 Y %.2f -> %.2f, want ~+95pt", before, after)
				}
			}

			w.ClickAt(bx, by)
			w.Advance(600 * time.Millisecond)
			w.Frame()
			w.Advance(300 * time.Millisecond)
			w.Frame()
			if !app.chat.AtEnd() {
				t.Fatal("clicking back-to-bottom did not return the list to the end")
			}
			if _, still := findBackToBottom(w); still {
				t.Error("back-to-bottom control still visible at the end of the list")
			}
		})
	}
}

func TestQueueLayoutPendingTransition(t *testing.T) {
	for _, size := range desktopLayoutSizes {
		t.Run(sizeName(size), func(t *testing.T) {
			receipt := make(chan struct{})
			fs := layoutFakeSource(t)
			app := New(delayedQueueReceiptSource{fakeSource: fs, receipt: receipt})
			app.sidebarWidth = testSidebarWidth
			app.watching.Wait()
			key := app.selected
			const prompt = "正在发送的排队消息"
			app.addPending(pendingSend{Key: key, TurnID: "q1", Text: "排队消息 1：调整队列布局", Steerable: true})
			app.sending[key] = true
			if !app.send(prompt) {
				t.Fatal("queued send refused")
			}
			w := ui.NewTester(app.View, size[0], size[1])
			w.SetTitleBar(ui.TitleBar{Height: testTitleBarHeight, Left: testTitleBarLeft})
			w.Frame()
			_, cardTop1 := queueComposerCardTop(t, w)
			if countText(w, "正在发送…") != 1 || countText(w, "已排队") != 1 {
				t.Fatalf("before receipt: want 1 正在发送… + 1 已排队, got %v", w.Texts())
			}
			g0 := measureQueueRow(t, w, 1)
			g1 := measureQueueRow(t, w, 2)
			if gap := g1.InnerTop - g0.InnerBot; gap < 4 || gap > 6 {
				t.Errorf("pending row gap = %.2f, want 4–6pt", gap)
			}

			close(receipt)
			app.watching.Wait()
			w.Frame()
			_, cardTop2 := queueComposerCardTop(t, w)
			if countText(w, "正在发送…") != 0 || countText(w, "已排队") != 2 {
				t.Fatalf("after receipt: want 2 已排队 without 正在发送…, got %v", w.Texts())
			}
			if cardTop2 != cardTop1 {
				t.Errorf("composer jumped across receipt: %.1f -> %.1f", cardTop1, cardTop2)
			}
			g2 := measureQueueRow(t, w, 2)
			assertQueueActionsUnclipped(t, g2, float32(size[0]))

			app.applyEvents(app.detail.Session, []engine.Event{{Type: engine.TypeUser, TurnID: "t2", Text: prompt}})
			w.Frame()
			if len(app.pendings(key)) != 1 || w.HasText("已排队 "+prompt) {
				t.Fatalf("started prompt did not replace its queue row: pending=%+v", app.pendings(key))
			}
			if _, ok := w.Find(prompt); !ok {
				t.Fatal("started prompt missing from transcript")
			}
		})
	}
}

// TestQueueLayoutCapture writes after-*.png and queue-layout-metrics.json only
// when ONEAGENT_QUEUE_SHOTS is set; existing before-*.png files are untouched.
func TestQueueLayoutCapture(t *testing.T) {
	dir := os.Getenv("ONEAGENT_QUEUE_SHOTS")
	if dir == "" {
		t.Skip("set ONEAGENT_QUEUE_SHOTS to capture queue layout screenshots")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	type shot struct {
		Size        string         `json:"size"`
		Queued      int            `json:"queued"`
		File        string         `json:"file"`
		CardGap     float32        `json:"card_gap_pt"`
		TurnGap     float32        `json:"turn_gap_pt"`
		TurnToQueue float32        `json:"turn_to_queue_pt"`
		QueueGaps   []float32      `json:"queue_gaps_pt,omitempty"`
		QueueHeight []float32      `json:"queue_heights_pt,omitempty"`
		Actions     []queueRowGeom `json:"actions,omitempty"`
	}
	var shots []shot
	save := func(w *ui.Tester, name string) {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, w.Image()); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()
	}

	for _, size := range desktopLayoutSizes {
		for _, n := range []int{0, 1, 3} {
			_, w := newQueueLayoutTester(t, size[0], size[1], n)
			name := fmt.Sprintf("after-%s-q%d.png", sizeName(size), n)
			save(w, name)
			turn13 := queueTurnRow(t, w, 13)
			last := queueListItems(w)
			_, innerTop := queueComposerCardTop(t, w)
			s := shot{
				Size: sizeName(size), Queued: n, File: name,
				CardGap: innerTop - queueRectBottom(last[len(last)-1].Bounds),
				TurnGap: queueUserBubbleTop(t, w, "第 14 轮：请检查消息与队列的间距") - queueRectBottom(turn13.Bounds),
			}
			for i := 1; i <= n; i++ {
				g := measureQueueRow(t, w, i)
				s.QueueHeight = append(s.QueueHeight, g.Height)
				s.Actions = append(s.Actions, g)
				if i == 1 {
					s.TurnToQueue = g.InnerTop - queueRectBottom(queueTurnRow(t, w, 14).Bounds)
				} else {
					prev := measureQueueRow(t, w, i-1)
					s.QueueGaps = append(s.QueueGaps, g.InnerTop-prev.InnerBot)
				}
			}
			shots = append(shots, s)
		}
	}
	data, err := json.MarshalIndent(shots, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "queue-layout-metrics.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}
