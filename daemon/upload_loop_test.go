//go:build darwin || linux

package daemon

import (
	"testing"
	"time"
)

func TestWaitUploadBurstMergesNoticesIntoOnePass(t *testing.T) {
	wake := make(chan struct{}, 1)
	go func() {
		wake <- struct{}{}
		time.Sleep(20 * time.Millisecond)
		wake <- struct{}{}
	}()
	start := time.Now()
	if !waitUploadBurst(t.Context(), wake, 60*time.Millisecond, time.Second) {
		t.Fatal("burst wait was cancelled")
	}
	if took := time.Since(start); took < 60*time.Millisecond {
		t.Fatalf("returned after %v, before the quiet gap", took)
	}
}

func TestWaitUploadBurstCapsContinuousWriting(t *testing.T) {
	wake := make(chan struct{}, 1)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				select {
				case wake <- struct{}{}:
				default:
				}
			}
		}
	}()
	start := time.Now()
	if !waitUploadBurst(t.Context(), wake, time.Second, 100*time.Millisecond) {
		t.Fatal("burst wait was cancelled")
	}
	took := time.Since(start)
	if took < 90*time.Millisecond || took > time.Second {
		t.Fatalf("returned after %v, want about the 100ms cap", took)
	}
}
