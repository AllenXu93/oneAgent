//go:build darwin || linux

package daemon

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"
)

// A write that lands while the maintenance pass runs must wake another pass.
// Acking the revision observed after the read would swallow it until the
// one-minute fallback.
func TestWatchLoopRerunsForAWriteDuringItsPass(t *testing.T) {
	d := &daemon{bus: newBus(), log: io.Discard}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	passes := 0
	third := make(chan struct{})
	d.watchLoop(ctx, &sync.WaitGroup{}, "test", nil, 0, func(context.Context) error {
		mu.Lock()
		passes++
		n := passes
		mu.Unlock()
		if n <= 2 {
			d.bus.PublishList()
		}
		if n == 3 {
			close(third)
		}
		return nil
	})

	select {
	case <-third:
	case <-time.After(2 * time.Second):
		mu.Lock()
		got := passes
		mu.Unlock()
		t.Fatalf("watch loop ran %d passes, want a third for the write during the second", got)
	}
}
