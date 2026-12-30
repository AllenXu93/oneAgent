//go:build darwin || linux

package daemon

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"
)

func TestCommandWakeDuringPoll(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	var loops sync.WaitGroup
	defer loops.Wait()
	defer cancel()
	d := &daemon{log: io.Discard, commandWake: make(chan struct{}, 1)}
	started := make(chan struct{})
	release := make(chan struct{})
	d.every(ctx, &loops, "commands", time.Hour, d.commandWake, func(ctx context.Context) error {
		select {
		case started <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	})
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("initial poll missing")
	}
	d.commandWake <- struct{}{}
	close(release)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("wake lost during poll")
	}
}
