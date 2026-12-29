package view

import (
	"math"

	"github.com/ebitengine/purego/objc"
	"github.com/egoist/mygo"
)

// Called on the AppKit thread. A MacBook can be a secondary display.
// The two auxiliary rectangles exclude the housing. Their coordinates
// are in screen points, with the origin at the primary screen's bottom left.
func islandNotch(w *mygo.Window) mygo.Rectangle {
	type rect struct{ X, Y, Width, Height float64 }
	sel := objc.RegisterName
	screens := objc.ID(objc.GetClass("NSScreen")).Send(sel("screens"))
	count := int(screens.Send(sel("count")))
	var primaryHeight float64
	for idx := 0; idx < count; idx++ {
		screen := screens.Send(sel("objectAtIndex:"), uint(idx))
		if !objc.Send[bool](screen, sel("respondsToSelector:"), sel("auxiliaryTopLeftArea")) {
			break
		}
		frame := objc.Send[rect](screen, sel("frame"))
		if idx == 0 {
			primaryHeight = frame.Height
		}
		left := objc.Send[rect](screen, sel("auxiliaryTopLeftArea"))
		right := objc.Send[rect](screen, sel("auxiliaryTopRightArea"))
		start, end := math.Floor(left.X+left.Width), math.Ceil(right.X)
		height := math.Ceil(min(left.Height, right.Height))
		if height < 20 || end <= start || left.Width < 200 || right.Width < 200 {
			continue
		}
		// MyGo's Frameless hides the title bar but leaves NSWindowStyleMaskTitled
		// set. AppKit then pushes the panel below visibleFrame on show. Make
		// only this panel borderless, retaining its nonactivating style.
		panel := objc.ID(w.NativeHandle())
		const nonactivatingPanel = 1 << 7
		if panel.Send(sel("styleMask")) != nonactivatingPanel {
			panel.Send(sel("setStyleMask:"), uintptr(nonactivatingPanel))
		}
		// NSStatusWindowLevel sits above the menu bar but below pop-up menus.
		panel.Send(sel("setLevel:"), uintptr(25))
		return mygo.Rectangle{X: int(start), Y: int(math.Round(primaryHeight - frame.Y - frame.Height)), Width: int(end - start), Height: int(height)}
	}
	w.SetAlwaysOnTop(true)
	return mygo.Rectangle{}
}
