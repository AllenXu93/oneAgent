package view

import (
	"runtime"
	"strconv"
	"sync"
)

// goroutineID returns the id of the calling goroutine, read from the header of
// its stack ("goroutine 123 [running]:"). The app needs it only without a
// window: mygo's loop owns the state when there is one, and in tests the
// goroutine that drives the frames does. Knowing which goroutine that is lets
// onMain apply an update where it is posted when it comes from the owner, and
// hold it for the owner when it comes from work started with go.
func goroutineID() uint64 {
	var buf [64]byte
	b := buf[:runtime.Stack(buf[:], false)]
	const prefix = "goroutine "
	if len(b) <= len(prefix) {
		return 0
	}
	b = b[len(prefix):]
	end := 0
	for end < len(b) && b[end] >= '0' && b[end] <= '9' {
		end++
	}
	id, _ := strconv.ParseUint(string(b[:end]), 10, 64)
	return id
}

// mainWait is the wait group for the work the app starts with go. It lets a
// test join that work instead of sleeping. Without a window there is no frame
// loop to apply the updates the work posted, so waiting applies them too, in
// the order they were posted.
type mainWait struct {
	wg  sync.WaitGroup
	app *App
}

func (w *mainWait) Add(n int) { w.wg.Add(n) }

func (w *mainWait) Done() { w.wg.Done() }

func (w *mainWait) Wait() {
	for {
		w.wg.Wait()
		// An applied update can start more work, as steering a queued message
		// does; wait for that too, and for what it posts.
		if w.app == nil || !w.app.drainMain() {
			return
		}
	}
}
